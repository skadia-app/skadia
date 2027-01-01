package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Effective details: device laps, splits, split summaries and segment laps
// adjusted on read to the effective distance, speed, moving time and
// elevation of their activity. Each range [start, end] of a row gets the
// effective values of that time range (valuecheck.RangeTotals); every other
// field stays the device value. Nothing adjusted is stored.

// Adjusted field names (JSON names of the lap and split responses), in
// the order X-Derived-Fields lists them.
const (
	detailFieldDistance = 1 << iota
	detailFieldAvgSpeed
	detailFieldMaxSpeed
	detailFieldMovingTime
	detailFieldAscent
	detailFieldDescent
)

var detailFieldNames = []string{"distance_m", "avg_speed_ms", "max_speed_ms", "moving_time_s", "total_ascent_m", "total_descent_m"}

// detailFieldSet is a set of adjusted fields.
type detailFieldSet int

// names lists the fields of the set; nil when empty.
func (s detailFieldSet) names() []string {
	var out []string
	for i, n := range detailFieldNames {
		if s&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return out
}

// EffectiveDetailSources are the effective sources the detail adjustment
// needs: the stream sources (distance, speed) plus the effective elevation
// and moving-time sources.
type EffectiveDetailSources struct {
	model.EffectiveStreamSources
	// ElevationSource is the effective elevation source: recording or dem;
	// file when there is no decision, the decision is an availability
	// fallback, or its source is no elevation source (decisions name group
	// for the distance only, validValueSources).
	ElevationSource valuecheck.Source
	// MovingTimeSource is the effective moving-time source: recording;
	// file otherwise.
	MovingTimeSource valuecheck.Source
	// MovingTimeOrigin says how the moving time of the file came about; empty
	// when that is unknown.
	MovingTimeOrigin model.TotalsOrigin
	// PreferDeviceSpeed selects the device-speed moving time (indoor or
	// virtual activity), as the check does.
	PreferDeviceSpeed bool
}

// adjusts reports whether any detail value is adjusted; otherwise the
// stored rows apply unchanged.
func (s EffectiveDetailSources) adjusts() bool {
	return s.DerivesDistance() || s.ElevationSource != valuecheck.SourceFile || s.MovingTimeSource != valuecheck.SourceFile
}

// effectiveDecisionSource returns the effective source of a decision: its
// source when the row exists, is no availability fallback and the source
// is one of allowed; file otherwise.
func effectiveDecisionSource(source, reason *string, allowed ...valuecheck.Source) valuecheck.Source {
	if source == nil || isValueFallbackReason(strOrEmpty(reason)) {
		return valuecheck.SourceFile
	}
	src := valuecheck.Source(*source)
	if slices.Contains(allowed, src) {
		return src
	}
	return valuecheck.SourceFile
}

// LoadEffectiveDetailSources loads the effective detail sources of one
// activity with one query (primary-key access). An unknown id gets file
// sources. It does not check ownership.
func LoadEffectiveDetailSources(ctx context.Context, q Querier, activityID string) (EffectiveDetailSources, error) {
	var (
		r                          effectiveStreamSourceRow
		elevSource, elevReason     *string
		movingSource, movingReason *string
		movingOrigin               *string
		out                        EffectiveDetailSources
		isIndoor, isVirtual        bool
	)
	dest := append(r.dest(), &elevSource, &elevReason,
		&movingSource, &movingReason, &movingOrigin, &isIndoor, &isVirtual)
	err := q.QueryRow(ctx, effectiveStreamSourcesSelectSQL+`,
		       e.source, e.reason_code,
		       m.source, m.reason_code, m.file_origin,
		       COALESCE(a.is_indoor, false), COALESCE(a.is_virtual, false)`+effectiveStreamSourcesJoinSQL+`
		LEFT JOIN public.activity_value_decisions e ON e.activity_id = a.id AND e.metric = 'elevation'
		LEFT JOIN public.activity_value_decisions m ON m.activity_id = a.id AND m.metric = 'moving_time'
		WHERE a.id = $1`, activityID).Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return EffectiveDetailSources{
			ActivityID: activityID, DistanceSource: string(valuecheck.SourceFile),
			ElevationSource:  valuecheck.SourceFile,
			MovingTimeSource: valuecheck.SourceFile,
		}, nil
	}
	if err != nil {
		return out, fmt.Errorf("effective detail sources: %w", err)
	}
	out.EffectiveStreamSources = r.sources()
	out.ElevationSource = effectiveDecisionSource(elevSource, elevReason,
		valuecheck.SourceRecording, valuecheck.SourceDEM)
	out.MovingTimeSource = effectiveDecisionSource(movingSource, movingReason,
		valuecheck.SourceRecording)
	out.MovingTimeOrigin = model.TotalsOrigin(strOrEmpty(movingOrigin))
	out.PreferDeviceSpeed = isIndoor || isVirtual
	return out, nil
}

// detailRow points into one lap, split or segment lap.
type detailRow struct {
	start, end         *time.Time
	elapsedS, timerS   *float64
	movingS, distanceM **float64
	avgSpeedMS         **float64
	maxSpeedMS         **float64
	setAscent          func(int)
	setDescent         func(int)
}

// timeRange returns the range of the row: [start, end], end = start +
// elapsed when the row has no end; false without a start or an end.
func (r detailRow) timeRange() (valuecheck.TimeRange, bool) {
	if r.start == nil {
		return valuecheck.TimeRange{}, false
	}
	switch {
	case r.end != nil:
		return valuecheck.TimeRange{Start: *r.start, End: *r.end}, true
	case r.elapsedS != nil && *r.elapsedS >= 0 && !math.IsInf(*r.elapsedS, 0):
		return valuecheck.TimeRange{Start: *r.start, End: r.start.Add(time.Duration(*r.elapsedS * float64(time.Second)))}, true
	}
	return valuecheck.TimeRange{}, false
}

// timeBase returns the seconds the device averaged its speed over: its
// distance / average speed when both are positive, else the timer time,
// the moving time or the elapsed time; 0 when none is known (the caller
// then uses the range's duration). It reads the device values, so call it
// before adjusting the row.
func (r detailRow) timeBase() float64 {
	positive := func(p *float64) bool { return p != nil && *p > 0 && !math.IsInf(*p, 0) }
	switch {
	case positive(*r.distanceM) && positive(*r.avgSpeedMS):
		return **r.distanceM / **r.avgSpeedMS
	case positive(r.timerS):
		return *r.timerS
	case positive(*r.movingS):
		return **r.movingS
	case positive(r.elapsedS):
		return *r.elapsedS
	}
	return 0
}

// effectiveDetailWindowSQL is the stream load of the detail adjustment:
// the columns the derivation reads, in the window and order of
// effectiveWindowSQL.
func effectiveDetailWindowSQL() string {
	return `SELECT time, lat, lng, speed_ms, altitude_m, distance_m, gps_accuracy_m FROM activity_streams
		WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
		ORDER BY time ASC, distance_m ASC NULLS LAST`
}

// adjustDetailRows adjusts rows to the effective values of src and returns
// the adjusted fields. Without anything to adjust it returns at once,
// without a query; rows without a range stay unchanged.
func adjustDetailRows(ctx context.Context, q Querier, src EffectiveDetailSources, rows []detailRow) (detailFieldSet, []float64, error) {
	return adjustDetailRowsWithWindow(ctx, q, src, rows, queryStoredDetailWindow)
}

type effectiveDetailWindowQuery func(context.Context, Querier, model.EffectiveStreamSources) (pgx.Rows, error)

func queryStoredDetailWindow(ctx context.Context, q Querier, src model.EffectiveStreamSources) (pgx.Rows, error) {
	return queryEffectiveWindow(ctx, q, effectiveDetailWindowSQL(), src)
}

func adjustDetailRowsWithWindow(ctx context.Context, q Querier, src EffectiveDetailSources, rows []detailRow, queryWindow effectiveDetailWindowQuery) (detailFieldSet, []float64, error) {
	if !src.adjusts() || len(rows) == 0 {
		return 0, nil, nil
	}
	idx := make([]int, 0, len(rows))
	ranges := make([]valuecheck.TimeRange, 0, len(rows))
	for i, r := range rows {
		if rg, ok := r.timeRange(); ok {
			idx = append(idx, i)
			ranges = append(ranges, rg)
		}
	}
	if len(ranges) == 0 {
		return 0, nil, nil
	}

	pts, err := readEffectiveDetailPoints(ctx, q, src.EffectiveStreamSources, queryWindow)
	if err != nil {
		return 0, nil, err
	}
	if len(pts) == 0 {
		return 0, nil, nil
	}
	in, err := loadEffectiveInput(ctx, q, src.EffectiveStreamSources, pts)
	if err != nil {
		return 0, nil, err
	}
	der, dist := deriveEffectiveInput(src.EffectiveStreamSources, in, false)
	if der.stale {
		// The values follow the current derivation (stale only means it
		// may differ from the stored decision).
		slog.Debug("effective details: stale derivation, adjusted anyway", "activity_id", src.ActivityID)
	}

	opt := valuecheck.RangeOptions{
		MovingTime:        src.MovingTimeSource != valuecheck.SourceFile,
		PreferDeviceSpeed: src.PreferDeviceSpeed,
		AltitudeIsDEM:     src.ElevationDEM,
	}
	distance := der.apply && der.points.CumulativeM != nil
	if distance {
		opt.CumulativeM, opt.SpeedMS = der.points.CumulativeM, der.points.SpeedMS
	}
	// Elevation from the stored altitude: dem needs elevation-model
	// altitude, recording the recorded one.
	switch src.ElevationSource {
	case valuecheck.SourceDEM:
		opt.Elevation = src.ElevationDEM
	case valuecheck.SourceRecording:
		opt.Elevation = !src.ElevationDEM
	}

	// The range values partition the recording's own totals (moving time
	// by clipping, elevation by telescoping one filter run), so ranges that
	// tile the activity sum to the effective value.
	if opt.MovingTime && dist == nil {
		d := valuecheck.CleanGPSDistance(in, valuecheck.MotionOptionsForInput(in, src.ElevationDEM))
		dist = &d
	}
	opt.Distance = dist
	if !distance && !opt.MovingTime && !opt.Elevation {
		return 0, nil, nil
	}

	totals := valuecheck.RangeTotals(in, opt, ranges)

	// RangeTotals starts a range at or before the first point at 0 (rows
	// of the first second can already add distance or elevation), so
	// ranges tiling the activity sum to its effective totals.
	var set detailFieldSet
	bases := make([]float64, len(rows))
	for i := range rows {
		bases[i] = rows[i].timeBase()
	}
	for j, i := range idx {
		rg := ranges[j]
		if bases[i] <= 0 {
			// No device time basis: the range's duration.
			bases[i] = max(0, rg.End.Sub(rg.Start).Seconds())
		}
		set |= applyDetailRangeTotal(rows[i], totals[j], bases[i], distance, opt)
	}
	return set, bases, nil
}

func readEffectiveDetailPoints(ctx context.Context, q Querier, src model.EffectiveStreamSources, queryWindow effectiveDetailWindowQuery) ([]model.StreamPoint, error) {
	sqlRows, err := queryWindow(ctx, q, src)
	if err != nil {
		return nil, fmt.Errorf("effective details: stream: %w", err)
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	for sqlRows.Next() {
		var p model.StreamPoint
		if err := sqlRows.Scan(&p.Time, &p.Lat, &p.Lng, &p.SpeedMS, &p.AltitudeM, &p.DistanceM, &p.GpsAccuracyM); err != nil {
			sqlRows.Close()
			return nil, fmt.Errorf("effective details: scan stream point: %w", err)
		}
		pts = append(pts, p)
	}
	sqlRows.Close()
	if err := sqlRows.Err(); err != nil {
		return nil, fmt.Errorf("effective details: stream: %w", err)
	}
	return pts, nil
}

func applyDetailRangeTotal(r detailRow, t valuecheck.RangeTotal, base float64, distance bool, opt valuecheck.RangeOptions) detailFieldSet {
	var set detailFieldSet
	if distance && t.DistanceM != nil {
		d := *t.DistanceM
		*r.distanceM = new(d)
		set |= detailFieldDistance
		if base > 0 {
			*r.avgSpeedMS = new(d / base)
			set |= detailFieldAvgSpeed
		}
		if t.MaxSpeedMS != nil {
			*r.maxSpeedMS = new(*t.MaxSpeedMS)
			set |= detailFieldMaxSpeed
		}
	}
	if opt.MovingTime && t.MovingS != nil {
		*r.movingS = new(*t.MovingS)
		set |= detailFieldMovingTime
	}
	if opt.Elevation && t.GainM != nil && t.LossM != nil {
		r.setAscent(int(math.Round(*t.GainM)))
		r.setDescent(int(math.Round(*t.LossM)))
		set |= detailFieldAscent | detailFieldDescent
	}
	return set
}

func adjustStoredDetails[T any](ctx context.Context, q Querier, activityID string, entries []T, asDetail func(*T) detailRow, queryWindow effectiveDetailWindowQuery) (detailFieldSet, []float64, error) {
	src, err := LoadEffectiveDetailSources(ctx, q, activityID)
	if err != nil {
		return 0, nil, err
	}
	rows := make([]detailRow, len(entries))
	for i := range entries {
		rows[i] = asDetail(&entries[i])
	}
	return adjustDetailRowsWithWindow(ctx, q, src, rows, queryWindow)
}

func lapDetailRow(l *model.LapResponse) detailRow {
	return detailRow{
		start: l.StartTime, end: l.EndTime, elapsedS: l.TotalElapsedTimeS, timerS: l.TotalTimerTimeS,
		movingS: &l.TotalMovingTimeS, distanceM: &l.TotalDistanceM,
		avgSpeedMS: &l.AvgSpeedMS, maxSpeedMS: &l.MaxSpeedMS,
		setAscent:  func(v int) { l.TotalAscentM = new(v) },
		setDescent: func(v int) { l.TotalDescentM = new(v) },
	}
}

func splitDetailRow(s *model.SplitResponse) detailRow {
	return detailRow{
		start: s.StartTime, end: s.EndTime, elapsedS: s.TotalElapsedTimeS, timerS: s.TotalTimerTimeS,
		movingS: &s.TotalMovingTimeS, distanceM: &s.TotalDistanceM,
		avgSpeedMS: &s.AvgSpeedMS, maxSpeedMS: &s.MaxSpeedMS,
		setAscent:  func(v int) { s.TotalAscentM = new(v) },
		setDescent: func(v int) { s.TotalDescentM = new(v) },
	}
}

func segmentLapDetailRow(l *model.SegmentLapRecord) detailRow {
	// A segment lap has no end time column: its range ends after the
	// elapsed time.
	return detailRow{
		start: l.StartTime, elapsedS: l.TotalElapsedTimeS, timerS: l.TotalTimerTimeS,
		movingS: &l.TotalMovingTimeS, distanceM: &l.TotalDistanceM,
		avgSpeedMS: &l.AvgSpeedMs, maxSpeedMS: &l.MaxSpeedMs,
		setAscent:  func(v int) { l.TotalAscentM = new(int32(v)) },
		setDescent: func(v int) { l.TotalDescentM = new(int32(v)) },
	}
}

// GetEffectiveLaps is GetLaps with distance, speed, moving time and
// elevation adjusted to the effective values. The []string lists the
// adjusted fields (nil when the stored rows are returned).
func (db *DB) GetEffectiveLaps(ctx context.Context, activityID string) ([]model.LapResponse, []string, error) {
	return getEffectiveLaps(ctx, db.Pool, activityID, queryStoredDetailWindow)
}

func getEffectiveLaps(ctx context.Context, q Querier, activityID string, queryWindow effectiveDetailWindowQuery) ([]model.LapResponse, []string, error) {
	laps, err := getLaps(ctx, q, activityID)
	if err != nil || len(laps) == 0 {
		return laps, nil, err
	}
	set, _, err := adjustStoredDetails(ctx, q, activityID, laps, lapDetailRow, queryWindow)
	if err != nil {
		return nil, nil, err
	}
	return laps, set.names(), nil
}

// GetEffectiveSplits is GetSplits and GetSplitSummaries with the splits
// adjusted like GetEffectiveLaps. A summary of a split type whose splits
// were adjusted carries the sums of the returned splits of that type
// (distance, moving time, ascent, descent), the average speed over their
// summed device time bases and the maximum of their maximum speeds; other
// summaries stay as stored.
func (db *DB) GetEffectiveSplits(ctx context.Context, activityID string) ([]model.SplitResponse, []model.SplitSummaryResponse, []string, error) {
	return getEffectiveSplits(ctx, db.Pool, activityID, queryStoredDetailWindow)
}

func getEffectiveSplits(ctx context.Context, q Querier, activityID string, queryWindow effectiveDetailWindowQuery) ([]model.SplitResponse, []model.SplitSummaryResponse, []string, error) {
	splits, err := getSplits(ctx, q, activityID)
	if err != nil {
		return nil, nil, nil, err
	}
	summaries, err := getSplitSummaries(ctx, q, activityID)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(splits) == 0 {
		return splits, summaries, nil, nil
	}
	set, bases, err := adjustStoredDetails(ctx, q, activityID, splits, splitDetailRow, queryWindow)
	if err != nil {
		return nil, nil, nil, err
	}
	if set != 0 {
		set |= adjustSplitSummaries(splits, bases, summaries, set)
	}
	return splits, summaries, set.names(), nil
}

// adjustSplitSummaries recomputes the summaries from the adjusted splits
// (set: the fields adjusted on the splits; bases: the device time base of
// each split) and returns the fields it changed.
func adjustSplitSummaries(splits []model.SplitResponse, bases []float64, summaries []model.SplitSummaryResponse, set detailFieldSet) detailFieldSet {
	var changed detailFieldSet
	for k := range summaries {
		sm := &summaries[k]
		var (
			n                     int
			distM, movingS, baseS float64
			hasDist, hasMoving    bool
			gain, loss            int
			hasGain, hasLoss      bool
			speedDistM            float64
			maxSpeed              *float64
		)
		for i := range splits {
			s := &splits[i]
			if s.SplitType != sm.SplitType {
				continue
			}
			n++
			if s.TotalDistanceM != nil {
				distM += *s.TotalDistanceM
				hasDist = true
				if bases[i] > 0 {
					speedDistM += *s.TotalDistanceM
					baseS += bases[i]
				}
			}
			if s.TotalMovingTimeS != nil {
				movingS += *s.TotalMovingTimeS
				hasMoving = true
			}
			if s.TotalAscentM != nil {
				gain += *s.TotalAscentM
				hasGain = true
			}
			if s.TotalDescentM != nil {
				loss += *s.TotalDescentM
				hasLoss = true
			}
			if s.MaxSpeedMS != nil && (maxSpeed == nil || *s.MaxSpeedMS > *maxSpeed) {
				maxSpeed = s.MaxSpeedMS
			}
		}
		if n == 0 {
			continue
		}
		if set&detailFieldDistance != 0 && hasDist {
			sm.TotalDistanceM = new(distM)
			changed |= detailFieldDistance
			if baseS > 0 {
				sm.AvgSpeedMS = new(speedDistM / baseS)
				changed |= detailFieldAvgSpeed
			}
		}
		if set&detailFieldMaxSpeed != 0 && maxSpeed != nil {
			sm.MaxSpeedMS = new(*maxSpeed)
			changed |= detailFieldMaxSpeed
		}
		if set&detailFieldMovingTime != 0 && hasMoving {
			sm.TotalMovingTimeS = new(movingS)
			changed |= detailFieldMovingTime
		}
		if set&detailFieldAscent != 0 && hasGain {
			sm.TotalAscentM = new(gain)
			changed |= detailFieldAscent
		}
		if set&detailFieldDescent != 0 && hasLoss {
			sm.TotalDescentM = new(loss)
			changed |= detailFieldDescent
		}
	}
	return changed
}

// GetEffectiveSegmentLaps is GetActivitySegmentLaps with the page of
// segment laps adjusted like GetEffectiveLaps; a segment lap's range is
// [start, start + elapsed].
func (db *DB) GetEffectiveSegmentLaps(ctx context.Context, activityID string, limit, offset int) ([]model.SegmentLapRecord, []string, error) {
	return getEffectiveSegmentLaps(ctx, db.Pool, activityID, limit, offset, queryStoredDetailWindow)
}

func getEffectiveSegmentLaps(ctx context.Context, q Querier, activityID string, limit, offset int, queryWindow effectiveDetailWindowQuery) ([]model.SegmentLapRecord, []string, error) {
	laps, err := getActivitySegmentLaps(ctx, q, activityID, limit, offset)
	if err != nil || len(laps) == 0 {
		return laps, nil, err
	}
	set, _, err := adjustStoredDetails(ctx, q, activityID, laps, segmentLapDetailRow, queryWindow)
	if err != nil {
		return nil, nil, err
	}
	return laps, set.names(), nil
}
