package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func fusionComputingResponse(t *testing.T, h *Handler, userID, path string) bool {
	t.Helper()
	method, serve, want := http.MethodGet, h.GetFusionCases, http.StatusOK
	if path == "/fusion-queue/rescan" {
		method, serve, want = http.MethodPost, h.RescanFusionQueue, http.StatusAccepted
	}
	req := httptest.NewRequest(method, path, nil)
	rr := httptest.NewRecorder()
	serve(rr, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)))
	var body struct {
		Computing *bool `json:"computing"`
	}
	if rr.Code != want || json.Unmarshal(rr.Body.Bytes(), &body) != nil || body.Computing == nil {
		t.Fatalf("%s: %d %s", path, rr.Code, rr.Body)
	}
	return *body.Computing
}

func TestFusionQueue_FailedJobPausesAutomaticTriggers(t *testing.T) {
	h, db, user := fusionIncrementalSetup(t)
	fusionDays(t, db, user, 1)
	h.fusionCompare = func(context.Context, string, string) (*importer.FusionCandidate, error) {
		panic("comparison failed")
	}
	runFusionJob(t, h, user)
	otherProcess := &Handler{DB: db, FusionQueueDebounce: -1}
	t.Cleanup(otherProcess.StopPendingTimers)
	for _, path := range []string{"/fusion-queue/cases", "/fusion-queue/cases?trigger=debounced"} {
		computing := fusionComputingResponse(t, otherProcess, user, path)
		waitForFusionJobEnd(t, db, user)
		if computing || countUserRows(t, db, "background_jobs", user) != 1 {
			t.Fatalf("%s restarted the failed job, computing = %v", path, computing)
		}
	}
	invalidateFusionTestCache(t, db, user)
	otherProcess.MaybeTriggerFusionQueueCompute(t.Context(), user)
	waitForFusionJobEnd(t, db, user)
	if countUserRows(t, db, "background_jobs", user) != 1 {
		t.Fatal("import or timer restarted the failed job")
	}
	other := insertTestUser(t, db.Pool)
	cleanupUserJobsAndNotifs(t, db, other)
	fusionDays(t, db, other, 1)
	if !fusionComputingResponse(t, otherProcess, other, "/fusion-queue/cases") {
		t.Fatal("another account was paused")
	}
	waitForFusionJobEnd(t, db, other)
	if !fusionComputingResponse(t, otherProcess, user, "/fusion-queue/rescan") {
		t.Fatal("manual rescan was paused")
	}
	waitForFusionJobEnd(t, db, user)
	invalidateFusionTestCache(t, db, user)
	if !fusionComputingResponse(t, otherProcess, user, "/fusion-queue/cases") {
		t.Fatal("success did not reset the pause")
	}
	waitForFusionJobEnd(t, db, user)
}

func TestFusionQueue_RetryAfterPause(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		failures, ageSeconds int
		wantStart            bool
	}{
		{"first failure", 1, 75, true},
		{"second failure", 2, 75, false},
		{"second pause elapsed", 2, 135, true},
		{"long streak", 8, 900, false},
		{"capped pause elapsed", 8, 990, true},
		{"stops alone", 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, db, user := fusionIncrementalSetup(t)
			fusionDays(t, db, user, 1)
			execFusionTestSQL(t, db, `INSERT INTO background_jobs(user_id,job_type,status,finished_at)
                SELECT $1,'fusion_queue_compute','failed',now() - make_interval(secs => $2 + n)
                FROM generate_series(1,$3::int) n`, user, tc.ageSeconds, tc.failures)
			execFusionTestSQL(t, db, `INSERT INTO background_jobs(user_id,job_type,status,finished_at,error)
                SELECT $1,'fusion_queue_compute','failed',now(),reason
                FROM unnest(ARRAY['cancelled','shutdown','interrupted']) reason`, user)
			computing := fusionComputingResponse(t, h, user, "/fusion-queue/cases")
			waitForFusionJobEnd(t, db, user)
			if computing != tc.wantStart {
				t.Fatalf("computing = %v, want %v", computing, tc.wantStart)
			}
		})
	}
}

// An import during the pause gets its comparison without another visit.
func TestFusionQueue_ImportDuringPauseIsComparedAfterwards(t *testing.T) {
	h, db, user := fusionIncrementalSetup(t)
	fusionDays(t, db, user, 1)
	execFusionTestSQL(t, db, `INSERT INTO background_jobs(user_id,job_type,status,finished_at)
		VALUES ($1,'fusion_queue_compute','failed',clock_timestamp() - interval '58 seconds')`, user)
	invalidateFusionTestCache(t, db, user)
	h.MaybeTriggerFusionQueueCompute(t.Context(), user)
	if countUserRows(t, db, "background_jobs", user) != 1 {
		t.Fatal("the import started a comparison during the pause")
	}
	deadline := time.Now().Add(20 * time.Second)
	for countUserRows(t, db, "background_jobs", user) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("no comparison after the pause")
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitForFusionJobEnd(t, db, user)
	if state, err := db.GetFusionCacheState(t.Context(), user); err != nil || state.Stale {
		t.Fatalf("stale = %v, error = %v, want a finished comparison", state.Stale, err)
	}
}
