package database

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// EffectiveLapsProbe is the device-lap adjustment of one activity for
// given sources, for the calibration command's lap consistency report.
type EffectiveLapsProbe struct {
	// Laps is the number of device laps, WithoutStart the number of them
	// without a start time and Ranged the number with a time range (the
	// laps the adjustment can change).
	Laps, WithoutStart, Ranged int
	// SumM is the sum of the adjusted lap distances; nil when no lap
	// distance was adjusted.
	SumM *float64
	// Uncovered is the number of window rows whose distance the ranged
	// laps do not telescope over: rows before the first lap (when it
	// starts after the first row), in gaps or overlaps between
	// consecutive laps, and after the last lap. Zero means the laps tile
	// the window, so SumM is the derived total up to rounding.
	Uncovered int
}

// ProbeEffectiveLaps adjusts the device laps of one activity the way
// GetEffectiveLaps does, for the distance sources given instead of the
// stored decision (see ProbeEffectiveStream; elevation and moving time
// stay file values), and counts the window rows the laps leave out. It
// reads only, so a READ ONLY transaction works.
func ProbeEffectiveLaps(ctx context.Context, q Querier, activityID string, distance valuecheck.Source, appliedM *float64, elevationDEM bool) (EffectiveLapsProbe, error) {
	var out EffectiveLapsProbe
	laps, err := loadProbeLaps(ctx, q, activityID)
	if err != nil || len(laps) == 0 {
		return out, err
	}
	out.Laps = len(laps)
	src, err := probeStreamSources(ctx, q, activityID, distance, appliedM, elevationDEM)
	if err != nil {
		return out, err
	}
	rows := make([]detailRow, len(laps))
	var ranges []valuecheck.TimeRange
	for i := range laps {
		if laps[i].StartTime == nil {
			out.WithoutStart++
		}
		rows[i] = lapDetailRow(&laps[i])
		if rg, ok := rows[i].timeRange(); ok {
			ranges = append(ranges, rg)
		}
	}
	out.Ranged = len(ranges)
	set, _, err := adjustDetailRows(ctx, q, EffectiveDetailSources{
		EffectiveStreamSources: src,
		ElevationSource:        valuecheck.SourceFile,
		MovingTimeSource:       valuecheck.SourceFile,
	}, rows)
	if err != nil {
		return out, err
	}
	if set&detailFieldDistance != 0 {
		var sum float64
		for i := range laps {
			if _, ok := rows[i].timeRange(); ok && laps[i].TotalDistanceM != nil {
				sum += *laps[i].TotalDistanceM
			}
		}
		out.SumM = &sum
	}

	times, err := loadProbeWindowTimes(ctx, q, src)
	if err != nil {
		return out, err
	}
	out.Uncovered = lapUncoveredRows(times, ranges)
	return out, nil
}

// loadProbeLaps loads the lap fields the adjustment reads.
func loadProbeLaps(ctx context.Context, q Querier, activityID string) ([]model.LapResponse, error) {
	rows, err := q.Query(ctx, `
		SELECT id, message_index, start_time, end_time,
			total_elapsed_time_s, total_timer_time_s, total_moving_time_s,
			total_distance_m, avg_speed_ms, max_speed_ms
		FROM activity_laps
		WHERE activity_id = $1
		ORDER BY message_index`, activityID)
	if err != nil {
		return nil, fmt.Errorf("probe laps: %w", err)
	}
	defer rows.Close()
	var out []model.LapResponse
	for rows.Next() {
		var l model.LapResponse
		if err := rows.Scan(&l.ID, &l.MessageIndex, &l.StartTime, &l.EndTime,
			&l.TotalElapsedTimeS, &l.TotalTimerTimeS, &l.TotalMovingTimeS,
			&l.TotalDistanceM, &l.AvgSpeedMS, &l.MaxSpeedMS); err != nil {
			return nil, fmt.Errorf("probe scan lap: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// loadProbeWindowTimes loads the row times of the window the adjustment
// reads, in time order.
func loadProbeWindowTimes(ctx context.Context, q Querier, src model.EffectiveStreamSources) ([]time.Time, error) {
	rows, err := q.Query(ctx, `
		SELECT time FROM activity_streams
		WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
		ORDER BY time`, src.ActivityID, src.StartedAt, src.EndedAt)
	if err != nil {
		return nil, fmt.Errorf("probe window times: %w", err)
	}
	defer rows.Close()
	out := make([]time.Time, 0, src.PointCountHint)
	for rows.Next() {
		var t time.Time
		if err := rows.Scan(&t); err != nil {
			return nil, fmt.Errorf("probe scan window time: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// lapUncoveredRows counts the rows (times in non-decreasing order) whose
// distance step valuecheck.RangeTotals does not attribute to exactly one of
// the ranges: the range distance is D(End) − D(Start) with D the cumulative
// value of the last row at or before the time, and a range starting at or
// before the first row starts at 0. Sorted by start, the ranges telescope
// over the whole window when no row lies after the first start (if that is
// after the first row), between an end and the next start (in either
// order), or after the last end. Ranges with End before Start are ignored,
// as RangeTotals derives nothing for them.
func lapUncoveredRows(times []time.Time, ranges []valuecheck.TimeRange) int {
	if len(times) == 0 {
		return 0
	}
	rs := make([]valuecheck.TimeRange, 0, len(ranges))
	for _, r := range ranges {
		if !r.End.Before(r.Start) {
			rs = append(rs, r)
		}
	}
	if len(rs) == 0 {
		return len(times)
	}
	slices.SortStableFunc(rs, func(a, b valuecheck.TimeRange) int { return a.Start.Compare(b.Start) })
	// atOrBefore counts the rows with time ≤ t.
	atOrBefore := func(t time.Time) int {
		n, _ := slices.BinarySearchFunc(times, t, func(x, t time.Time) int {
			if x.After(t) {
				return 1
			}
			return -1
		})
		return n
	}
	// between counts the rows with a < time ≤ b (a ≤ b).
	between := func(a, b time.Time) int { return atOrBefore(b) - atOrBefore(a) }

	n := 0
	if first := rs[0].Start; first.After(times[0]) {
		n += atOrBefore(first)
	}
	for i := 1; i < len(rs); i++ {
		prevEnd, start := rs[i-1].End, rs[i].Start
		if prevEnd.Before(start) {
			n += between(prevEnd, start)
		} else {
			n += between(start, prevEnd)
		}
	}
	n += len(times) - atOrBefore(rs[len(rs)-1].End)
	return n
}
