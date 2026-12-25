package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// importedLiftEnv holds an activity along two lifts on the same line, one
// imported from map data and one drawn by the user, each with one effort.
type importedLiftEnv struct {
	h              *Handler
	userID         string
	activityID     string
	startedAt      time.Time
	imported       string
	drawn          string
	importedEffort string
	drawnEffort    string
}

func newImportedLiftEnv(t *testing.T) *importedLiftEnv {
	t.Helper()
	return newImportedLiftEnvIn(t, fusionTestPool(t))
}

func newImportedLiftEnvIn(t *testing.T, pool *pgxpool.Pool) *importedLiftEnv {
	t.Helper()
	e := &importedLiftEnv{h: newTestHandler(t, pool), userID: insertTestUser(t, pool)}
	e.activityID = insertMinimalActivity(t, e.h.DB, e.userID)
	if err := pool.QueryRow(t.Context(), `SELECT started_at FROM activities WHERE id = $1`, e.activityID).Scan(&e.startedAt); err != nil {
		t.Fatalf("load activity: %v", err)
	}
	insertStreams(t, e.h.DB, e.activityID, e.points(3*time.Second))
	if err := e.h.DB.EnsureActivityTrack(t.Context(), e.activityID); err != nil {
		t.Fatalf("EnsureActivityTrack: %v", err)
	}
	lift := func(imported bool) (segmentID, effortID string) {
		segmentID = insertTestSegment(t, pool, e.userID, TestSegmentOpts{Track: "LINESTRING(20 10, 20.001 10.001)", SegmentType: "lift"})
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segmentID) })
		if imported {
			if _, err := pool.Exec(t.Context(), `UPDATE segments SET osm_lift_id = $2 WHERE id = $1`, segmentID, time.Now().UnixNano()); err != nil {
				t.Fatalf("make an imported lift: %v", err)
			}
		}
		if err := pool.QueryRow(t.Context(), `
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at,
			                             elapsed_time_s, sport_type, sub_type, in_leaderboard, is_lift_segment_match)
			VALUES ($1, $2, $3, $4, $5, 120, 'cycling', 'generic', false, $6)
			RETURNING id`, segmentID, segmentCurrentVersionID(t, pool, segmentID), e.activityID, e.userID, e.startedAt, imported).Scan(&effortID); err != nil {
			t.Fatalf("insert effort: %v", err)
		}
		return segmentID, effortID
	}
	e.imported, e.importedEffort = lift(true)
	e.drawn, e.drawnEffort = lift(false)
	return e
}

// current returns the ID and time of the only current effort of the segment.
func (e *importedLiftEnv) current(t *testing.T, segmentID string) (effortID string, elapsedS int) {
	t.Helper()
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		SELECT string_agg(id::text, ','), COALESCE(max(elapsed_time_s), 0) FROM segment_efforts
		WHERE segment_id = $1 AND superseded_at IS NULL HAVING count(*) > 0`, segmentID).Scan(&effortID, &elapsedS); err != nil {
		t.Fatalf("current effort: %v", err)
	}
	return effortID, elapsedS
}

func (e *importedLiftEnv) queueRun(t *testing.T, segmentID string) string {
	t.Helper()
	runID := uuid.NewString()
	if _, err := e.h.DB.Pool.Exec(t.Context(), `
		INSERT INTO segment_recalculation_segment_state (segment_id, generation) VALUES ($1, 1)`, segmentID); err != nil {
		t.Fatalf("insert run state: %v", err)
	}
	if _, err := e.h.DB.Pool.Exec(t.Context(), `
		INSERT INTO segment_recalculation_runs (id, segment_id, actor_user_id, operation_key_hash, idempotency_key,
		                                        generation, reason, metadata, total_activities)
		VALUES ($1, $2, $3, 'earlier', $4, 1, 'manual segment recompute', '{}', 1)`,
		runID, segmentID, e.userID,
		"segment:"+segmentID+":reason:manual_segment_recompute:audience:segment_owner:from:unbounded:until:unbounded:policy:segment_recalculation_v1:operation:earlier"); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if _, err := e.h.DB.Pool.Exec(t.Context(), `
		INSERT INTO segment_recalculation_run_activities (run_id, activity_id, user_id, status) VALUES ($1, $2, $3, 'queued')`,
		runID, e.activityID, e.userID); err != nil {
		t.Fatalf("insert run activity: %v", err)
	}
	return runID
}

// Ordinary matching finds no efforts on imported lifts and leaves those of the
// lift detection alone. Efforts on drawn lifts are matched as on any segment.
func TestMatchingLeavesImportedLiftEffortsAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		run        func(*testing.T, *importedLiftEnv) error
		drawnStays bool
	}{
		"all segments of the activity": {run: func(t *testing.T, e *importedLiftEnv) error {
			return MatchActivitySegments(t.Context(), e.h.DB, e.activityID, e.userID)
		}},
		"after merging recordings": {run: func(t *testing.T, e *importedLiftEnv) error {
			return e.h.RecomputeEffortsForActivity(t.Context(), e.activityID, e.userID)
		}},
		"one segment": {drawnStays: true, run: func(t *testing.T, e *importedLiftEnv) error {
			return e.h.recomputeSegmentEffortsForActivity(t.Context(), e.imported, e.activityID, e.userID)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			if err := tc.run(t, e); err != nil {
				t.Fatal(err)
			}
			if id, elapsed := e.current(t, e.imported); id != e.importedEffort || elapsed != 120 {
				t.Errorf("imported lift: effort %s with %d s, want the detected one with 120 s", id, elapsed)
			}
			id, elapsed := e.current(t, e.drawn)
			if tc.drawnStays && id != e.drawnEffort {
				t.Errorf("drawn lift: effort %s, want the earlier one", id)
			}
			if !tc.drawnStays && (id == e.drawnEffort || elapsed != 15) {
				t.Errorf("drawn lift: effort %s with %d s, want a matched one with 15 s", id, elapsed)
			}
		})
	}
}

// Without a detection, clearing the lifts of an activity removes the efforts on
// imported lifts only, and the count of the lift follows.
func TestClearLiftsKeepsDrawnLiftEfforts(t *testing.T) {
	e := newImportedLiftEnv(t)
	if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE activities SET visibility = 'public', lift_count = 1 WHERE id = $1`, e.activityID); err != nil {
		t.Fatalf("prepare activity: %v", err)
	}
	stored := func() (efforts, lifts int) {
		t.Helper()
		if err := e.h.DB.RefreshSegmentResults(t.Context(), e.drawn); err != nil {
			t.Fatalf("RefreshSegmentResults: %v", err)
		}
		if err := e.h.DB.Pool.QueryRow(t.Context(), `
			SELECT effort_count, (SELECT lift_count FROM activities WHERE id = $2) FROM segments WHERE id = $1`,
			e.imported, e.activityID).Scan(&efforts, &lifts); err != nil {
			t.Fatalf("stored counts: %v", err)
		}
		return efforts, lifts
	}
	if err := e.h.DB.RefreshSegmentResults(t.Context(), e.imported); err != nil {
		t.Fatalf("RefreshSegmentResults: %v", err)
	}
	if efforts, _ := stored(); efforts != 1 {
		t.Fatalf("effort count before = %d, want 1", efforts)
	}
	if err := enrichment.ClearLifts(t.Context(), e.h.DB, e.userID, e.activityID, enrichment.StreamEnrichmentSettings{}); err != nil {
		t.Fatalf("ClearLifts: %v", err)
	}
	if efforts, lifts := stored(); efforts != 0 || lifts != 0 {
		t.Errorf("imported lift has %d efforts, activity %d lifts; want 0 and 0", efforts, lifts)
	}
	if id, _ := e.current(t, e.drawn); id != e.drawnEffort {
		t.Errorf("drawn lift: effort %s, want the earlier one", id)
	}
}

// With the detection switched off, a run that replaces the lifts removes them.
// Other runs, for example after a change of values, leave them alone.
func TestStreamEnrichmentWithoutLiftDetection(t *testing.T) {
	e := newImportedLiftEnv(t)
	for _, replace := range []bool{false, true} {
		if err := enrichment.RunStreamEnrichment(t.Context(), e.h.DB, e.userID, e.activityID, enrichment.StreamEnrichmentSettings{ReplaceLifts: replace}); err != nil {
			t.Fatalf("RunStreamEnrichment: %v", err)
		}
		left, err := database.ImportedLiftSegmentIDs(t.Context(), e.h.DB.Pool, e.activityID)
		if err != nil || (len(left) == 0) != replace {
			t.Errorf("lifts with efforts = %v, %v (replaced: %t)", left, err, replace)
		}
	}
	if id, _ := e.current(t, e.drawn); id != e.drawnEffort {
		t.Errorf("drawn lift: effort %s, want the earlier one", id)
	}
}

// A recalculation removes the lifts itself only if the recording has no GPS.
// Otherwise the detection replaces them, so that they stay if it fails.
func TestRecomputeClearsLiftsWithoutGPS(t *testing.T) {
	e := newImportedLiftEnv(t)
	var segments database.SegmentCollector
	run := activityRecompute{h: e.h, activityID: e.activityID, userID: e.userID, scope: recomputeScopeFlags{doGeo: true, doLifts: true}, segments: &segments}
	for _, hasGPS := range []bool{true, false} {
		if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE activities SET has_gps = $2 WHERE id = $1`, e.activityID, hasGPS); err != nil {
			t.Fatalf("has_gps: %v", err)
		}
		// With GPS only the detection replaces lifts. It is left out here, as it
		// finds none in the fixture: nothing else may remove them.
		run.scope.doStreamEnrichment = !hasGPS
		if err := run.enrichActivity(t.Context(), &model.ActivityData{HasGPS: hasGPS}, 0); err != nil {
			t.Fatalf("enrichActivity: %v", err)
		}
		left, err := database.ImportedLiftSegmentIDs(t.Context(), e.h.DB.Pool, e.activityID)
		if err != nil || (len(left) == 1) != hasGPS {
			t.Errorf("lifts with efforts = %v, %v (GPS: %t)", left, err, hasGPS)
		}
	}
}

// The refresh at the end of a run over many activities also happens if the run
// was cancelled: the efforts are already changed.
func TestCollectedSegmentsAreRefreshedAfterCancel(t *testing.T) {
	e := newImportedLiftEnv(t)
	if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE activities SET visibility = 'public' WHERE id = $1`, e.activityID); err != nil {
		t.Fatalf("visibility: %v", err)
	}
	count := func() (n int) {
		t.Helper()
		if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT effort_count FROM segments WHERE id = $1`, e.imported).Scan(&n); err != nil {
			t.Fatalf("effort count: %v", err)
		}
		return n
	}
	if err := e.h.DB.RefreshSegmentResults(t.Context(), e.imported); err != nil {
		t.Fatalf("RefreshSegmentResults: %v", err)
	}
	var segments database.SegmentCollector
	if err := enrichment.ClearLifts(t.Context(), e.h.DB, e.userID, e.activityID, enrichment.StreamEnrichmentSettings{Segments: &segments}); err != nil {
		t.Fatalf("ClearLifts: %v", err)
	}
	if n := count(); n != 1 {
		t.Fatalf("effort count before the end of the run = %d, want the earlier 1", n)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := segments.Refresh(ctx, e.h.DB); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if n := count(); n != 0 {
		t.Errorf("effort count after the run = %d, want 0", n)
	}
}

// Trims and their removal match the segments again; the detected lift ride and
// the lift count of the activity stay.
func TestTrimKeepsImportedLiftEfforts(t *testing.T) {
	f := newEditWindowFixture(t)
	pool := f.h.DB.Pool
	id := f.importedActivity(t)
	lift := insertTestSegment(t, pool, f.userID, TestSegmentOpts{Track: "LINESTRING(20 10, 20.001 10.001)", SegmentType: "lift"})
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, lift) })
	if _, err := pool.Exec(t.Context(), `UPDATE segments SET osm_lift_id = $2 WHERE id = $1`, lift, time.Now().UnixNano()); err != nil {
		t.Fatalf("make an imported lift: %v", err)
	}
	var effortID string
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at,
		                             elapsed_time_s, sport_type, sub_type, in_leaderboard, is_lift_segment_match)
		VALUES ($1, $2, $3, $4, $5, 120, 'cycling', 'generic', false, true)
		RETURNING id`, lift, segmentCurrentVersionID(t, pool, lift), id, f.userID, editWindowBase.Add(6*time.Minute)).Scan(&effortID); err != nil {
		t.Fatalf("insert effort: %v", err)
	}
	check := func(step string) {
		t.Helper()
		if _, err := f.h.recomputeStreamDerived(t.Context(), database.DerivedRecomputeItem{ActivityID: id}, f.userID); err != nil {
			t.Fatalf("%s: recompute: %v", step, err)
		}
		if err := f.h.DB.RecomputeLiftStats(t.Context(), f.userID, id); err != nil {
			t.Fatalf("%s: lift stats: %v", step, err)
		}
		var kept bool
		var lifts int
		if err := pool.QueryRow(t.Context(), `
			SELECT EXISTS (SELECT 1 FROM segment_efforts WHERE id = $2 AND superseded_at IS NULL), lift_count
			FROM activities WHERE id = $1`, id, effortID).Scan(&kept, &lifts); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if !kept || lifts != 1 {
			t.Errorf("%s: effort kept = %t with %d lifts, want true with 1", step, kept, lifts)
		}
	}
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": editWindowBase.Add(5 * time.Minute).Format(time.RFC3339),
		"trim_end":   editWindowBase.Add(15 * time.Minute).Format(time.RFC3339),
	})
	check("after the trim")
	f.discardEdits(t, id)
	check("after discarding it")
}

// A run queued before imported lifts were refused ends without a change.
func TestQueuedRunOfImportedLiftKeepsEfforts(t *testing.T) {
	e := newImportedLiftEnv(t)
	runID := e.queueRun(t, e.imported)
	e.h.processSegmentRecalculationRuns(t.Context())
	var status string
	var processed int
	if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT status, processed_activities FROM segment_recalculation_runs WHERE id = $1`, runID).Scan(&status, &processed); err != nil {
		t.Fatalf("load run: %v", err)
	}
	if status != "completed" || processed != 1 {
		t.Errorf("run = %s with %d activities, want completed with 1", status, processed)
	}
	if id, _ := e.current(t, e.imported); id != e.importedEffort {
		t.Errorf("effort %s, want the detected one", id)
	}
}

// Every request that would recalculate an imported lift is refused, also while
// an earlier run is unfinished. Publishing it needs no recalculation.
func TestImportedLiftRequests(t *testing.T) {
	e := newImportedLiftEnv(t)
	pool := e.h.DB.Pool
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)
	r := chi.NewRouter()
	r.Post("/segments/{id}/recompute", e.h.RecomputeSegment)
	r.Post("/segments/{id}/reverse", e.h.ReverseSegment)
	r.Post("/segments/{id}/publish", e.h.PublishSegment)
	r.Patch("/segments/{id}/versions/{version_id}/validity", e.h.UpdateSegmentVersionValidity)
	r.Patch("/segments/{id}/versions/{version_id}/geometry", e.h.UpdateSegmentVersionGeometry)
	requestAs := func(userID string, isAdmin bool, method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, "/segments/"+e.imported+path, strings.NewReader(body))
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, isAdmin))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v: %s", path, err, rec.Body.String())
		}
		return rec.Code, answer
	}
	request := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		return requestAs(e.userID, true, method, path, body)
	}
	runID := e.queueRun(t, e.imported)
	version := "/versions/" + segmentCurrentVersionID(t, pool, e.imported)
	from := time.Now().Add(-72 * time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/recompute", `{"operation_id":"` + uuid.NewString() + `"}`},
		{http.MethodPost, "/reverse", `{}`},
		{http.MethodPatch, version + "/validity", `{"operation_id":"` + uuid.NewString() + `","valid_from_at":"` + from + `","valid_until_at":null}`},
		{http.MethodPatch, version + "/geometry", `{"operation_id":"` + uuid.NewString() + `","equivalence_decision":"new_group","recalculate":true,"track_geojson":{"type":"LineString","coordinates":[[20,10],[20.002,10.002]]}}`},
	} {
		if status, answer := request(tc.method, tc.path, tc.body); status != http.StatusUnprocessableEntity || answer["code"] != "segment_lift_managed" {
			t.Errorf("%s = %d %v, want 422 segment_lift_managed", tc.path, status, answer)
		}
	}

	// Others learn nothing about the segment beyond what they learned before.
	other := insertTestUser(t, pool)
	for _, path := range []string{"/reverse", "/publish"} {
		if status, answer := requestAs(other, false, http.MethodPost, path, `{}`); answer["code"] == "segment_lift_managed" || status < 400 {
			t.Errorf("%s by another user = %d %v, want a refusal without the reason", path, status, answer)
		}
	}

	if _, err := pool.Exec(t.Context(), `UPDATE segments SET visibility = 'private' WHERE id = $1`, e.imported); err != nil {
		t.Fatalf("make private: %v", err)
	}
	status, answer := request(http.MethodPost, "/publish", `{"operation_id":"`+uuid.NewString()+`"}`)
	if _, hasRun := answer["run_id"]; status != http.StatusOK || answer["status"] != "published" || hasRun {
		t.Errorf("publish = %d %v, want 200 published without a run", status, answer)
	}
	var visibility string
	var runs int
	if err := pool.QueryRow(t.Context(), `
		SELECT visibility, (SELECT count(*) FROM segment_recalculation_runs WHERE segment_id = s.id AND id <> $2)
		FROM segments s WHERE id = $1`, e.imported, runID).Scan(&visibility, &runs); err != nil {
		t.Fatalf("load segment: %v", err)
	}
	if visibility != "public" || runs != 0 {
		t.Errorf("segment is %s with %d new runs, want public with 0", visibility, runs)
	}
	if id, _ := e.current(t, e.imported); id != e.importedEffort {
		t.Errorf("effort %s, want the detected one", id)
	}
}
