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

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Effective stream layer: per-point distance, speed and grade that agree
// with the effective totals of an activity.
//
// An activity whose distance is the file value and whose altitude is not
// from the elevation model is loaded with the raw loader, unchanged. Any
// other activity is loaded inside its window [started_at, ended_at] in the
// order of the check (time, then device distance), and the per-point values
// are derived from the stored rows with valuecheck.DeriveEffective. Nothing
// derived is stored.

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

// effectiveStreamSourcesSelectSQL and effectiveStreamSourcesJoinSQL are the
// columns and joins of the effective stream sources of activities a
// (scanned by effectiveStreamSourceRow). Callers append columns after the
// select list and joins after the join list.
const (
	effectiveStreamSourcesSelectSQL = `SELECT a.id::text, a.started_at, a.ended_at, a.distance_source, a.elevation_source,
		       d.source, d.applied_value, d.algorithm_version, d.reason_code,
		       t.point_count`
	effectiveStreamSourcesJoinSQL = `
		FROM activities a
		LEFT JOIN activity_value_decisions d ON d.activity_id = a.id AND d.metric = 'distance'
		LEFT JOIN activity_tracks t ON t.activity_id = a.id`
)

// effectiveStreamSourceRow holds the scanned columns of
// effectiveStreamSourcesSelectSQL.
type effectiveStreamSourceRow struct {
	s                            model.EffectiveStreamSources
	distMirror, elevMirror       *string
	decSource, reason            *string
	algorithmVersion, pointCount *int
}

// dest returns the scan destinations of effectiveStreamSourcesSelectSQL.
func (r *effectiveStreamSourceRow) dest() []any {
	return []any{&r.s.ActivityID, &r.s.StartedAt, &r.s.EndedAt, &r.distMirror, &r.elevMirror,
		&r.decSource, &r.s.DistanceAppliedM, &r.algorithmVersion, &r.reason, &r.pointCount}
}

// sources resolves the scanned columns to the effective stream sources.
func (r *effectiveStreamSourceRow) sources() model.EffectiveStreamSources {
	s := r.s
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

// Derived loads: the activity window, ordered like the check's stream
// (time, then device distance; spec §7.1 same-second order). One SQL text
// per column set; an open window end passes NULL.
const (
	effectiveWindowSQL = ` FROM activity_streams
		WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
		ORDER BY time ASC, distance_m ASC NULLS LAST`
	effectiveFullSQL  = `SELECT ` + streamPointColumnsSQL + effectiveWindowSQL
	effectiveLightSQL = `SELECT time, distance_m, altitude_m, power_w, gps_accuracy_m, lat, lng` + effectiveWindowSQL
	effectivePMCSQL   = `SELECT ` + pmcColumnsSQL + `, lat, lng, altitude_m, distance_m, gps_accuracy_m` + effectiveWindowSQL
	effectiveGPSSQL   = `SELECT time, lat, lng, speed_ms, heart_rate, power_w, altitude_m, distance_m, gps_accuracy_m` + effectiveWindowSQL
)

// queryEffectiveWindow runs one of the derived loads for src. The statement
// is not prepared on the connection: a cached prepared statement switches
// to a generic plan over every chunk of the hypertable after a few
// executions, while a one-off statement is always planned for its window.
func queryEffectiveWindow(ctx context.Context, q Querier, sql string, src model.EffectiveStreamSources) (pgx.Rows, error) {
	return q.Query(ctx, sql, pgx.QueryExecModeCacheDescribe, src.ActivityID, src.StartedAt, src.EndedAt)
}

// effectiveDerivation is the outcome of deriving one loaded window.
type effectiveDerivation struct {
	points valuecheck.EffectivePoints
	// apply is false when the stored values stay (nothing to derive, or
	// the source could not be derived).
	apply bool
	grade bool // GradePct was derived (apply is true)
	stale bool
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
	res.points, res.apply, res.grade = ep, true, grade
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
	}
}

// GetEffectiveStreams is GetStreams with effective per-point values.
func (db *DB) GetEffectiveStreams(ctx context.Context, activityID string) ([]model.StreamResponse, EffectiveStreamMeta, error) {
	src, err := loadEffectiveStreamSource(ctx, db.Pool, activityID)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	if !src.Derives() {
		streams, err := db.GetStreams(ctx, activityID)
		return streams, EffectiveStreamMeta{Sources: src, Stale: src.MirrorStale}, err
	}
	rows, err := queryEffectiveWindow(ctx, db.Pool, effectiveFullSQL, src)
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective streams: %w", err)
	}
	streams := make([]model.StreamResponse, 0, src.PointCountHint)
	for rows.Next() {
		var s model.StreamResponse
		if err := rows.Scan(streamResponseScanDest(&s)...); err != nil {
			rows.Close()
			return nil, EffectiveStreamMeta{}, fmt.Errorf("scan effective stream: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		streams = append(streams, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective streams: %w", err)
	}

	// The derivation reads only these fields.
	pts := make([]model.StreamPoint, len(streams))
	for i := range streams {
		s := &streams[i]
		pts[i] = model.StreamPoint{Time: s.Time, Lat: s.Lat, Lng: s.Lng, AltitudeM: s.AltitudeM,
			SpeedMS: s.SpeedMS, DistanceM: s.DistanceM, GpsAccuracyM: s.GpsAccuracyM}
	}
	d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, true)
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
			if d.points.CumulativeM != nil {
				s.GapSpeedMS = nil
			}
		}
	}
	return streams, d.meta(src), nil
}

// GetEffectiveStreamPoints is GetStreamPoints with effective per-point
// values.
func (db *DB) GetEffectiveStreamPoints(ctx context.Context, activityID string) ([]model.StreamPoint, EffectiveStreamMeta, error) {
	src, err := loadEffectiveStreamSource(ctx, db.Pool, activityID)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	return db.GetEffectiveStreamPointsFor(ctx, src)
}

// GetEffectiveStreamPointsFor is GetEffectiveStreamPoints with sources
// loaded by the caller (LoadEffectiveStreamSources, once per bulk run).
func (db *DB) GetEffectiveStreamPointsFor(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPoint, EffectiveStreamMeta, error) {
	if !src.Derives() {
		pts, err := getStreamPoints(ctx, db.Pool, src.ActivityID)
		return pts, EffectiveStreamMeta{Sources: src, Stale: src.MirrorStale}, err
	}
	rows, err := queryEffectiveWindow(ctx, db.Pool, effectiveFullSQL, src)
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective stream points: %w", err)
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	for rows.Next() {
		var s model.StreamPoint
		if err := rows.Scan(streamPointScanDest(&s)...); err != nil {
			rows.Close()
			return nil, EffectiveStreamMeta{}, fmt.Errorf("scan effective stream point: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		pts = append(pts, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective stream points: %w", err)
	}
	d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, true)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	d.applyToPoints(pts)
	return pts, d.meta(src), nil
}

// GetEffectiveStreamPointsLightweight is GetStreamPointsLightweight with the
// effective cumulative distance. A derived load also reads lat/lng for the
// derivation; device speed is not read (the cumulative distance does not
// use it).
func (db *DB) GetEffectiveStreamPointsLightweight(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPointLight, error) {
	if !src.Derives() {
		return db.GetStreamPointsLightweight(ctx, src.ActivityID)
	}
	rows, err := queryEffectiveWindow(ctx, db.Pool, effectiveLightSQL, src)
	if err != nil {
		return nil, fmt.Errorf("get effective stream points lightweight: %w", err)
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	for rows.Next() {
		var p model.StreamPoint
		if err := rows.Scan(&p.Time, &p.DistanceM, &p.AltitudeM, &p.PowerW, &p.GpsAccuracyM, &p.Lat, &p.Lng); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan effective stream point lightweight: %w", err)
		}
		pts = append(pts, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get effective stream points lightweight: %w", err)
	}
	d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, false)
	if err != nil {
		return nil, err
	}
	d.applyToPoints(pts)
	out := make([]model.StreamPointLight, len(pts))
	for i := range pts {
		p := &pts[i]
		out[i] = model.StreamPointLight{Time: p.Time, DistanceM: p.DistanceM, AltitudeM: p.AltitudeM, PowerW: p.PowerW, GpsAccuracyM: p.GpsAccuracyM}
	}
	return out, nil
}

// GetEffectiveGPSStream is GetActivityGPSStream with the effective speed.
// A derived load reads every row of the window (the derivation needs the
// device distance of rows without a position) and returns those with a
// position.
func (db *DB) GetEffectiveGPSStream(ctx context.Context, activityID string) ([]GPSStreamPoint, EffectiveStreamMeta, error) {
	src, err := loadEffectiveStreamSource(ctx, db.Pool, activityID)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	if !src.Derives() {
		pts, err := db.GetActivityGPSStream(ctx, activityID)
		return pts, EffectiveStreamMeta{Sources: src, Stale: src.MirrorStale}, err
	}
	rows, err := queryEffectiveWindow(ctx, db.Pool, effectiveGPSSQL, src)
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective GPS stream: %w", err)
	}
	type extra struct{ hr, power *int }
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	extras := make([]extra, 0, src.PointCountHint)
	for rows.Next() {
		var p model.StreamPoint
		var x extra
		if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.SpeedMS, &x.hr, &x.power, &p.AltitudeM, &p.DistanceM, &p.GpsAccuracyM); err != nil {
			rows.Close()
			return nil, EffectiveStreamMeta{}, fmt.Errorf("scan effective GPS stream point: %w", err)
		}
		pts = append(pts, p)
		extras = append(extras, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective GPS stream: %w", err)
	}
	d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, false)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	d.applyToPoints(pts)
	var out []GPSStreamPoint
	for i := range pts {
		p := &pts[i]
		if p.Lat == nil || p.Lng == nil {
			continue
		}
		out = append(out, GPSStreamPoint{Time: p.Time, Lat: *p.Lat, Lng: *p.Lng, SpeedMs: p.SpeedMS,
			HeartRate: extras[i].hr, PowerW: extras[i].power, AltitudeM: p.AltitudeM})
	}
	return out, d.meta(src), nil
}

// pmcColumnsSQL is the column set the training load reads: the merge of
// same-second rows (power, heart rate, cadence, speed), the grade and
// grade-adjusted speed, and the developer fields (foot-pod power).
const pmcColumnsSQL = `time, power_w, heart_rate, cadence, speed_ms, grade_pct, gap_speed_ms, developer_fields`

// pmcFileSQL is the load of an activity whose values are the stored ones:
// getStreamPoints restricted to pmcColumnsSQL plus distance_m, which only
// orders same-second rows (sortSameSecondByDistance) and is cleared again.
// The SQL orders by time alone: a second sort key costs a full sort of the
// activity per chunk, the stable sort in Go only touches equal-time runs.
const pmcFileSQL = `SELECT ` + pmcColumnsSQL + `, distance_m FROM activity_streams WHERE activity_id = $1 ORDER BY time ASC`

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
// the training load with effective speed and grade. Only the fields
// pmcColumnsSQL names are set, plus the position, altitude, distance and
// accuracy of a derived load; every other field of a point is nil. For an
// activity whose values are the stored ones the points equal those of
// GetStreamPoints on the pmcColumnsSQL fields, up to the order of rows with
// the same timestamp, which is by device distance here (NULL last). sources
// come from LoadEffectiveStreamSources, once per bulk run.
func (db *DB) GetEffectiveStreamPointsPMC(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPoint, EffectiveStreamMeta, error) {
	derived := src.Derives()
	var (
		rows pgx.Rows
		err  error
	)
	if derived {
		rows, err = queryEffectiveWindow(ctx, db.Pool, effectivePMCSQL, src)
	} else {
		rows, err = db.Pool.Query(ctx, pmcFileSQL, src.ActivityID)
	}
	if err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective stream points for training load: %w", err)
	}
	var pts []model.StreamPoint
	if derived {
		pts = make([]model.StreamPoint, 0, src.PointCountHint)
	}
	for rows.Next() {
		var s model.StreamPoint
		dest := []any{&s.Time, &s.PowerW, &s.HeartRate, &s.Cadence, &s.SpeedMS, &s.GradePct, &s.GapSpeedMS, &s.DeveloperFields}
		if derived {
			dest = append(dest, &s.Lat, &s.Lng, &s.AltitudeM, &s.DistanceM, &s.GpsAccuracyM)
		} else {
			dest = append(dest, &s.DistanceM)
		}
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return nil, EffectiveStreamMeta{}, fmt.Errorf("scan stream point for training load: %w", err)
		}
		s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
		pts = append(pts, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, EffectiveStreamMeta{}, fmt.Errorf("get effective stream points for training load: %w", err)
	}
	if !derived {
		sortSameSecondByDistance(pts)
		for i := range pts {
			pts[i].DistanceM = nil
		}
		return pts, EffectiveStreamMeta{Sources: src, Stale: src.MirrorStale}, nil
	}
	d, err := deriveEffectiveWindow(ctx, db.Pool, src, pts, true)
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	d.applyToPoints(pts)
	return pts, d.meta(src), nil
}
