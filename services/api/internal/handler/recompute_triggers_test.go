//go:build integration

package handler

// Integration test pinning the readiness-trigger contract for RecomputeAllTSS
// (R1-#11): after a successful async TSS recompute the handler must call
// AnalyticsInvalidator.PublishAnalyticsInvalidate with the authenticated user's
// ID.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// TestRecomputeAllTSS_Triggers verifies that the POST /api/v1/admin/recompute-tss
// worker fires PublishAnalyticsInvalidate after the calculation
// completes successfully. Uses 0 activities — RecomputeAllTSS returns nil
// immediately (RecalculatePMC exits early when there are no activities) and
// the trigger must still fire.
func TestRecomputeAllTSS_Triggers_AnalyticsInvalidate(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)

	// Clean up background_jobs and notifications rows created during the test.
	// background_jobs.user_id is plain TEXT — no FK cascade from users deletion.
	t.Cleanup(func() {
		ctx := context.Background()
		pool.Exec(ctx, "DELETE FROM notifications WHERE user_id = $1", uid)   //nolint:errcheck
		pool.Exec(ctx, "DELETE FROM background_jobs WHERE user_id = $1", uid) //nolint:errcheck
	})

	fake := &event.FakeInvalidator{}
	h := &Handler{
		DB:                   &database.DB{Pool: pool},
		PMC:                  &pmc.Service{DB: &database.DB{Pool: pool}},
		AnalyticsInvalidator: fake,
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/recompute-tss", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), uid, true))
	rec := httptest.NewRecorder()
	h.RecomputeAllTSS(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("RecomputeAllTSS: code = %d body = %s, want 202", rec.Code, rec.Body.String())
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp["status"] != "started" {
		t.Fatalf("response status = %q, want \"started\"", resp["status"])
	}

	runLoadJob(t, h, uid)
	calls := fake.CallsCopy()
	if len(calls) != 1 {
		t.Fatalf("FakeInvalidator.calls = %d, want 1", len(calls))
	}
	if calls[0] != uid {
		t.Errorf("FakeInvalidator.calls[0] = %q, want %q", calls[0], uid)
	}
}

// TestRecomputeAllTSS_AlreadyRunning_NoInvalidate verifies that when a TSS
// recompute job is already running the handler returns 200 without publishing.
func TestRecomputeAllTSS_AlreadyRunning_NoInvalidate(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)

	ctx := context.Background()
	t.Cleanup(func() {
		pool.Exec(ctx, "DELETE FROM notifications WHERE user_id = $1", uid)   //nolint:errcheck
		pool.Exec(ctx, "DELETE FROM background_jobs WHERE user_id = $1", uid) //nolint:errcheck
	})

	// Pre-insert a running job so the guard blocks a second insert.
	db := &database.DB{Pool: pool}
	firstJobID, inserted, err := db.InsertBackgroundJobGuarded(ctx, uid, "recompute_all_tss", nil, nil, 0)
	if err != nil {
		t.Fatalf("seed running job: %v", err)
	}
	if !inserted {
		t.Fatal("could not seed running job — another job may be running for this user")
	}
	// Ensure the seeded job is completed at test end so the partial unique index
	// does not block unrelated tests for the same user.
	t.Cleanup(func() {
		db.CompleteBackgroundJob(ctx, firstJobID, false, "") //nolint:errcheck
	})

	fake := &event.FakeInvalidator{}
	h := &Handler{
		DB:                   db,
		PMC:                  &pmc.Service{DB: db},
		AnalyticsInvalidator: fake,
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/recompute-tss", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), uid, true))
	rec := httptest.NewRecorder()
	h.RecomputeAllTSS(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("already_running: code = %d body = %s, want 200", rec.Code, rec.Body.String())
	}

	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp["status"] != "already_running" {
		t.Fatalf("response status = %q, want \"already_running\"", resp["status"])
	}

	if calls := fake.CallsCopy(); len(calls) != 0 {
		t.Errorf("FakeInvalidator.calls = %v, want []", calls)
	}
}
