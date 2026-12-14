package database

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ApplyDEMElevation and the dem decision invariant on the synthetic hike of
// value_totals_gen_test.go, moved to this file's own longitude band (a
// shift in longitude keeps every distance).
const demApplyLngShift = 13.7

// demApplyFlatHike climbs 40 m: its recorded altitude stays within 800–840 m,
// close to a flat tile at demApplyFlatElev.
func demApplyFlatHike() vtHike {
	return vtHike{DurationS: 3600, SpeedMS: 1.3, ClimbM: 40, StopFrom: 1500, StopS: 300}
}

const demApplyFlatElev = 820.0

// demApplyActivity inserts an activity with the hike's stream in this
// file's band; the rows [from, from+n) have no position. It stores the
// plausible file values with the automatic corrections off.
func (e *vtEnv) demApplyActivity(h vtHike, indoor bool, from, n int) string {
	e.t.Helper()
	e.setSwitch(false)
	start := vtStart
	end := start.Add(time.Duration(h.DurationS) * time.Second)
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, is_indoor, original_file_format)
		VALUES ($1, 'hiking', $2, $3, $4, $5, 'fit')
		RETURNING id`, e.user, start, end, h.DurationS, indoor).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	pts, _ := h.points()
	for i := range pts {
		if i >= from && i < from+n {
			pts[i].Lat, pts[i].Lng = nil, nil
			continue
		}
		pts[i].Lng = new(*pts[i].Lng + demApplyLngShift)
	}
	if err := e.db.InsertStreams(e.ctx, id, pts); err != nil {
		e.t.Fatalf("insert streams: %v", err)
	}
	e.apply(id, TotalsOptions{File: vtPlausible(vtReference(e.t, h))})
	return id
}

// demApplyTile inserts a flat tile of elevation over the northern share
// (0–1] of the hike's track; it is removed by the returned function or when
// the test ends.
func (e *vtEnv) demApplyTile(elevation, share float64) (remove func()) {
	e.t.Helper()
	// The track runs about 0.039° north from vtLat0 within ±0.001° of
	// longitude; the tile spans 0.05° of latitude from 0.005° south of the
	// start for share 1.
	h := int(math.Round(50 * share))
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(10, $2::int, $3::float8, $4::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $5::float8, NULL))
		RETURNING rid`,
		"lidar_da_"+uuid.NewString()[:8], h, vtLng0+demApplyLngShift-0.005, vtLat0+0.045, elevation).Scan(&rid); err != nil {
		e.t.Fatalf("insert synthetic raster tile: %v", err)
	}
	remove = func() {
		_, _ = e.pool.Exec(e.ctx, `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	}
	e.t.Cleanup(remove)
	return remove
}

// demApplyAltitudes returns the stored altitude per row (nil = NULL) and
// whether the row has a position, in time order.
func (e *vtEnv) demApplyAltitudes(id string) (alts []*float64, positioned []bool) {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, `
		SELECT altitude_m, lat IS NOT NULL FROM activity_streams WHERE activity_id = $1 ORDER BY time`, id)
	if err != nil {
		e.t.Fatalf("read altitudes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a *float64
		var p bool
		if err := rows.Scan(&a, &p); err != nil {
			e.t.Fatalf("scan altitude: %v", err)
		}
		alts, positioned = append(alts, a), append(positioned, p)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("read altitudes: %v", err)
	}
	return alts, positioned
}

func (e *vtEnv) demApplyQueued(id string) bool {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).Scan(&n); err != nil {
		e.t.Fatalf("read recompute queue: %v", err)
	}
	return n == 1
}

func (e *vtEnv) demApplyStreamsRev(id string) int64 {
	e.t.Helper()
	var rev int64
	if err := e.pool.QueryRow(e.ctx, `SELECT streams_rev FROM activities WHERE id = $1`, id).Scan(&rev); err != nil {
		e.t.Fatalf("read streams_rev: %v", err)
	}
	return rev
}

// A full tile rewrites every GPS row to the model value, clears the
// altitude of rows without a position and makes the dem candidate
// effective; a second apply that changes no column still queues the
// recompute of the derived results.
func TestApplyDEMElevation_Applies(t *testing.T) {
	e := newVTEnv(t)
	skipStreamRecomputeJobInsert = func() bool { return true }
	t.Cleanup(func() { skipStreamRecomputeJobInsert = nil })
	const unpositioned = 10
	id := e.demApplyActivity(demApplyFlatHike(), false, 200, unpositioned)
	e.demApplyTile(demApplyFlatElev, 1)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)

	stats, ch, err := e.db.ApplyDEMElevation(e.ctx, id, nil)
	if err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	if stats.GPSPoints != 3601-unpositioned || stats.Corrected != stats.GPSPoints || stats.Uncovered != 0 ||
		stats.Unpositioned != unpositioned || stats.CoveragePct() != 100 {
		t.Fatalf("stats %+v", stats)
	}
	alts, positioned := e.demApplyAltitudes(id)
	for i, a := range alts {
		if positioned[i] && (a == nil || *a != demApplyFlatElev) {
			t.Fatalf("row %d: altitude %v, want the tile's %.1f", i, a, demApplyFlatElev)
		}
		if !positioned[i] && a != nil {
			t.Fatalf("row %d without a position kept altitude %.1f", i, *a)
		}
	}
	el, c := e.rows(id)[valuecheck.MetricElevation], e.cols(id)
	if vtDecision(el) != "user/dem" || c.ElevationSource != "dem" {
		t.Fatalf("decision %s mirror %q, want user/dem dem", vtDecision(el), c.ElevationSource)
	}
	// The model altitude is flat: the dem candidate gains nothing.
	if !vtNear(c.ElevationGainM, 0) || !vtNear(el.AppliedValue, 0) || !vtNear(c.ElevationLossM, 0) {
		t.Fatalf("gain %v loss %v applied %v, want the dem candidate 0", c.ElevationGainM, c.ElevationLossM, el.AppliedValue)
	}
	if !ch.EffectiveChanged || !ch.RecomputeQueued || !e.demApplyQueued(id) {
		t.Fatalf("change %+v queued %t, want an effective change with the recompute queued", ch, e.demApplyQueued(id))
	}

	// Again: the same altitude, decision and columns; the rewrite still
	// counts as an effective change.
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	if _, ch, err = e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("second ApplyDEMElevation: %v", err)
	}
	if len(ch.Metrics) != 0 || !ch.EffectiveChanged || !ch.RecomputeQueued || !e.demApplyQueued(id) {
		t.Fatalf("second change %+v, want no changed column but the recompute queued", ch)
	}
}

// A recorded altitude that sits 80–120 m below the model is replaced like
// any other: every covered point takes the model value, the rows without a
// position lose their altitude, and nothing is left over for a deviation
// rule to reject.
func TestApplyDEMElevation_ReplacesFarOffPoints(t *testing.T) {
	e := newVTEnv(t)
	skipStreamRecomputeJobInsert = func() bool { return true }
	t.Cleanup(func() { skipStreamRecomputeJobInsert = nil })
	const unpositioned = 10
	const modelElev = demApplyFlatElev + 100
	id := e.demApplyActivity(demApplyFlatHike(), false, 200, unpositioned)
	e.demApplyTile(modelElev, 1)

	stats, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil)
	if err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	if stats.GPSPoints != 3601-unpositioned || stats.Corrected != stats.GPSPoints || stats.Uncovered != 0 ||
		stats.Unpositioned != unpositioned {
		t.Fatalf("stats %+v, want every GPS point corrected", stats)
	}
	alts, positioned := e.demApplyAltitudes(id)
	for i, a := range alts {
		if positioned[i] && (a == nil || *a != modelElev) {
			t.Fatalf("row %d: altitude %v, want the model's %.1f", i, a, modelElev)
		}
		if !positioned[i] && a != nil {
			t.Fatalf("row %d without a position kept altitude %.1f", i, *a)
		}
	}
}

// The mirror alone changes elevation: a dem decision whose candidate equals
// the file gain still reports elevation as changed.
func TestChangedMetrics_ElevationMirror(t *testing.T) {
	old := totalsColumns{ElevationGainM: new(10.0), ElevationLossM: new(10.0), ElevationSource: "device"}
	col := old
	col.ElevationSource = "dem"
	if got := changedMetrics(old, col); len(got) != 1 || got[0] != valuecheck.MetricElevation {
		t.Fatalf("changedMetrics = %v, want elevation", got)
	}
	if got := changedMetrics(old, old); len(got) != 0 {
		t.Fatalf("changedMetrics without change = %v", got)
	}
}

// Every refusal leaves the stream, the decisions and streams_rev as stored
// and reports what the rewrite measured.
func TestApplyDEMElevation_Refused(t *testing.T) {
	e := newVTEnv(t)
	check := func(id string, err, want error) *DEMApplyError {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("err = %v, want %v", err, want)
		}
		if alts, _ := e.demApplyAltitudes(id); alts[0] == nil || *alts[0] != 800 {
			t.Fatalf("stored altitude changed: %v", alts[0])
		}
		if el := e.rows(id)[valuecheck.MetricElevation]; el.Decision != nil {
			t.Fatalf("decision %s stored", vtDecision(el))
		}
		if c := e.cols(id); c.ElevationSource != "device" {
			t.Fatalf("mirror %q", c.ElevationSource)
		}
		var de *DEMApplyError
		if errors.As(err, &de) && de.StreamsRev != e.demApplyStreamsRev(id) {
			t.Fatalf("streams_rev %d, stored %d", de.StreamsRev, e.demApplyStreamsRev(id))
		}
		return de
	}

	// Half covered: a partial rewrite would mix model and recorded altitude.
	id := e.demApplyActivity(demApplyFlatHike(), false, 0, 0)
	remove := e.demApplyTile(demApplyFlatElev, 0.5)
	stats, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil)
	de := check(id, err, ErrDEMCoverageIncomplete)
	if de == nil || de.DEMTiles == "" || stats.Uncovered == 0 || stats.Corrected == 0 {
		t.Fatalf("half covered: error %+v stats %+v, want a partial rewrite with its facts", de, stats)
	}
	if pct := stats.CoveragePct(); pct <= 0 || pct >= 100 {
		t.Fatalf("half covered: coverage %.1f %%, want partial", pct)
	}
	remove()

	// Indoor: the check offers no elevation; the rewrite rolls back.
	id = e.demApplyActivity(demApplyFlatHike(), true, 0, 0)
	remove = e.demApplyTile(demApplyFlatElev, 1)
	rev := e.demApplyStreamsRev(id)
	_, _, err = e.db.ApplyDEMElevation(e.ctx, id, nil)
	_ = check(id, err, ErrValueSourceUnavailable)
	if got := e.demApplyStreamsRev(id); got != rev {
		t.Fatalf("indoor: streams_rev %d → %d after a rollback", rev, got)
	}

	// A failing guard writes nothing.
	id = e.demApplyActivity(demApplyFlatHike(), false, 0, 0)
	_, _, err = e.db.ApplyDEMElevation(e.ctx, id, func(pgx.Tx) error { return ErrValueTransitionSuperseded })
	_ = check(id, err, ErrValueTransitionSuperseded)
	remove()
}

// A dem decision needs the elevation model rewrite in the same
// transaction; the fallback state stores it with dem_unavailable and the
// file value effective.
func TestApplyActivityTotals_DEMDecisionInvariant(t *testing.T) {
	e := newVTEnv(t)
	id := e.demApplyActivity(demApplyFlatHike(), false, 0, 0)
	ref := vtReference(t, demApplyFlatHike())
	dem := &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}
	for _, s := range []DEMStreamState{DEMStreamUnchanged, DEMStreamRestored} {
		if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{UserDecision: dem, DEMStream: s}); !errors.Is(err, ErrInvalidValueDecision) {
			t.Fatalf("dem with stream state %d: %v, want ErrInvalidValueDecision", s, err)
		}
	}

	if err := e.db.RecordDEMFallbackDecision(e.ctx, id); err != nil {
		t.Fatalf("RecordDEMFallbackDecision: %v", err)
	}
	el, c := e.rows(id)[valuecheck.MetricElevation], e.cols(id)
	if vtDecision(el) != "user/dem" || el.ReasonCode != valueReasonDEMUnavailable || c.ElevationSource != "device" ||
		!vtNear(c.ElevationGainM, ref.Gain) {
		t.Fatalf("decision %s reason %q mirror %q gain %v, want user/dem dem_unavailable with the file gain %.3f",
			vtDecision(el), el.ReasonCode, c.ElevationSource, c.ElevationGainM, ref.Gain)
	}
	if dem, err := StoredAltitudeIsDEMTx(e.ctx, e.pool, id); err != nil || dem {
		t.Fatalf("StoredAltitudeIsDEMTx = %t, %v; want false for the fallback", dem, err)
	}
	if alts, _ := e.demApplyAltitudes(id); *alts[0] != 800 {
		t.Fatalf("fallback changed the stored altitude: %.1f", *alts[0])
	}
}

// demApplyOriginal attaches a stored original file of format to the
// activity (only its registry row; the file is never read here).
func (e *vtEnv) demApplyOriginal(id, format string) {
	e.t.Helper()
	fileID := uuid.NewString()
	e.exec(`
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/octet-stream', 'synthetic', 1, false, false, 'active')`,
		fileID, e.user, "/synthetic/"+fileID)
	e.exec(`UPDATE activities SET file_id = $2, original_file_format = $3 WHERE id = $1`, id, fileID, format)
}

// RequestActivityValueDecision for the elevation model: refused without an
// original with stream points, queued with one, fulfilled (and the pending
// row cancelled) once the stored altitude is model altitude; a current
// failure refuses a new request until the tiles change.
func TestRequestActivityValueDecision_DEM(t *testing.T) {
	e := newVTEnv(t)
	skipStreamRecomputeJobInsert = func() bool { return true }
	t.Cleanup(func() { skipStreamRecomputeJobInsert = nil })
	id := e.demApplyActivity(demApplyFlatHike(), false, 0, 0)
	removeHalf := e.demApplyTile(demApplyFlatElev, 0.5)

	state := func() (ValueTransitionState, bool) {
		t.Helper()
		states, err := ValueTransitionStates(e.ctx, e.pool, id)
		if err != nil {
			t.Fatal(err)
		}
		st, ok := states[valuecheck.MetricElevation]
		return st, ok
	}
	dem := UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM}
	request := func() (RequestResult, error) {
		t.Helper()
		return e.db.RequestActivityValueDecision(e.ctx, id, e.user, dem, ValueRequestOptions{})
	}

	for _, format := range []string{"fit", "manual", "strava_csv"} {
		if format != "fit" {
			e.demApplyOriginal(id, format)
		}
		var refused *DEMUnavailableError
		if _, err := request(); !errors.As(err, &refused) || refused.Reason != DEMReasonNoOriginalFile {
			t.Fatalf("format %s: request = %v, want no_original_file", format, err)
		}
	}
	e.demApplyOriginal(id, "gpx")
	if res, err := request(); err != nil || !res.Queued {
		t.Fatalf("request = %+v, %v; want queued", res, err)
	}
	if st, ok := state(); !ok || st.Target != valuecheck.SourceDEM || st.State != ValueTransitionPending {
		t.Fatalf("transition %+v (exists %t), want pending dem", st, ok)
	}

	// The worker's verdict on half coverage, recorded with its facts.
	_, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil)
	var applyErr *DEMApplyError
	if !errors.As(err, &applyErr) || !errors.Is(err, ErrDEMCoverageIncomplete) {
		t.Fatalf("ApplyDEMElevation = %v, want incomplete coverage", err)
	}
	st, _ := state()
	pct := applyErr.Stats.CoveragePct()
	if _, err := e.db.FinishValueTransition(e.ctx, ValueTransition{ActivityID: id, Metric: valuecheck.MetricElevation,
		Target: valuecheck.SourceDEM, RequestedAt: st.RequestedAt}, TransitionResult{
		FailedCode: DEMReasonCoveragePartial, Err: err, Permanent: true,
		StreamsRev: &applyErr.StreamsRev, DEMTiles: applyErr.DEMTiles, CoveragePct: &pct}); err != nil {
		t.Fatal(err)
	}
	var refused *DEMUnavailableError
	if _, err := request(); !errors.As(err, &refused) || refused.Reason != DEMReasonCoveragePartial ||
		refused.CoveragePct == nil || *refused.CoveragePct != pct {
		t.Fatalf("request after the failure = %v, want coverage_partial %.1f", err, pct)
	}
	if st, ok := state(); !ok || st.State != ValueTransitionFailed {
		t.Fatalf("refused request changed the failed row: %+v (exists %t)", st, ok)
	}

	// New tiles make the failure stale.
	removeHalf()
	e.demApplyTile(demApplyFlatElev, 1)
	if res, err := request(); err != nil || !res.Queued {
		t.Fatalf("request with new tiles = %+v, %v; want queued", res, err)
	}
	if _, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	if res, err := request(); err != nil || res.Queued || res.Change.ActivityID != "" {
		t.Fatalf("request while applied = %+v, %v; want fulfilled", res, err)
	}
	if st, ok := state(); ok {
		t.Fatalf("transition %+v kept although the altitude is DEM", st)
	}
}
