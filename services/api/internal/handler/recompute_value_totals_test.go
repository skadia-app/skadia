package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Reprocess tests for the value decisions: a synthetic 1 Hz hike encoded as
// a FIT file (walking north with an east-west wiggle, one stop, a smooth
// climb and descent) at an arbitrary synthetic origin, stored in an
// in-memory ShadowFS and reprocessed through reprocessActivity.

const (
	rvtLat0      = -48.9
	rvtLng0      = -127.6
	rvtDurationS = 3600
	rvtStopFrom  = 1500
	rvtStopS     = 300
)

var rvtStart = time.Date(2034, 5, 6, 8, 0, 0, 0, time.UTC)

type rvtPoint struct {
	t             time.Time
	lat, lng, alt float64
	speed, dist   float64
}

// rvtTrack returns the hike points and the length of the walked path.
func rvtTrack() ([]rvtPoint, float64) {
	const speed, climb = 1.3, 300.0
	out := make([]rvtPoint, 0, rvtDurationS+1)
	north, total := 0.0, 0.0
	var prevE, prevN float64
	for s := 0; s <= rvtDurationS; s++ {
		moving := s < rvtStopFrom || s >= rvtStopFrom+rvtStopS
		if s > 0 && moving {
			north += speed
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		je := 0.3 * math.Sin(float64(s)*1.7)
		jn := 0.3 * math.Cos(float64(s)*1.3)
		v := 0.0
		if moving {
			v = speed
		}
		out = append(out, rvtPoint{
			t:     rvtStart.Add(time.Duration(s) * time.Second),
			lat:   rvtLat0 + (north+jn)/geo.MetersPerDegreeLat,
			lng:   rvtLng0 + (east+je)/(geo.MetersPerDegreeLat*math.Cos(rvtLat0*math.Pi/180)),
			alt:   800 + climb/2*(1-math.Cos(2*math.Pi*float64(s)/float64(rvtDurationS))),
			speed: v,
			dist:  total,
		})
	}
	return out, total
}

// rvtFIT encodes the hike with the given session distance.
func rvtFIT(t *testing.T, sessionDistM float64) []byte {
	t.Helper()
	return rvtFITScaled(t, sessionDistM, 1)
}

// rvtFITScaled encodes the hike with the given session distance and the
// per-record cumulative distance multiplied by recordScale (a device that
// under-counts its distance channel).
func rvtFITScaled(t *testing.T, sessionDistM, recordScale float64) []byte {
	t.Helper()
	return rvtFITDetails(t, sessionDistM, recordScale, false)
}

// rvtFITDetails is rvtFITScaled; with details it adds three tiling laps and
// two workout splits whose distances are the device's (record-scaled) ones.
func rvtFITDetails(t *testing.T, sessionDistM, recordScale float64, details bool) []byte {
	t.Helper()
	pts, _ := rvtTrack()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = rvtStart
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for _, p := range pts {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = p.t
		rec.SetPositionLatDegrees(p.lat)
		rec.SetPositionLongDegrees(p.lng)
		rec.SetEnhancedAltitudeScaled(p.alt)
		rec.SetDistanceScaled(p.dist * recordScale)
		rec.SetEnhancedSpeedScaled(p.speed)
		rec.GpsAccuracy = 4
		msgs = append(msgs, rec.ToMesg(nil))
	}
	if details {
		const lapS = rvtDurationS / 3
		for i := range 3 {
			a, b := pts[i*lapS], pts[(i+1)*lapS]
			l := mesgdef.NewLap(nil)
			l.SetMessageIndex(typedef.MessageIndex(i))
			l.StartTime = a.t
			l.Timestamp = b.t
			l.SetTotalElapsedTimeScaled(lapS)
			l.SetTotalTimerTimeScaled(lapS)
			l.SetTotalDistanceScaled((b.dist - a.dist) * recordScale)
			l.SetEnhancedAvgSpeedScaled((b.dist - a.dist) * recordScale / lapS)
			l.SetTotalAscent(100)
			l.SetTotalDescent(100)
			msgs = append(msgs, l.ToMesg(nil))
		}
		for i, st := range []typedef.SplitType{typedef.SplitTypeIntervalActive, typedef.SplitTypeIntervalRest} {
			a, b := pts[i*rvtDurationS/2], pts[(i+1)*rvtDurationS/2]
			sp := mesgdef.NewSplit(nil)
			sp.SetMessageIndex(typedef.MessageIndex(i))
			sp.SetSplitType(st)
			sp.StartTime = a.t
			sp.EndTime = b.t
			sp.Timestamp = b.t
			sp.SetTotalElapsedTimeScaled(rvtDurationS / 2)
			sp.SetTotalTimerTimeScaled(rvtDurationS / 2)
			sp.SetTotalDistanceScaled((b.dist - a.dist) * recordScale)
			sp.SetAvgSpeedScaled((b.dist - a.dist) * recordScale / (rvtDurationS / 2))
			msgs = append(msgs, sp.ToMesg(nil))
		}
	}
	s := mesgdef.NewSession(nil)
	s.StartTime = rvtStart
	s.Timestamp = rvtStart.Add(rvtDurationS * time.Second)
	s.Sport = typedef.SportHiking
	s.SetTotalElapsedTimeScaled(rvtDurationS)
	s.SetTotalTimerTimeScaled(rvtDurationS - rvtStopS)
	s.SetTotalDistanceScaled(sessionDistM)
	s.SetTotalAscent(300)
	s.SetTotalDescent(300)
	msgs = append(msgs, s.ToMesg(nil))
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// rvtShadowFS serves original files from memory and accepts .meta
// companions. Any other storage call hits the nil embedded interface.
type rvtShadowFS struct {
	shadowfs.ShadowFS
	mu    *sync.Mutex
	blobs map[string][]byte
}

func (m rvtShadowFS) Get(_ context.Context, _, fileID string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	blob, ok := m.blobs[fileID]
	if !ok {
		return nil, fmt.Errorf("file %s: %w", fileID, shadowfs.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(blob)), nil
}

func (m rvtShadowFS) PutCompanion(context.Context, string, string, string, []byte) error {
	return nil
}

type rvtEnv struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	h      *Handler
	fs     rvtShadowFS
	userID string
}

// rvtStaleTiles removes, once per test process, the elevation tiles of these
// tests that an earlier process left behind when it was stopped before its
// cleanups ran: a tile over the test track changes what every later run in
// that database sees. A new tile helper adds its source prefix to the
// pattern below.
var rvtStaleTiles sync.Once

func newRVTEnv(t *testing.T) *rvtEnv {
	t.Helper()
	pool := fusionTestPool(t)
	rvtStaleTiles.Do(func() {
		if _, err := pool.Exec(context.Background(),
			`DELETE FROM dem.raster_tiles WHERE source ~ '^lidar_(rvt|vdd|vtd|dpw|dcs)_'`); err != nil {
			t.Fatalf("remove stale test tiles: %v", err)
		}
	})
	fs := rvtShadowFS{mu: &sync.Mutex{}, blobs: map[string][]byte{}}
	h := newTestHandler(t, pool)
	h.ShadowFS = fs
	h.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
	seedMapData(t, pool)
	return &rvtEnv{t: t, ctx: context.Background(), pool: pool, h: h, fs: fs, userID: insertTestUser(t, pool)}
}

func (e *rvtEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *rvtEnv) setSwitch(on bool) {
	e.t.Helper()
	e.exec(`
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = EXCLUDED.enable_value_auto_correction`,
		e.userID, on)
}

// activity stores the FIT file and an activity row pointing at it, then
// loads it with a streams+metrics+sport_type reprocess (the import state).
func (e *rvtEnv) activity(fit []byte) (activityID, fileID string) {
	e.t.Helper()
	fileID = uuid.NewString()
	e.exec(`
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/vnd.ant.fit', 'synthetic.fit', $4, false, false, 'active')`,
		fileID, e.userID, "/synthetic/"+fileID, len(fit))
	e.setBlob(fileID, fit)
	activityID = uuid.NewString()
	e.exec(`
		INSERT INTO activities (id, user_id, sport_type, parsed_sport_type, started_at, file_id,
		                        original_file_format, original_filename)
		VALUES ($1, $2, 'hiking', 'hiking', $3, $4, 'fit', 'synthetic.fit')`,
		activityID, e.userID, rvtStart, fileID)
	e.reprocess(activityID, "streams", "metrics", "sport_type")
	return activityID, fileID
}

func (e *rvtEnv) setBlob(fileID string, b []byte) {
	e.fs.mu.Lock()
	e.fs.blobs[fileID] = b
	e.fs.mu.Unlock()
}

// reprocess runs reprocessActivity; no scope = the full reprocess.
func (e *rvtEnv) reprocess(activityID string, scope ...string) {
	e.t.Helper()
	m := map[string]bool{}
	for _, s := range scope {
		m[s] = true
	}
	if err := e.h.reprocessActivity(e.ctx, activityID, e.userID, m, 0, true, nil); err != nil {
		e.t.Fatalf("reprocessActivity %v: %v", scope, err)
	}
}

type rvtRow struct {
	Source, Origin, Reason, Review, FileOrigin *string
	FileValue, FileLoss, Applied, AppliedLoss  *float64
	Version                                    int
}

func (e *rvtEnv) row(id string, m valuecheck.Metric) (rvtRow, bool) {
	e.t.Helper()
	var r rvtRow
	err := e.pool.QueryRow(e.ctx, `
		SELECT source, origin, reason_code, review_state, file_origin,
		       file_value, file_loss_value, applied_value, applied_loss_value, version
		FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`, id, string(m)).Scan(
		&r.Source, &r.Origin, &r.Reason, &r.Review, &r.FileOrigin,
		&r.FileValue, &r.FileLoss, &r.Applied, &r.AppliedLoss, &r.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false
	}
	if err != nil {
		e.t.Fatalf("load decision row: %v", err)
	}
	return r, true
}

type rvtCols struct {
	DistanceM, GainM, LossM         *float64
	DistanceSource, ElevationSource *string
}

func (e *rvtEnv) cols(id string) rvtCols {
	e.t.Helper()
	var c rvtCols
	if err := e.pool.QueryRow(e.ctx, `
		SELECT distance_m, elevation_gain_m, elevation_loss_m, distance_source, elevation_source
		FROM activities WHERE id = $1`, id).Scan(&c.DistanceM, &c.GainM, &c.LossM, &c.DistanceSource, &c.ElevationSource); err != nil {
		e.t.Fatalf("load activity: %v", err)
	}
	return c
}

func rvtStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func rvtF(p *float64) string {
	if p == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%.3f", *p)
}

func rvtNear(p *float64, want, tol float64) bool { return p != nil && math.Abs(*p-want) <= tol }

// rvtRound is the session distance as the FIT file stores it (cm).
func rvtRound(m float64) float64 { return math.Round(m*100) / 100 }

// A user decision for the gps distance survives every reprocess scope that
// re-parses the file; the file value is refreshed, the gps value stays
// effective, the decision row is not changed.
func TestReprocessValueTotals_UserDecisionSurvives(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false) // no automatic decisions: only the user's
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)
	id, _ := e.activity(rvtFIT(t, fileDist))

	if c := e.cols(id); !rvtNear(c.DistanceM, fileDist, 0.01) || rvtStr(c.DistanceSource) != "device" {
		t.Fatalf("after load: distance %s source %s, want file %.2f device", rvtF(c.DistanceM), rvtStr(c.DistanceSource), fileDist)
	}
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{
		UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS},
	}); err != nil {
		t.Fatalf("set user decision: %v", err)
	}
	before, ok := e.row(id, valuecheck.MetricDistance)
	if !ok || rvtStr(before.Source) != "gps" || rvtStr(before.Origin) != "user" || before.Applied == nil {
		t.Fatalf("user decision not stored: %+v", before)
	}
	gps := *before.Applied
	if gps < total*0.9 {
		t.Fatalf("gps candidate %.1f, want near the walked %.1f", gps, total)
	}

	// Every scope that re-parses the file, and all of them together (the
	// full reprocess without the geo modules, which need map data).
	all := []string{"streams", "sensors", "metrics", "sport_type", "details", "tags",
		"lifts", "ascents", "intervals", "best_efforts", "running_form", "segments", "auto_title"}
	for _, scope := range [][]string{
		{"metrics"}, {"streams"}, {"streams", "metrics"}, {"sport_type"}, {"details"}, {"sensors"}, all,
	} {
		e.reprocess(id, scope...)
		r, ok := e.row(id, valuecheck.MetricDistance)
		if !ok || rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "user" || rvtStr(r.Review) != "acknowledged" {
			t.Fatalf("scope %v: decision = %s/%s review %s, want user gps acknowledged",
				scope, rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Review))
		}
		if r.Version != before.Version {
			t.Errorf("scope %v: version %d, want %d (decision unchanged)", scope, r.Version, before.Version)
		}
		if !rvtNear(r.FileValue, fileDist, 0.01) || rvtStr(r.FileOrigin) != "device_session" {
			t.Errorf("scope %v: file value %s origin %s, want %.2f device_session", scope, rvtF(r.FileValue), rvtStr(r.FileOrigin), fileDist)
		}
		c := e.cols(id)
		if !rvtNear(c.DistanceM, gps, 1e-6) || rvtStr(c.DistanceSource) != "computed" {
			t.Errorf("scope %v: distance %s source %s, want gps %.3f computed", scope, rvtF(c.DistanceM), rvtStr(c.DistanceSource), gps)
		}
	}
}

// An automatic decision is re-evaluated on reprocess: kept while the file
// stays implausible, removed once the re-parsed file is plausible.
func TestReprocessValueTotals_AutoReevaluated(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, fileID := e.activity(rvtFIT(t, rvtRound(total*0.5)))

	r, ok := e.row(id, valuecheck.MetricDistance)
	if !ok || rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "auto" {
		t.Fatalf("after load: decision %s/%s, want auto gps", rvtStr(r.Source), rvtStr(r.Origin))
	}
	e.reprocess(id, "metrics")
	if r2, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r2.Origin) != "auto" || r2.Version != r.Version {
		t.Fatalf("same file: decision %s version %d, want auto version %d", rvtStr(r2.Origin), r2.Version, r.Version)
	}

	// The stored file now carries a plausible device distance.
	plausible := rvtRound(total)
	e.setBlob(fileID, rvtFIT(t, plausible))
	e.reprocess(id, "metrics")
	r3, ok := e.row(id, valuecheck.MetricDistance)
	if !ok || r3.Source != nil || r3.Origin != nil {
		t.Fatalf("plausible file: decision %s/%s, want none", rvtStr(r3.Source), rvtStr(r3.Origin))
	}
	if !rvtNear(r3.FileValue, plausible, 0.01) {
		t.Errorf("file value %s, want %.2f", rvtF(r3.FileValue), plausible)
	}
	c := e.cols(id)
	if !rvtNear(c.DistanceM, plausible, 0.01) || rvtStr(c.DistanceSource) != "device" {
		t.Errorf("distance %s source %s, want file %.2f device", rvtF(c.DistanceM), rvtStr(c.DistanceSource), plausible)
	}
}

// A decision carried over from the legacy correction flags has no file
// value; the first metrics reprocess fills it and keeps the decision.
func TestReprocessValueTotals_MigratedDecisionGetsFileValue(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)
	id, _ := e.activity(rvtFIT(t, fileDist))

	// The legacy state: a corrected distance column and the migrated row.
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
	e.exec(`UPDATE activities SET distance_m = $2, distance_source = 'computed' WHERE id = $1`, id, total)
	e.exec(`
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
			applied_value, reason_code, algorithm_version, review_state, acknowledged_at)
		VALUES ($1, $2, 'distance', 'gps', 'user', $3, 'migrated', 1, 'acknowledged', now())`,
		id, e.userID, total)

	e.reprocess(id, "metrics")
	r, ok := e.row(id, valuecheck.MetricDistance)
	if !ok || rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "user" || rvtStr(r.Review) != "acknowledged" {
		t.Fatalf("decision = %s/%s review %s, want user gps acknowledged", rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Review))
	}
	if !rvtNear(r.FileValue, fileDist, 0.01) || rvtStr(r.FileOrigin) != "device_session" {
		t.Errorf("file value %s origin %s, want %.2f device_session", rvtF(r.FileValue), rvtStr(r.FileOrigin), fileDist)
	}
	c := e.cols(id)
	if r.Applied == nil || !rvtNear(c.DistanceM, *r.Applied, 1e-6) || *r.Applied < total*0.9 || rvtStr(c.DistanceSource) != "computed" {
		t.Errorf("distance %s (applied %s) source %s, want the gps candidate", rvtF(c.DistanceM), rvtF(r.Applied), rvtStr(c.DistanceSource))
	}
}

// rvtDEMTile inserts one synthetic elevation tile over the hike and returns
// a function that removes it.
func rvtDEMTile(t *testing.T, e *rvtEnv, elevation float64) func() {
	t.Helper()
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(60, 60, $2::float8, $3::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $4::float8, NULL))
		RETURNING rid`,
		"lidar_rvt_"+uuid.NewString()[:8], rvtLng0-0.01, rvtLat0+0.05, elevation).Scan(&rid); err != nil {
		t.Fatalf("insert synthetic raster tile: %v", err)
	}
	removed := false
	remove := func() {
		if !removed {
			removed = true
			_, _ = e.pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
		}
	}
	t.Cleanup(remove)
	return remove
}

// rvtFirstAltitude reads the stored altitude of the first stream point.
func (e *rvtEnv) firstAltitude(id string) float64 {
	e.t.Helper()
	var alt float64
	if err := e.pool.QueryRow(e.ctx, `
		SELECT altitude_m FROM activity_streams WHERE activity_id = $1 ORDER BY time LIMIT 1`, id).Scan(&alt); err != nil {
		e.t.Fatalf("read altitude: %v", err)
	}
	return alt
}

// A dem elevation decision re-applies the elevation model when a reprocess
// rewrites the stream; without coverage it falls back to the file value
// (dem_unavailable) until a later rewrite corrects the altitude again.
func TestReprocessValueTotals_DEMReapplied(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	const demElev = 830.0

	// A legacy DEM correction carried over by the migration.
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'elevation'`, id)
	e.exec(`UPDATE activities SET elevation_source = 'dem' WHERE id = $1`, id)
	e.exec(`
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
			reason_code, algorithm_version, review_state, acknowledged_at)
		VALUES ($1, $2, 'elevation', 'dem', 'user', 'migrated', 1, 'acknowledged', now())`,
		id, e.userID)

	removeTile := rvtDEMTile(t, e, demElev)
	e.reprocess(id, "streams")
	if alt := e.firstAltitude(id); alt != demElev {
		t.Fatalf("stored altitude %.2f, want DEM %.2f", alt, demElev)
	}
	applied, ok := e.row(id, valuecheck.MetricElevation)
	if !ok || rvtStr(applied.Source) != "dem" || rvtStr(applied.Origin) != "user" || rvtStr(applied.Reason) == "dem_unavailable" {
		t.Fatalf("dem applied: decision %s/%s reason %s", rvtStr(applied.Source), rvtStr(applied.Origin), rvtStr(applied.Reason))
	}
	// The mirror is written by the write path only; Stage 1 of the
	// reprocess leaves it alone.
	c := e.cols(id)
	if applied.Applied == nil || !rvtNear(c.GainM, *applied.Applied, 1e-6) || rvtStr(c.ElevationSource) != "dem" {
		t.Fatalf("dem applied: gain %s (applied %s) mirror %s, want dem", rvtF(c.GainM), rvtF(applied.Applied), rvtStr(c.ElevationSource))
	}
	if rvtNear(c.GainM, 300, 1) {
		t.Fatalf("dem gain %s equals the file gain", rvtF(c.GainM))
	}

	// The metrics reprocess fills the file value and keeps DEM.
	e.reprocess(id, "metrics")
	r, _ := e.row(id, valuecheck.MetricElevation)
	if !rvtNear(r.FileValue, 300, 1e-6) || !rvtNear(r.FileLoss, 300, 1e-6) || rvtStr(r.Reason) == "dem_unavailable" {
		t.Fatalf("after metrics: file %s/%s reason %s", rvtF(r.FileValue), rvtF(r.FileLoss), rvtStr(r.Reason))
	}
	if c := e.cols(id); !rvtNear(c.GainM, *applied.Applied, 1e-6) || rvtStr(c.ElevationSource) != "dem" {
		t.Fatalf("after metrics: gain %s mirror %s, want DEM %s dem", rvtF(c.GainM), rvtStr(c.ElevationSource), rvtF(applied.Applied))
	}

	// Without coverage the rewrite stores the recorded altitude and the
	// decision falls back to the file value.
	removeTile()
	e.reprocess(id, "streams", "metrics")
	if alt := e.firstAltitude(id); alt != 800 {
		t.Fatalf("stored altitude %.2f, want recorded 800", alt)
	}
	fb, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(fb.Source) != "dem" || rvtStr(fb.Origin) != "user" || rvtStr(fb.Reason) != "dem_unavailable" || rvtStr(fb.Review) != "open" {
		t.Fatalf("fallback: decision %s/%s reason %s review %s", rvtStr(fb.Source), rvtStr(fb.Origin), rvtStr(fb.Reason), rvtStr(fb.Review))
	}
	c = e.cols(id)
	if !rvtNear(c.GainM, 300, 1e-6) || !rvtNear(c.LossM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		t.Fatalf("fallback: gain %s loss %s mirror %s, want file 300/300 device", rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource))
	}

	// A metrics-only reprocess does not rewrite the stream: the recorded
	// altitude stays, and so does the fallback.
	e.reprocess(id, "metrics")
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Reason) != "dem_unavailable" {
		t.Fatalf("metrics after fallback: reason %s, want dem_unavailable", rvtStr(r.Reason))
	}
	if c := e.cols(id); !rvtNear(c.GainM, 300, 1e-6) {
		t.Fatalf("metrics after fallback: gain %s, want file 300", rvtF(c.GainM))
	}

	// Coverage is back: the next stream rewrite applies DEM again.
	rvtDEMTile(t, e, demElev)
	e.reprocess(id, "streams")
	back, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(back.Source) != "dem" || rvtStr(back.Reason) == "dem_unavailable" {
		t.Fatalf("coverage back: decision %s reason %s", rvtStr(back.Source), rvtStr(back.Reason))
	}
	if c := e.cols(id); !rvtNear(c.GainM, *applied.Applied, 1e-6) || rvtStr(c.ElevationSource) != "dem" {
		t.Fatalf("coverage back: gain %s mirror %s, want DEM %s dem", rvtF(c.GainM), rvtStr(c.ElevationSource), rvtF(applied.Applied))
	}
}

// Reprocess runs concurrently with other locked stream writers and value
// re-evaluations of the same activity without deadlock or error, and the
// user decision and its effective value survive.
func TestReprocessValueTotals_ConcurrentStreamWriters(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{
		UserDecision: &database.UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile},
	}); err != nil {
		t.Fatalf("set user decision: %v", err)
	}

	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 3 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			scope := map[string]bool{"streams": true, "metrics": true}
			if i%2 == 1 {
				scope = map[string]bool{"metrics": true}
			}
			if err := e.h.reprocessActivity(ctx, id, e.userID, scope, 0, true, nil); err != nil {
				errs <- fmt.Errorf("reprocess: %w", err)
			}
		}()
		go func() {
			defer wg.Done()
			err := e.h.DB.RewriteStreams(ctx, id, func(_ pgx.Tx, streams []model.StreamPoint) (bool, error) {
				return len(streams) > 0, nil
			})
			if err != nil {
				errs <- fmt.Errorf("rewrite streams: %w", err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := e.h.DB.ApplyActivityTotals(ctx, id, database.TotalsOptions{}); err != nil {
				errs <- fmt.Errorf("apply totals: %w", err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	var points int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, id).Scan(&points); err != nil {
		t.Fatalf("count streams: %v", err)
	}
	if points != rvtDurationS+1 {
		t.Errorf("stream points = %d, want %d (no duplicated rewrite)", points, rvtDurationS+1)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Origin) != "user" || rvtStr(r.Source) != "file" {
		t.Errorf("elevation decision %s/%s, want user file", rvtStr(r.Source), rvtStr(r.Origin))
	}
	d, ok := e.row(id, valuecheck.MetricDistance)
	c := e.cols(id)
	if !ok || rvtStr(d.Origin) != "auto" || d.Applied == nil || !rvtNear(c.DistanceM, *d.Applied, 1e-6) {
		t.Errorf("distance %s, decision %s applied %s, want auto with its applied value", rvtF(c.DistanceM), rvtStr(d.Origin), rvtF(d.Applied))
	}
}

func TestReprocessPartialRuleSources(t *testing.T) {
	e := newRVTEnv(t)
	id, _ := e.activity(rvtFIT(t, 4000))
	e.exec("UPDATE activities SET trimp=123, rule_unavailable_sources=ARRAY['ascents','stops','intervals'] WHERE id=$1", id)
	e.reprocess(id, "metrics", "ascents")
	var preserved bool
	if err := e.pool.QueryRow(e.ctx, `
        SELECT trimp=123 AND NOT 'ascents'=ANY(rule_unavailable_sources)
            AND rule_unavailable_sources @> ARRAY['stops','intervals']
        FROM activities WHERE id=$1`, id).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("partial run changed unrelated sources or failed to publish ascents: %v", err)
	}
}

func TestWeatherBackfillRechecksEligibility(t *testing.T) {
	e := newRVTEnv(t)
	id, _ := e.activity(rvtFIT(t, 4000))
	e.exec(`UPDATE activities SET has_gps=true, start_location=ST_SetSRID(ST_MakePoint(12,40),4326) WHERE id=$1`, id)
	ids, err := e.h.DB.WeatherBackfillIDs(e.ctx, e.userID)
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("candidates %v: %v", ids, err)
	}
	e.exec("UPDATE activities SET import_pending_hash='pending' WHERE id=$1", id)
	if err := e.h.backfillActivity(e.ctx, e.userID, id, nil, nil); !errors.Is(err, activityedit.ErrImportPending) {
		t.Fatalf("pending import should skip enrichment backfill, got %v", err)
	}
	if in, err := e.h.DB.WeatherBackfillInput(e.ctx, e.userID, id); err != nil || in != nil {
		t.Fatalf("candidate is pending: %v, %v", in, err)
	}
	e.exec("UPDATE activities SET import_pending_hash=NULL, start_location=ST_SetSRID(ST_MakePoint(10,20),4326) WHERE id=$1", id)
	if in, err := e.h.DB.WeatherBackfillInput(e.ctx, e.userID, id); err != nil || in == nil || in.StartLat != 20 || in.StartLng != 10 {
		t.Fatalf("new coordinates not loaded: %v, %v", in, err)
	}
	e.exec("UPDATE activities SET is_virtual=true WHERE id=$1", id)
	if in, err := e.h.DB.WeatherBackfillInput(e.ctx, e.userID, id); err != nil || in != nil {
		t.Fatalf("candidate is now virtual: %v, %v", in, err)
	}
}
