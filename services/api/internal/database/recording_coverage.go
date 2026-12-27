package database

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ImprovesRecording compares raw recordings under the caller's lock, both
// before storage and again in the transaction assigning the original.
func ImprovesRecording(ctx context.Context, q Querier, a *model.Activity, data *model.ActivityData) (bool, error) {
	if len(data.Streams) == 0 && len(data.TrackPoints) < 2 {
		return false, nil
	}
	points := streamsForStorage(data.Streams).Points
	next, _ := activitytime.Stored(data.StartedAt, &data.EndedAt, &data.ElapsedTimeS, nil)
	span, gaps := recordingTimes(next, points)
	stored, err := storedStreamCoverage(ctx, q, a.ID, gaps)
	if err != nil {
		return false, err
	}
	old, _ := activitytime.Stored(a.StartedAt, a.EndedAt, a.ElapsedTimeS, nil)
	if stored.points > 0 {
		// A track alone cannot replace samples, even if they contain
		// only timestamps and calculated values.
		if len(points) == 0 || stored.uncovered > stored.points/50 {
			return false, nil
		}
		old.Start, old.End = *stored.first, *stored.last
	}
	track, ok, err := preservesRecordingRows(ctx, q, a.ID, data, old)
	if err != nil || !ok {
		return false, err
	}
	if stored.points == 0 && track >= 2 && !coversSpan(old, span) {
		return false, nil
	}
	stored.includeTrack(track)
	if err := stored.loadDeveloperCounts(ctx, q, a.ID); err != nil {
		return false, err
	}
	incoming := parsedStreamCoverage(points)
	incoming.includeTrack(len(data.TrackPoints))
	return incoming.improves(stored), nil
}

type recordingGaps = pgtype.Multirange[pgtype.Range[time.Time]]

// Session edges count only if they connect to an actual sample. Work at
// storage precision so two identical sparse recordings cover one another.
func recordingTimes(session activitytime.Window, points []model.StreamPoint) (activitytime.Window, recordingGaps) {
	if len(points) == 0 {
		return session, nil
	}
	marks := make([]int64, 0, len(points)+2)
	for i := range points {
		marks = append(marks, points[i].Time.UnixMicro())
	}
	maxGap := time.Minute.Microseconds()
	samples := marks
	for _, edge := range []int64{session.Start.UnixMicro(), session.End.UnixMicro()} {
		if slices.ContainsFunc(samples, func(t int64) bool { return t >= edge-maxGap && t <= edge+maxGap }) {
			marks = append(marks, edge)
		}
	}
	slices.Sort(marks)
	first, last := time.UnixMicro(marks[0]), time.UnixMicro(marks[len(marks)-1])
	// Open bounds keep each sample itself covered, including an isolated
	// point between two gaps. Send all ranges as one query parameter.
	gaps := recordingGaps{{LowerType: pgtype.Unbounded, Upper: first, UpperType: pgtype.Exclusive, Valid: true}}
	for i, at := range marks[1:] {
		if at-marks[i] > maxGap {
			gaps = append(gaps, pgtype.Range[time.Time]{
				Lower: time.UnixMicro(marks[i]), LowerType: pgtype.Exclusive,
				Upper: time.UnixMicro(at), UpperType: pgtype.Exclusive, Valid: true,
			})
		}
	}
	gaps = append(gaps, pgtype.Range[time.Time]{Lower: last, LowerType: pgtype.Exclusive, UpperType: pgtype.Unbounded, Valid: true})
	return activitytime.Window{Start: first, End: last}, gaps
}

// A stored track without timed samples has only its session span.
func coversSpan(old, next activitytime.Window) bool {
	lo, hi := old.Start.UnixMicro(), old.End.UnixMicro()
	return hi <= lo || max(0, next.Start.UnixMicro()-lo)+max(0, hi-next.End.UnixMicro()) <= (hi-lo)/50
}

type streamCoverage struct {
	points       int64
	uncovered    int64
	counts       map[string]int64
	first, last  *time.Time
	hasDeveloper bool
}

// High-rate track vertices must not inflate a share. A track without
// corresponding stream positions is still evidence of a recorded route.
func (c *streamCoverage) includeTrack(vertices int) {
	if c.counts["position"] != 0 || vertices < 2 {
		return
	}
	if c.points == 0 {
		c.points = int64(vertices)
	}
	c.counts["position"] = min(c.points, int64(vertices))
}

func (c streamCoverage) improves(old streamCoverage) bool {
	if c.points == 0 {
		return false
	}
	// Compare fractions exactly, including sparse stored measurements.
	for key, n := range old.counts {
		if c.counts[key]*old.points*10 < n*c.points*9 {
			return false
		}
	}
	for key, n := range c.counts {
		if old.counts[key] == 0 && n*10 >= c.points {
			return true
		}
	}
	return false
}

var recordingMeasurements = slices.DeleteFunc(activityutil.StreamScalars(), func(s activityutil.StreamScalar) bool { return s.Present == nil })

func parsedStreamCoverage(points []model.StreamPoint) streamCoverage {
	c := streamCoverage{points: int64(len(points)), counts: make(map[string]int64)}
	counts := make([]int64, len(recordingMeasurements))
	for i := range points {
		p := &points[i]
		for j, field := range recordingMeasurements {
			if field.Present(p) {
				counts[j]++
			}
		}
		if p.Lat != nil && p.Lng != nil {
			c.counts["position"]++
		}
		c.countDeveloperValues(p.DeveloperFields)
	}
	c.addScalars(counts)
	return c
}

func (c streamCoverage) countDeveloperValues(fields map[string]any) {
	for key, v := range fields {
		if v == nil {
			continue
		}
		if key == model.DeveloperPowerField {
			if watts := activityutil.DeveloperPower(fields); watts == nil || *watts <= 0 {
				continue
			}
		}
		c.addDeveloper(key, 1)
	}
}

func (c streamCoverage) addDeveloper(key string, n int64) {
	// The cumulative radar counter is also promoted to radar_total_count.
	if key != model.DeveloperFieldsFormatKey && key != "radar_total" {
		c.counts["developer:"+key] += n
	}
}

func (c streamCoverage) addScalars(counts []int64) {
	for i, n := range counts {
		if n > 0 {
			c.counts[recordingMeasurements[i].Column] = n
		}
	}
}

// Aggregate in the database. Returning the full stream during both
// decisions would transfer every sample and hold the lock during decoding.
var measurementCountsSQL = func() string {
	columns := make([]string, len(recordingMeasurements))
	for i, f := range recordingMeasurements {
		columns[i] = "count(" + f.Column + ")"
		if f.PositiveOnly {
			columns[i] = "count(*) FILTER (WHERE " + f.Column + " > 0)"
		}
	}
	return strings.Join(columns, ",")
}()

func storedStreamCoverage(ctx context.Context, q Querier, id string, gaps recordingGaps) (streamCoverage, error) {
	c := streamCoverage{counts: make(map[string]int64)}
	err := loadActivityStreamRows(ctx, q, id, `SELECT count(*),min(time),max(time),
    count(*) FILTER (WHERE time <@ $2::tstzmultirange),
    count(*) FILTER (WHERE lat IS NOT NULL AND lng IS NOT NULL),
    count(developer_fields)>0, ARRAY[`+measurementCountsSQL+`]
    FROM activity_streams WHERE activity_id=$1`, "", []any{gaps}, nil,
		func() { clear(c.counts) }, func(rows pgx.Rows) error {
			var position int64
			var counts []int64
			if err := rows.Scan(&c.points, &c.first, &c.last, &c.uncovered, &position, &c.hasDeveloper, &counts); err != nil {
				return err
			}
			if position > 0 {
				c.counts["position"] = position
			}
			c.addScalars(counts)
			return nil
		})
	if err != nil {
		return c, fmt.Errorf("read recording coverage: %w", err)
	}
	return c, nil
}

// Only recordings with developer data need to expand JSON. Keep the keys
// separate from built-in columns, including a second power measurement.
func (c streamCoverage) loadDeveloperCounts(ctx context.Context, q Querier, id string) error {
	if !c.hasDeveloper {
		return nil
	}
	counts := make(map[string]int64)
	err := loadActivityStreamRows(ctx, q, id, `SELECT d.key,count(*)
 FROM activity_streams CROSS JOIN LATERAL jsonb_each(
  CASE WHEN jsonb_typeof(developer_fields)='object' THEN developer_fields END) d
 WHERE activity_id=$1 AND d.value<>'null'::jsonb
 AND (d.key<>'`+model.DeveloperPowerField+`' OR `+DeveloperPowerSQL+`>0)`, " GROUP BY d.key", nil, nil,
		func() { clear(counts) }, func(rows pgx.Rows) error {
			var key string
			var n int64
			if err := rows.Scan(&key, &n); err != nil {
				return err
			}
			counts[key] = n
			return nil
		})
	if err != nil {
		return fmt.Errorf("read developer coverage: %w", err)
	}
	for key, n := range counts {
		c.addDeveloper(key, n)
	}
	return nil
}
