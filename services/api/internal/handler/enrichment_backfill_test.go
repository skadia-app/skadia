package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func postEnrichmentBackfill(t *testing.T, h *Handler, userID string, want int) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(withUserAndAdmin(t.Context(), userID, true), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/admin/backfill-enrichment", nil)
	rec := httptest.NewRecorder()
	h.BackfillEnrichment(rec, req)
	var body struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if rec.Code != want || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.JobID == "" {
		t.Fatalf("want %d with job_id, got %d: %s", want, rec.Code, rec.Body.String())
	}
	if want == http.StatusAccepted && body.Status != "enrichment backfill started" {
		t.Fatalf("unexpected start status %q", body.Status)
	}
	return body.JobID
}

func waitEnrichmentBackfill(t *testing.T, h *Handler, userID, jobID string) *database.BackgroundJob {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		job, err := h.DB.GetBackgroundJobByType(ctx, userID, "enrichment_backfill", jobID)
		if err != nil || job == nil {
			t.Fatalf("read enrichment job: %v, %v", job, err)
		}
		if job.Status != "running" {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBackfillEnrichment(t *testing.T) {
	for _, outcome := range []string{"completed", "partial failure", "cancelled", "shutdown"} {
		t.Run(outcome, func(t *testing.T) {
			// The jobs must carry the worker ID of the engine: its first
			// heartbeat cancels every job that does not belong to it.
			workerID := newTestWorkerID()
			workerDB, err := database.NewForWorker(t.Context(), testdb.RequireSafeDSN(t), workerID)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(workerDB.Pool.Close)
			pool := workerDB.Pool
			h := newTestHandler(t, pool)
			userID := insertTestUser(t, pool)
			other := insertTestUser(t, pool)
			t.Cleanup(func() {
				_, _ = pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id IN ($1,$2)", userID, other)
			})
			engine := startTestEngineAs(t, pool, workerID, tasks.NewCatalog(), tasks.Hooks{})
			id := insertMinimalActivity(t, h.DB, userID)
			// Block processing until after both HTTP requests have returned.
			release, err := h.DB.AcquireActivityPostProcessLock(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if outcome == "partial failure" {
				if _, err := pool.Exec(t.Context(), "UPDATE activities SET import_pending_hash='pending' WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
				insertMinimalActivity(t, h.DB, userID)
			}
			jobID := postEnrichmentBackfill(t, h, userID, http.StatusAccepted)
			if got := postEnrichmentBackfill(t, h, userID, http.StatusConflict); got != jobID {
				t.Fatalf("conflict job %s, expected %s", got, jobID)
			}
			if !listActiveJobsAs(t, h, userID, true)[jobID].Cancellable {
				t.Fatal("job was not registered as cancellable")
			}
			switch outcome {
			case "completed":
				otherID := postEnrichmentBackfill(t, h, other, http.StatusAccepted)
				if job := waitEnrichmentBackfill(t, h, other, otherID); job.Status != "completed" || job.ProgressTotal != 0 {
					t.Fatalf("unexpected other user's job: %+v", job)
				}
				release()
			case "partial failure":
				release()
			case "cancelled":
				if err := engine.CancelUserRun(t.Context(), userID, jobID); err != nil {
					t.Fatal(err)
				}
			case "shutdown":
				engine.BeginShutdown(t.Context())
			}
			job := waitEnrichmentBackfill(t, h, userID, jobID)
			if job.Error != nil {
				t.Logf("job error: %s", *job.Error)
			}
			switch outcome {
			case "completed":
				if job.Status != "completed" || job.Error != nil || job.ProgressCurrent != 1 || job.ProgressTotal != 1 {
					t.Fatalf("unexpected completion: %+v", job)
				}
			case "partial failure":
				if job.Status != "failed" || job.Error == nil || *job.Error != "enrichment backfill failed for 1 of 2 activities" || job.ProgressCurrent != 2 || job.ProgressTotal != 2 {
					t.Fatalf("unexpected partial failure: %+v", job)
				}
			default:
				if job.Status != "failed" || job.Error == nil || *job.Error != outcome || job.ProgressCurrent != 0 {
					t.Fatalf("unexpected stop: %+v", job)
				}
			}
		})
	}
}

func TestEnrichmentBackfillOwnershipLost(t *testing.T) {
	pool := testdb.Open(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id=$1", userID)
	})
	jobID, _, err := h.reserveEnrichmentBackfill(t.Context(), userID, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(tasks.ErrCauseOwnershipLost)
	h.runEnrichmentBackfill(ctx, userID, jobID, nil)
	job := waitEnrichmentBackfill(t, h, userID, jobID)
	if job.Status != "failed" || job.Error == nil || *job.Error != "interrupted" {
		t.Fatalf("unexpected job after lost ownership: %+v", job)
	}
	// A late completion must leave the terminal state unchanged.
	h.runEnrichmentBackfill(t.Context(), userID, jobID, nil)
	if job = waitEnrichmentBackfill(t, h, userID, jobID); job.Status != "failed" || job.Error == nil || *job.Error != "interrupted" {
		t.Fatalf("late completion changed job: %+v", job)
	}
}
