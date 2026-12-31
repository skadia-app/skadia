package database

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Effective stream layer: per-point distance, speed and grade that agree
// with the effective totals of an activity.
//
// Every activity is loaded inside its window [started_at, ended_at] in the
// order of the check (time, then device distance). An activity whose
// distance is the file value and whose altitude is not from the elevation
// model keeps its stored values; for any other activity the per-point values
// are derived from the stored rows with valuecheck.DeriveEffective. Nothing
// derived is stored. A window that holds none of the activity's rows (it
// ends at or before its start, or misses the rows) loads the rows
// unwindowed with their stored values and reports the load stale
// (queryEffectiveRows).

// streamCapacityHintMax bounds a capacity hint against a corrupt
// point_count (about twice the largest stream seen).
const streamCapacityHintMax = 150_000

// streamCapacityHint returns the expected row count of a stream load.
// pointCount is activity_tracks.point_count (0 when unknown): devices often
// write two rows per second, so twice the track points covers most loads.
// windowS is the activity window in whole seconds for a windowed load, < 0
// for an unwindowed load or an open window; at most four rows per second
// are expected inside a window. The result is 0 when nothing is known.
func streamCapacityHint(pointCount int, windowS int64) int {
	// Plain comparisons: a test file of this package declares min(int, int).
	var n int64
	switch {
	case pointCount > 0:
		n = 2 * int64(pointCount)
		if windowS >= 0 && 4*(windowS+1) < n {
			n = 4 * (windowS + 1)
		}
	case windowS >= 0:
		n = windowS + 1
	default:
		return 0
	}
	if n > streamCapacityHintMax {
		n = streamCapacityHintMax
	}
	return int(n)
}

// EffectiveStreamMeta describes an effective stream load.
type EffectiveStreamMeta struct {
	Sources model.EffectiveStreamSources
	// DerivedFields lists the stream fields replaced or dropped by the
	// layer (model.EffectiveStreamSources.DerivedFields); nil when the
	// stored values were returned.
	DerivedFields []string
	// Stale reports that the per-point values may disagree with the
	// effective totals: the stored decision does not match the current
	// derivation (another algorithm version, a gps total off the applied
	// value), the decision could not be derived (stored values returned),
	// or the distance mirror is not backed by a decision.
	Stale bool
}

// MergedActivitySQL is a condition on the activities row alias: the activity
// was merged from several recordings, and its stream holds the points of all
// of them.
func MergedActivitySQL(alias string) string {
	return `(COALESCE(` + alias + `.source, '') = 'fusion')`
}

// GetRecordingKind returns the recording kind of an activity. It does not check
// ownership.
func (db *DB) GetRecordingKind(ctx context.Context, activityID string) (model.RecordingKind, error) {
	return LoadRecordingKind(ctx, db.Pool, activityID)
}

// LoadRecordingKind is GetRecordingKind on q.
func LoadRecordingKind(ctx context.Context, q Querier, activityID string) (model.RecordingKind, error) {
	var merged bool
	var sportType string
	err := q.QueryRow(ctx, `SELECT `+MergedActivitySQL("a")+`, COALESCE(a.sport_type, '') FROM activities a WHERE a.id = $1`,
		activityID).Scan(&merged, &sportType)
	return model.NewRecordingKind(merged, sportType), err
}

// effectiveStreamSourcesSelectSQL and effectiveStreamSourcesJoinSQL are the
// columns and joins of the effective stream sources of activities a
// (scanned by effectiveStreamSourceRow). Callers append columns after the
// select list and joins after the join list.
var (
	effectiveStreamSourcesSelectSQL = `SELECT a.id::text, a.started_at, a.ended_at, a.distance_source, a.elevation_source, ` + MergedActivitySQL("a") + `, COALESCE(a.sport_type, ''),
		       d.source, d.applied_value, d.algorithm_version, d.reason_code,
		       t.point_count`
	effectiveStreamSourcesJoinSQL = `
		FROM public.activities a
		LEFT JOIN public.activity_value_decisions d ON d.activity_id = a.id AND d.metric = 'distance'
		LEFT JOIN public.activity_tracks t ON t.activity_id = a.id`
)

// effectiveStreamSourceRow holds the scanned columns of
// effectiveStreamSourcesSelectSQL.
type effectiveStreamSourceRow struct {
	s                            model.EffectiveStreamSources
	sportType                    string
	distMirror, elevMirror       *string
	decSource, reason            *string
	algorithmVersion, pointCount *int
}

// dest returns the scan destinations of effectiveStreamSourcesSelectSQL.
func (r *effectiveStreamSourceRow) dest() []any {
	return []any{&r.s.ActivityID, &r.s.StartedAt, &r.s.EndedAt, &r.distMirror, &r.elevMirror, &r.s.Merged, &r.sportType,
		&r.decSource, &r.s.DistanceAppliedM, &r.algorithmVersion, &r.reason, &r.pointCount}
}

// sources resolves the scanned columns to the effective stream sources.
func (r *effectiveStreamSourceRow) sources() model.EffectiveStreamSources {
	s := r.s
	s.RecordingKind = model.NewRecordingKind(s.Merged, r.sportType)
	s.DistanceSource = string(valuecheck.SourceFile)
	if strOrEmpty(r.distMirror) == "computed" {
		src := valuecheck.Source(strOrEmpty(r.decSource))
		if (src == valuecheck.SourceGPS || src == valuecheck.SourceGroup) && !isValueFallbackReason(strOrEmpty(r.reason)) {
			s.DistanceSource = string(src)
		} else {
			s.MirrorStale = true
			slog.Debug("effective streams: computed distance without an applicable decision",
				"activity_id", s.ActivityID, "source", strOrEmpty(r.decSource), "reason_code", strOrEmpty(r.reason))
		}
	}
	if r.algorithmVersion != nil {
		s.AlgorithmVersion = *r.algorithmVersion
	}
	s.ElevationDEM = strOrEmpty(r.elevMirror) == "dem"
	windowS := int64(-1)
	if s.EndedAt != nil {
		if d := s.EndedAt.Sub(s.StartedAt); d > 0 {
			windowS = int64(d / time.Second)
		} else {
			windowS = 0
		}
	}
	pc := 0
	if r.pointCount != nil {
		pc = *r.pointCount
	}
	s.PointCountHint = streamCapacityHint(pc, windowS)
	return s
}

// LoadEffectiveStreamSources loads the effective stream sources of the
// given activities with one query. Ids without an activity are absent from
// the map. It does not check ownership; callers load only ids they may
// read.
func LoadEffectiveStreamSources(ctx context.Context, q Querier, activityIDs []string) (map[string]model.EffectiveStreamSources, error) {
	out := make(map[string]model.EffectiveStreamSources, len(activityIDs))
	if len(activityIDs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, effectiveStreamSourcesSelectSQL+effectiveStreamSourcesJoinSQL+`
		WHERE a.id = ANY($1::uuid[])`, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("effective stream sources query: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r effectiveStreamSourceRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, fmt.Errorf("effective stream sources scan: %w", err)
		}
		s := r.sources()
		out[s.ActivityID] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("effective stream sources rows: %w", err)
	}
	return out, nil
}

// loadEffectiveStreamSource loads the sources of one activity. An unknown
// id gets file sources, so the raw loader runs and returns what it returns
// for that id.
func loadEffectiveStreamSource(ctx context.Context, q Querier, activityID string) (model.EffectiveStreamSources, error) {
	m, err := LoadEffectiveStreamSources(ctx, q, []string{activityID})
	if err != nil {
		return model.EffectiveStreamSources{}, err
	}
	if s, ok := m[activityID]; ok {
		return s, nil
	}
	return model.EffectiveStreamSources{ActivityID: activityID, DistanceSource: string(valuecheck.SourceFile)}, nil
}

// Effective loads: the activity window, ordered like the check's stream
// (time, then device distance, so rows of one second keep a stable
// order). An open window end passes NULL. Every load has a windowed text
// and an unwindowed one with the same columns and order (effectiveLoad);
// the unwindowed text is the fallback of a window that holds none of the activity's rows. The
// unwindowed texts end at their WHERE conditions; their order follows
// separately (effectiveAllOrderSQL, pmcFileOrderSQL) so the stored stream
// time range can bound them (loadActivityStreamRows).
const (
	effectiveWindowFilterSQL = `
        WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
        ORDER BY time ASC, distance_m ASC NULLS LAST`
	effectiveWindowSQL = ` FROM activity_streams` + effectiveWindowFilterSQL
	effectiveAllSQL    = ` FROM activity_streams
		WHERE activity_id = $1`
	effectiveAllOrderSQL = `
		ORDER BY time ASC, distance_m ASC NULLS LAST`

	// DeveloperPowerSQL is the numeric developer field model.DeveloperPowerField.
	DeveloperPowerSQL = `CASE WHEN jsonb_typeof(developer_fields->'` + model.DeveloperPowerField + `') = 'number'
		THEN (developer_fields->>'` + model.DeveloperPowerField + `')::float8 END`

	// Column sets. A derived load reads what the derivation needs besides
	// the loader's own columns; a file-only load reads the columns of its
	// raw counterpart.
	effectiveFullCols     = `SELECT ` + streamPointColumnsSQL
	effectiveLightCols    = `SELECT time, distance_m, altitude_m, power_w, ` + DeveloperPowerSQL + `, gps_accuracy_m, lat, lng`
	effectiveLightRawCols = `SELECT time, distance_m, altitude_m, power_w, ` + DeveloperPowerSQL + `, gps_accuracy_m`
	effectivePMCCols      = `SELECT ` + pmcColumnsSQL + `, lat, lng, altitude_m, distance_m, gps_accuracy_m`
	effectivePMCRawCols   = `SELECT ` + pmcColumnsSQL + `, distance_m`
	effectiveGPSCols      = `SELECT time, lat, lng, speed_ms, heart_rate, power_w, ` + DeveloperPowerSQL + `, altitude_m, distance_m, gps_accuracy_m`

	// derivationInputColumnsSQL are the fields the derivation and the value
	// check read (GetEffectiveStreams hands the same ones to the
	// derivation); scan them with derivationInputScanDest.
	derivationInputColumnsSQL = `time, lat, lng, altitude_m, speed_ms, distance_m, gps_accuracy_m`
	effectiveDeriveCols       = `SELECT ` + derivationInputColumnsSQL

	effectiveFullSQL = effectiveFullCols + effectiveWindowSQL
)

// effectiveLoad is the SQL of one effective load: window takes the activity
// id, window start and window end (queryEffectiveWindow); all + allOrder is
// the unwindowed load, which takes the activity id (loadActivityStreamRows).
type effectiveLoad struct{ window, all, allOrder string }

func newEffectiveLoad(cols string) effectiveLoad {
	return effectiveLoad{window: cols + effectiveWindowSQL, all: cols + effectiveAllSQL, allOrder: effectiveAllOrderSQL}
}

// derivationInputScanDest returns the scan targets of
// derivationInputColumnsSQL in p.
func derivationInputScanDest(p *model.StreamPoint) []any {
	return []any{&p.Time, &p.Lat, &p.Lng, &p.AltitudeM, &p.SpeedMS, &p.DistanceM, &p.GpsAccuracyM}
}

var (
	effectiveFullLoad     = newEffectiveLoad(effectiveFullCols)
	effectiveLightLoad    = newEffectiveLoad(effectiveLightCols)
	effectiveLightRawLoad = newEffectiveLoad(effectiveLightRawCols)
	effectivePMCLoad      = newEffectiveLoad(effectivePMCCols)
	effectivePMCRawLoad   = effectiveLoad{window: pmcFileWindowSQL, all: pmcFileSQL, allOrder: pmcFileOrderSQL}
	effectiveGPSLoad      = newEffectiveLoad(effectiveGPSCols)
	effectiveDeriveLoad   = newEffectiveLoad(effectiveDeriveCols)
)

// queryEffectiveWindow runs one of the windowed loads for src. The statement
// is not prepared on the connection: a cached prepared statement switches
// to a generic plan over every chunk of the hypertable after a few
// executions, while a one-off statement is always planned for its window.
func queryEffectiveWindow(ctx context.Context, q Querier, sql string, src model.EffectiveStreamSources) (pgx.Rows, error) {
	return q.Query(ctx, sql, pgx.QueryExecModeCacheDescribe, src.ActivityID, src.StartedAt, src.EndedAt)
}

// queryEffectiveRows runs the load of src and calls scan for every row.
// The load is windowed; when the window is degenerate, or holds none of the
// rows the load selects, the unwindowed text runs instead, so an activity
// whose stored window misses its rows still shows them. unwindowed reports
// that rows came from the unwindowed text; the caller serves them as stored
// and stale. The unwindowed text runs only after an empty windowed result,
// so the common load stays one windowed query. It is bounded by the stored
// stream time range when that is valid (loadActivityStreamRows); reset
// discards rows scanned by a bounded load that has to run again unbounded.
func queryEffectiveRows(ctx context.Context, q Querier, load effectiveLoad, src model.EffectiveStreamSources,
	reset func(), scan func(pgx.Rows) error) (unwindowed bool, err error) {
	if !src.WindowDegenerate() {
		rows, err := queryEffectiveWindow(ctx, q, load.window, src)
		n, err := scanEffectiveRows(rows, err, scan)
		if err != nil || n > 0 {
			return false, err
		}
	}
	n := 0
	err = loadActivityStreamRows(ctx, q, src.ActivityID, load.all, load.allOrder, nil, nil,
		func() { n = 0; reset() },
		func(rows pgx.Rows) error {
			if err := scan(rows); err != nil {
				return err
			}
			n++
			return nil
		})
	if err != nil {
		return false, err
	}
	if n > 0 {
		slog.Debug("effective streams: no stream row inside the activity window, unwindowed rows loaded",
			"activity_id", src.ActivityID, "started_at", src.StartedAt, "ended_at", src.EndedAt, "rows", n)
	}
	return n > 0, nil
}

// scanEffectiveRows scans rows (from a query that returned err) with scan
// and closes them; it returns the number of rows scanned.
func scanEffectiveRows(rows pgx.Rows, err error, scan func(pgx.Rows) error) (int, error) {
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		if err := scan(rows); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// unwindowedMeta is the load description of rows served unwindowed: the
// stored values, stale (the window and the effective totals do not cover
// them).
func unwindowedMeta(src model.EffectiveStreamSources) EffectiveStreamMeta {
	return EffectiveStreamMeta{Sources: src, Stale: true}
}

// effectiveDerivation is the outcome of deriving one loaded window.
type effectiveDerivation struct {
	points valuecheck.EffectivePoints
	// apply is false when the stored values stay (nothing to derive, or
	// the source could not be derived).
	apply         bool
	grade         bool // GradePct was derived (apply is true)
	altitudeIsDEM bool // device altitude rates are dropped (apply is true)
	stale         bool
}

// deriveEffectiveWindow derives the effective per-point values of the
// windowed rows pts for src. withGrade asks for the grade (a load without a
// grade field skips it). Paused intervals are read only when something is
// derived.
func deriveEffectiveWindow(ctx context.Context, q Querier, src model.EffectiveStreamSources, pts []model.StreamPoint, withGrade bool) (effectiveDerivation, error) {
	grade := withGrade && src.DerivesGrade()
	if !src.DerivesDistance() && !grade {
		return effectiveDerivation{stale: src.MirrorStale}, nil
	}
	in, err := loadEffectiveInput(ctx, q, src, pts)
	if err != nil {
		return effectiveDerivation{stale: src.MirrorStale}, err
	}
	d, _ := deriveEffectiveInput(src, in, grade)
	return d, nil
}

// loadEffectiveInput builds the derivation input of the windowed rows pts:
// the activity window and its timer pauses (not read without rows).
func loadEffectiveInput(ctx context.Context, q Querier, src model.EffectiveStreamSources, pts []model.StreamPoint) (valuecheck.Input, error) {
	in := valuecheck.Input{Points: pts, Start: src.StartedAt}
	if src.EndedAt != nil {
		in.End = *src.EndedAt
	}
	if len(pts) == 0 {
		return in, nil
	}
	paused, err := loadValueCheckPauses(ctx, q, src.ActivityID, in.End)
	if err != nil {
		return in, err
	}
	in.Paused = paused
	return in, nil
}

// deriveEffectiveInput derives the effective per-point values of in (from
// loadEffectiveInput) for src; grade derives the grade. It also returns the
// cleaned distance the derivation used (nil for a file distance or when
// nothing was derived), so callers deriving more values of the same input
// do not clean it again.
func deriveEffectiveInput(src model.EffectiveStreamSources, in valuecheck.Input, grade bool) (effectiveDerivation, *valuecheck.DistanceResult) {
	res := effectiveDerivation{stale: src.MirrorStale}
	if !src.DerivesDistance() && !grade {
		return res, nil
	}
	opt := valuecheck.EffectiveOptions{
		Distance:      valuecheck.SourceFile,
		AltitudeIsDEM: src.ElevationDEM,
		DeriveGrade:   grade,
	}
	if src.DerivesDistance() {
		opt.Distance = valuecheck.Source(src.DistanceSource)
		if src.AlgorithmVersion != valuecheck.AlgorithmVersion {
			res.stale = true
			slog.Debug("effective streams: decision from another algorithm version",
				"activity_id", src.ActivityID, "algorithm_version", src.AlgorithmVersion)
		}
		if opt.Distance == valuecheck.SourceGroup {
			if src.DistanceAppliedM == nil || !(*src.DistanceAppliedM > 0) {
				res.stale = true
				slog.Debug("effective streams: group distance without a positive applied value", "activity_id", src.ActivityID)
				return res, nil
			}
			opt.GroupTargetM = *src.DistanceAppliedM
		}
	}
	if len(in.Points) == 0 {
		return res, nil
	}
	ep, dist := valuecheck.DeriveEffectiveWithDistance(in, opt)
	if !ep.OK {
		res.stale = true
		slog.Debug("effective streams: distance not derivable, stored values kept",
			"activity_id", src.ActivityID, "source", src.DistanceSource)
		return res, dist
	}
	if opt.Distance == valuecheck.SourceGPS {
		switch {
		case src.DistanceAppliedM == nil:
			res.stale = true
			slog.Debug("effective streams: gps distance without an applied value", "activity_id", src.ActivityID)
		case math.Abs(ep.TotalM-*src.DistanceAppliedM) > max(1, 0.001*math.Abs(*src.DistanceAppliedM)):
			res.stale = true
			slog.Debug("effective streams: derived gps distance differs from the applied value",
				"activity_id", src.ActivityID, "derived_m", ep.TotalM, "applied_m", *src.DistanceAppliedM)
		}
	}
	res.points, res.apply, res.grade, res.altitudeIsDEM = ep, true, grade, src.ElevationDEM
	return res, dist
}

// meta returns the load description of a derivation.
func (d effectiveDerivation) meta(src model.EffectiveStreamSources) EffectiveStreamMeta {
	m := EffectiveStreamMeta{Sources: src, Stale: d.stale}
	if d.apply {
		m.DerivedFields = src.DerivedFields()
	}
	return m
}

// applyToPoints writes the derived values into the rows.
func (d effectiveDerivation) applyToPoints(pts []model.StreamPoint) {
	if !d.apply {
		return
	}
	cum, speed, grade := d.points.CumulativeM, d.points.SpeedMS, d.points.GradePct
	for i := range pts {
		if cum != nil {
			pts[i].DistanceM = &cum[i]
			pts[i].SpeedMS = speed[i]
			pts[i].GapSpeedMS = nil
		}
		if d.grade {
			pts[i].GradePct = nil
			if grade != nil {
				pts[i].GradePct = grade[i]
			}
		}
		if d.altitudeIsDEM {
			pts[i].VerticalSpeedMs, pts[i].AscentRateMs = nil, nil
		}
	}
}

// fileMeta is the load description of windowed stored rows.
func fileMeta(src model.EffectiveStreamSources) EffectiveStreamMeta {
	return EffectiveStreamMeta{Sources: src, Stale: src.MirrorStale}
}

// GetEffectiveStreams is GetStreams with effective per-point values, limited
// to the activity window (queryEffectiveRows: rows outside a window that
// holds none of them are served unwindowed, stored and stale). Like in every
// effective load, the power is filled in any case (activityutil.FillPower). A
// cadence that never rises above 0 is left out.
func (db *DB) GetEffectiveStreams(ctx context.Context, activityID string) ([]model.StreamResponse, EffectiveStreamMeta, error) {
	return getEffectiveStreamsWithLoad(ctx, db.Pool, activityID, effectiveFullLoad)
}

// getEffectiveStreamsWithLoad uses one querier for the source, complete rows,
// and timer pauses. The fixed load changes only the authorized read surface;
// window fallback, decoding and derived values remain shared.
func getEffectiveStreamsWithLoad(ctx context.Context, q Querier, activityID string, load effectiveLoad) ([]model.StreamResponse, EffectiveStreamMeta, error) {
	src, err := loadEffectiveStreamSource(ctx, q, activityID)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	streams := make([]model.StreamResponse, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, q, load, src, func() { streams = streams[:0] }, func(rows pgx.Rows) error {
		var s model.StreamResponse
		if err := rows.Scan(streamResponseScanDest(&s)...); err != nil {
			return fmt.Errorf("scan effective stream: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		streams = append(streams, s)
		return nil
	})
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective streams: %w", err)
	}
	activityutil.FillPower(streams, src.RecordingKind,
		func(p *model.StreamResponse) (time.Time, **int16) { return p.Time, &p.PowerW },
		func(p *model.StreamResponse) *float64 { return activityutil.DeveloperPower(p.DeveloperFields) })
	activityutil.ClearIdleCadence(streams, func(p *model.StreamResponse) **int16 { return &p.Cadence })
	switch {
	case unwindowed:
		return streams, unwindowedMeta(src), nil
	case !src.Derives():
		return streams, fileMeta(src), nil
	}

	// The derivation reads only these fields.
	pts := make([]model.StreamPoint, len(streams))
	for i := range streams {
		s := &streams[i]
		pts[i] = model.StreamPoint{Time: s.Time, Lat: s.Lat, Lng: s.Lng, AltitudeM: s.AltitudeM,
			SpeedMS: s.SpeedMS, DistanceM: s.DistanceM, GpsAccuracyM: s.GpsAccuracyM}
	}
	d, err := deriveEffectiveWindow(ctx, q, src, pts, true)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	if d.apply {
		for i := range pts {
			pts[i].GradePct = streams[i].GradePct
		}
		d.applyToPoints(pts)
		for i := range streams {
			s, p := &streams[i], &pts[i]
			s.DistanceM, s.SpeedMS, s.GradePct = p.DistanceM, p.SpeedMS, p.GradePct
			if d.altitudeIsDEM {
				s.VerticalSpeedMs, s.AscentRateMs = nil, nil
			}
			if d.points.CumulativeM != nil {
				s.GapSpeedMS = nil
			}
		}
	}
	return streams, d.meta(src), nil
}

// EffectiveDerivedFieldsTx returns the stream fields the effective stream
// loads of src replace or drop: the DerivedFields of the meta
// GetEffectiveStreams returns. It is nil when they return the stored
// values: nothing is derived, the activity window holds none of the rows,
// or the source cannot be derived from the rows. It reads the window rows
// the derivation needs and derives them in q, so the answer holds for q's
// snapshot.
func EffectiveDerivedFieldsTx(ctx context.Context, q Querier, src model.EffectiveStreamSources) ([]string, error) {
	if !src.Derives() {
		return nil, nil
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, q, effectiveDeriveLoad, src, func() { pts = pts[:0] }, func(rows pgx.Rows) error {
		var p model.StreamPoint
		if err := rows.Scan(derivationInputScanDest(&p)...); err != nil {
			return fmt.Errorf("scan effective derivation input: %w", err)
		}
		pts = append(pts, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("effective derived fields: %w", err)
	}
	if unwindowed {
		return nil, nil
	}
	d, err := deriveEffectiveWindow(ctx, q, src, pts, true)
	if err != nil {
		return nil, fmt.Errorf("effective derived fields: %w", err)
	}
	return d.meta(src).DerivedFields, nil
}

// GetEffectiveStreamPoints is GetStreamPoints with effective per-point
// values, limited to the activity window like GetEffectiveStreams.
func (db *DB) GetEffectiveStreamPoints(ctx context.Context, activityID string) ([]model.StreamPoint, EffectiveStreamMeta, error) {
	src, err := loadEffectiveStreamSource(ctx, db.bestEffortExecutor(ctx), activityID)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	return db.GetEffectiveStreamPointsFor(ctx, src)
}

// GetEffectiveStreamPointsFor is GetEffectiveStreamPoints with sources
// loaded by the caller (LoadEffectiveStreamSources, once per bulk run).
func (db *DB) GetEffectiveStreamPointsFor(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPoint, EffectiveStreamMeta, error) {
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, db.bestEffortExecutor(ctx), effectiveFullLoad, src, func() { pts = pts[:0] }, func(rows pgx.Rows) error {
		var s model.StreamPoint
		if err := rows.Scan(streamPointScanDest(&s)...); err != nil {
			return fmt.Errorf("scan effective stream point: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		pts = append(pts, s)
		return nil
	})
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective stream points: %w", err)
	}
	activityutil.FillStreamPower(pts, src.RecordingKind)
	switch {
	case unwindowed:
		return pts, unwindowedMeta(src), nil
	case !src.Derives():
		return pts, fileMeta(src), nil
	}
	d, err := deriveEffectiveWindow(ctx, db.bestEffortExecutor(ctx), src, pts, true)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	d.applyToPoints(pts)
	return pts, d.meta(src), nil
}

// GetEffectiveStreamPointsLightweight is GetStreamPointsLightweight with the
// effective cumulative distance, limited to the activity window like
// GetEffectiveStreams (unwindowed rows keep their stored values). A derived
// load also reads lat/lng for the derivation; device speed is not read (the
// cumulative distance does not use it).
func (db *DB) GetEffectiveStreamPointsLightweight(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPointLight, error) {
	return GetEffectiveStreamPointsLightweightOn(ctx, db.bestEffortExecutor(ctx), src)
}

// GetEffectiveStreamPointsLightweightOn is GetEffectiveStreamPointsLightweight on q.
func GetEffectiveStreamPointsLightweightOn(ctx context.Context, q Querier, src model.EffectiveStreamSources) ([]model.StreamPointLight, error) {
	if !src.Derives() {
		return getWindowStreamPointsLightweight(ctx, q, src)
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, q, effectiveLightLoad, src, func() { pts = pts[:0] }, func(rows pgx.Rows) error {
		var p model.StreamPoint
		var developerPower *float64
		if err := rows.Scan(&p.Time, &p.DistanceM, &p.AltitudeM, &p.PowerW, &developerPower, &p.GpsAccuracyM, &p.Lat, &p.Lng); err != nil {
			return fmt.Errorf("scan effective stream point lightweight: %w", err)
		}
		activityutil.SetDeveloperPower(&p, developerPower)
		pts = append(pts, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("get effective stream points lightweight: %w", err)
	}
	activityutil.FillStreamPower(pts, src.RecordingKind)
	if !unwindowed {
		d, err := deriveEffectiveWindow(ctx, q, src, pts, false)
		if err != nil {
			return nil, err
		}
		d.applyToPoints(pts)
	}
	out := make([]model.StreamPointLight, len(pts))
	for i := range pts {
		p := &pts[i]
		out[i] = model.StreamPointLight{Time: p.Time, DistanceM: p.DistanceM, AltitudeM: p.AltitudeM, PowerW: p.PowerW, GpsAccuracyM: p.GpsAccuracyM}
	}
	return out, nil
}

// getWindowStreamPointsLightweight is GetEffectiveStreamPointsLightweight with
// the stored distance: for an activity that derives none, and for readers that
// use only time and power.
func getWindowStreamPointsLightweight(ctx context.Context, q Querier, src model.EffectiveStreamSources) ([]model.StreamPointLight, error) {
	out := make([]model.StreamPointLight, 0, src.PointCountHint)
	_, err := queryEffectiveRows(ctx, q, effectiveLightRawLoad, src, func() { out = out[:0] }, func(rows pgx.Rows) error {
		var p model.StreamPointLight
		if err := rows.Scan(&p.Time, &p.DistanceM, &p.AltitudeM, &p.PowerW, &p.DeveloperPowerW, &p.GpsAccuracyM); err != nil {
			return fmt.Errorf("scan effective stream point lightweight: %w", err)
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("get effective stream points lightweight: %w", err)
	}
	activityutil.FillPower(out, src.RecordingKind,
		func(p *model.StreamPointLight) (time.Time, **int16) { return p.Time, &p.PowerW },
		func(p *model.StreamPointLight) *float64 { return p.DeveloperPowerW })
	return out, nil
}

// GetEffectiveGPSStream is GetActivityGPSStream with the effective speed,
// limited to the activity window like GetEffectiveStreams. It reads every row
// of the window and returns those with a position: the derivation needs the
// device distance of the other rows, and the power their samples.
func (db *DB) GetEffectiveGPSStream(ctx context.Context, activityID string) ([]GPSStreamPoint, EffectiveStreamMeta, error) {
	src, err := loadEffectiveStreamSource(ctx, db.Pool, activityID)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, db.Pool, effectiveGPSLoad, src, func() { pts = pts[:0] }, func(rows pgx.Rows) error {
		var p model.StreamPoint
		var developerPower *float64
		if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.SpeedMS, &p.HeartRate, &p.PowerW, &developerPower, &p.AltitudeM, &p.DistanceM, &p.GpsAccuracyM); err != nil {
			return fmt.Errorf("scan effective GPS stream point: %w", err)
		}
		activityutil.SetDeveloperPower(&p, developerPower)
		pts = append(pts, p)
		return nil
	})
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective GPS stream: %w", err)
	}
	activityutil.FillStreamPower(pts, src.RecordingKind)
	var meta EffectiveStreamMeta
	switch {
	case unwindowed:
		meta = unwindowedMeta(src)
	case !src.Derives():
		meta = fileMeta(src)
	default:
		d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, false)
		if err != nil {
			return nil, EffectiveStreamMeta{}, err
		}
		d.applyToPoints(pts)
		meta = d.meta(src)
	}
	var out []GPSStreamPoint
	for i := range pts {
		p := &pts[i]
		if p.Lat == nil || p.Lng == nil {
			continue
		}
		out = append(out, GPSStreamPoint{Time: p.Time, Lat: *p.Lat, Lng: *p.Lng, SpeedMs: p.SpeedMS,
			HeartRate: intPtr(p.HeartRate), PowerW: intPtr(p.PowerW), AltitudeM: p.AltitudeM})
	}
	return out, meta, nil
}

func intPtr(v *int16) *int {
	if v == nil {
		return nil
	}
	return new(int(*v))
}

// pmcColumnsSQL is the column set the training load reads: the merge of
// same-second rows (power, heart rate, cadence, speed), the grade and
// grade-adjusted speed, and the developer fields (foot-pod power).
const pmcColumnsSQL = `time, power_w, heart_rate, cadence, speed_ms, grade_pct, gap_speed_ms, developer_fields`

// pmcFileWindowSQL is the load of an activity whose values are the stored
// ones: the window rows of getStreamPoints restricted to pmcColumnsSQL plus
// distance_m, which only orders same-second rows (sortSameSecondByDistance)
// and is cleared again. pmcFileSQL + pmcFileOrderSQL is its unwindowed
// fallback. The SQL
// orders by time alone: a second sort key costs a full sort of the activity
// per chunk, the stable sort in Go only touches equal-time runs.
const (
	pmcFileWindowSQL = effectivePMCRawCols + ` FROM activity_streams
		WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
		ORDER BY time ASC`
	pmcFileSQL      = effectivePMCRawCols + ` FROM activity_streams WHERE activity_id = $1`
	pmcFileOrderSQL = ` ORDER BY time ASC`
)

// sortSameSecondByDistance orders rows with equal time by distance_m
// ascending, NULL last, like the derived loads' SQL order. pts must be
// ordered by time already.
func sortSameSecondByDistance(pts []model.StreamPoint) {
	for i := 0; i < len(pts); {
		j := i + 1
		for j < len(pts) && pts[j].Time.Equal(pts[i].Time) {
			j++
		}
		if j-i > 1 && !slices.IsSortedFunc(pts[i:j], compareDistanceNilLast) {
			slices.SortStableFunc(pts[i:j], compareDistanceNilLast)
		}
		i = j
	}
}

func compareDistanceNilLast(a, b model.StreamPoint) int {
	switch {
	case a.DistanceM == nil && b.DistanceM == nil:
		return 0
	case a.DistanceM == nil:
		return 1
	case b.DistanceM == nil:
		return -1
	}
	return cmp.Compare(*a.DistanceM, *b.DistanceM)
}

// GetEffectiveStreamPointsPMC loads the stream points of an activity for
// the training load with effective speed and grade, limited to the activity
// window like GetEffectiveStreams (unwindowed rows keep their stored
// values). Only the fields pmcColumnsSQL names are set, plus the position,
// altitude, distance and accuracy of a derived load; every other field of a
// point is nil. For an activity whose values are the stored ones the points
// equal the window rows of GetStreamPoints on the pmcColumnsSQL fields, up
// to the order of rows with the same timestamp, which is by device distance
// here (NULL last). sources come from LoadEffectiveStreamSources, once per
// bulk run.
func (db *DB) GetEffectiveStreamPointsPMC(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPoint, EffectiveStreamMeta, error) {
	derived := src.Derives()
	load := effectivePMCRawLoad
	if derived {
		load = effectivePMCLoad
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, db.Pool, load, src, func() { pts = pts[:0] }, func(rows pgx.Rows) error {
		var s model.StreamPoint
		dest := []any{&s.Time, &s.PowerW, &s.HeartRate, &s.Cadence, &s.SpeedMS, &s.GradePct, &s.GapSpeedMS, &s.DeveloperFields}
		if derived {
			dest = append(dest, &s.Lat, &s.Lng, &s.AltitudeM, &s.DistanceM, &s.GpsAccuracyM)
		} else {
			dest = append(dest, &s.DistanceM)
		}
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("scan stream point for training load: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		pts = append(pts, s)
		return nil
	})
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective stream points for training load: %w", err)
	}
	activityutil.FillStreamPower(pts, src.RecordingKind)
	if !derived {
		sortSameSecondByDistance(pts)
		for i := range pts {
			pts[i].DistanceM = nil
		}
	}
	switch {
	case unwindowed:
		return pts, unwindowedMeta(src), nil
	case !derived:
		return pts, fileMeta(src), nil
	}
	d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, true)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	d.applyToPoints(pts)
	return pts, d.meta(src), nil
}
