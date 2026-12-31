package handler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

const segmentCountsLockSQL = "SELECT FROM segments WHERE id = $1 FOR NO KEY UPDATE"

// staleEffortCount marks the drawn segment as not refreshed.
const staleEffortCount = 99

// queueFinishRun queues a run of the drawn segment, whose counts are out of date.
func (e *importedLiftEnv) queueFinishRun(t *testing.T) (runID string) {
	t.Helper()
	runID = e.queueRun(t, e.drawn)
	e.exec(t, `UPDATE segments SET effort_count = $2 WHERE id = $1`, e.drawn, staleEffortCount)
	return runID
}

// ageRun moves the times of the run into the past.
func (e *importedLiftEnv) ageRun(t *testing.T, runID string, by time.Duration) {
	t.Helper()
	e.exec(t, `UPDATE segment_recalculation_runs SET created_at = created_at - $2::interval, started_at = started_at - $2::interval,
		claimed_at = claimed_at - $2::interval WHERE id = $1`, runID, by)
	e.exec(t, `UPDATE segment_recalculation_run_activities SET processed_at = processed_at - $2::interval WHERE run_id = $1`, runID, by)
}

func (e *importedLiftEnv) runState(t *testing.T, runID string) (status string, refreshed bool) {
	t.Helper()
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		SELECT r.status, s.effort_count <> $2 FROM segment_recalculation_runs r JOIN segments s ON s.id = r.segment_id
		WHERE r.id = $1`, runID, staleEffortCount).Scan(&status, &refreshed); err != nil {
		t.Fatal(err)
	}
	return status, refreshed
}

func (e *importedLiftEnv) wantRun(t *testing.T, when, runID, wantStatus string, wantRefreshed bool) {
	t.Helper()
	if status, refreshed := e.runState(t, runID); status != wantStatus || refreshed != wantRefreshed {
		t.Errorf("%s: run is %s and the segment refreshed: %t; want %s, %t", when, status, refreshed, wantStatus, wantRefreshed)
	}
}

// Runs left behind go on without a new request.
func TestSegmentRunsGoOnAtTheNextInterval(t *testing.T) {
	const interval = 200 * time.Millisecond
	goesOn := func(t *testing.T, e *importedLiftEnv, h *Handler, runID string) {
		t.Helper()
		t.Cleanup(shutdown.Reset) // waits for the worker
		ctx, stop := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			h.runSegmentRecalculations(ctx, interval)
		}()
		defer func() { stop(); <-stopped }()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(interval) {
			status, refreshed := e.runState(t, runID)
			if status == "completed" {
				if !refreshed {
					t.Error("the run is completed, but the segment is not refreshed")
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the run is still %s", status)
			}
		}
	}

	t.Run("claim of a dead process expires later", func(t *testing.T) {
		e := newImportedLiftEnv(t)
		runID := e.queueFinishRun(t)
		e.exec(t, `UPDATE segment_recalculation_run_activities SET status = 'running', claim_token = gen_random_uuid(),
			claimed_by = 'dead', claimed_until = NOW() + INTERVAL '1 second' WHERE run_id = $1`, runID)
		goesOn(t, e, e.h, runID)
	})

	t.Run("the first claim fails", func(t *testing.T) {
		e := newImportedLiftEnv(t)
		runID := e.queueFinishRun(t)
		var claims atomic.Int32
		h := newTestHandler(t, hookedTestPool(t, queryHook{
			text: "SET status = 'running',\n\t\t\t    attempt_count",
			fail: func(string) bool { return claims.Add(1) == 1 },
		}))
		goesOn(t, e, h, runID)
		if got := claims.Load(); got < 2 {
			t.Errorf("%d claims, want the first to fail", got)
		}
	})
}

// A run ends after the counts of its segment are stored, whoever stores them.
func TestSegmentRunEndsAfterItsCounts(t *testing.T) {
	t.Run("another worker while the counts are stored", func(t *testing.T) {
		e := newImportedLiftEnv(t)
		runID := e.queueFinishRun(t)
		refreshes := 0
		h := newTestHandler(t, hookedTestPool(t, queryHook{text: segmentCountsLockSQL, onStart: func() {
			refreshes++
			e.wantRun(t, "before the counts", runID, "running", false)
			e.h.processSegmentRecalculationRuns(t.Context())
			e.wantRun(t, "after another worker", runID, "running", false)
		}}))
		h.processSegmentRecalculationRuns(t.Context())
		e.wantRun(t, "at the end", runID, "completed", true)
		if refreshes != 1 {
			t.Errorf("%d refreshes, want 1", refreshes)
		}
	})

	for name, away := range map[string]time.Duration{"a short": 8 * time.Minute, "a long": time.Hour} {
		t.Run("the process ends before the counts and is away for "+name+" time", func(t *testing.T) {
			e := newImportedLiftEnv(t)
			runID := e.queueFinishRun(t)
			h := newTestHandler(t, hookedTestPool(t, queryHook{text: segmentCountsLockSQL, fail: func(string) bool { return true }}))
			h.processSegmentRecalculationRuns(t.Context())
			e.wantRun(t, "without counts", runID, "running", false)
			e.h.processSegmentRecalculationRuns(t.Context())
			e.wantRun(t, "right after that", runID, "running", false)
			e.ageRun(t, runID, away)
			e.h.processSegmentRecalculationRuns(t.Context())
			e.wantRun(t, "later", runID, "completed", true)
		})
	}

	t.Run("the process stops after the last activity", func(t *testing.T) {
		e := newImportedLiftEnv(t)
		runID := e.queueFinishRun(t)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		h := newTestHandler(t, hookedTestPool(t, queryHook{text: segmentCountsLockSQL, onStart: stop}))
		h.processSegmentRecalculationRuns(ctx)
		e.wantRun(t, "at the end", runID, "completed", true)
	})

	t.Run("the last activity is deleted", func(t *testing.T) {
		e := newImportedLiftEnv(t)
		runID := e.queueFinishRun(t)
		if err := e.h.DB.DeleteActivity(t.Context(), e.userID, e.activityID); err != nil {
			t.Fatal(err)
		}
		e.exec(t, `UPDATE segments SET effort_count = $2 WHERE id = $1`, e.drawn, staleEffortCount)
		e.ageRun(t, runID, 8*time.Minute)
		e.h.processSegmentRecalculationRuns(t.Context())
		e.wantRun(t, "after that", runID, "completed", true)
		var total int
		if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT total_activities FROM segment_recalculation_runs WHERE id = $1`, runID).Scan(&total); err != nil {
			t.Fatal(err)
		}
		if total != 0 {
			t.Errorf("%d activities in total, want none", total)
		}
	})
}

// A run without activities ends in its turn, after the runs before it.
func TestEmptySegmentRunTakesItsTurn(t *testing.T) {
	e := newImportedLiftEnv(t)
	e.exec(t, `UPDATE segments SET visibility = 'public' WHERE id = $1`, e.drawn)
	before := e.queueRun(t, e.drawn)
	runID, total, err := e.h.DB.SeedSegmentRecalculationRun(t.Context(), e.userID, database.SegmentRecalculationScope{
		SegmentID: e.drawn, Audience: database.SegmentViewers, OperationID: uuid.NewString(), FromAt: new(time.Now().AddDate(10, 0, 0)),
	}, "empty", map[string]any{"visibility": "user_visible"})
	if err != nil || total != 0 {
		t.Fatalf("request = %d activities, %v; want none", total, err)
	}
	refreshes := 0
	h := newTestHandler(t, hookedTestPool(t, queryHook{text: segmentCountsLockSQL, onStart: func() {
		if refreshes++; refreshes == 1 {
			if status, _ := e.runState(t, runID); status != "queued" {
				t.Errorf("during the run before, the empty one is %s, want queued", status)
			}
		}
	}}))
	h.processSegmentRecalculationRuns(t.Context())
	for _, id := range []string{before, runID} {
		if status, _ := e.runState(t, id); status != "completed" {
			t.Errorf("run is %s at the end, want completed", status)
		}
	}
	if refreshes != 2 {
		t.Errorf("%d refreshes, want one for each run", refreshes)
	}
}

// A run whose counts cannot be stored fails after a while, so that it does not
// stand in the job list forever.
func TestSegmentRunIsGivenUpWithoutCounts(t *testing.T) {
	e := newImportedLiftEnv(t)
	runID := e.queueFinishRun(t)
	h := newTestHandler(t, hookedTestPool(t, queryHook{text: segmentCountsLockSQL, fail: func(string) bool { return true }}))
	h.processSegmentRecalculationRuns(t.Context())
	for _, step := range []struct {
		wait time.Duration
		want string
	}{{8 * time.Minute, "running"}, {8 * time.Minute, "failed"}} {
		e.ageRun(t, runID, step.wait)
		h.processSegmentRecalculationRuns(t.Context())
		e.wantRun(t, "after another "+step.wait.String(), runID, step.want, false)
	}
	again := e.recompute(t, e.userID)
	if again == runID {
		t.Fatal("a new request returned the failed run")
	}
	e.h.processSegmentRecalculationRuns(t.Context())
	e.wantRun(t, "new request", again, "completed", true)
}

// Runs that cannot be finished do not hold up the activities of others: only one
// of them is tried at a time.
func TestUnfinishableRunsDoNotHoldUpActivities(t *testing.T) {
	e := newImportedLiftEnv(t)
	for _, segmentID := range []string{e.drawn, e.imported} {
		runID := e.queueRun(t, segmentID)
		e.exec(t, `UPDATE segment_recalculation_run_activities SET status = 'completed', processed_at = NOW() WHERE run_id = $1`, runID)
		e.ageRun(t, runID, 8*time.Minute)
	}
	open := e.recompute(t, e.userID)
	before := 0
	processed := func() (processed int) {
		t.Helper()
		if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT processed_activities FROM segment_recalculation_runs WHERE id = $1`, open).Scan(&processed); err != nil {
			t.Fatal(err)
		}
		return processed
	}
	h := newTestHandler(t, hookedTestPool(t, queryHook{text: segmentCountsLockSQL, fail: func(string) bool {
		if processed() == 0 {
			before++
		}
		return true
	}}))
	h.processSegmentRecalculationRuns(t.Context())
	if before != 1 || processed() != 1 {
		t.Errorf("%d tries before the activity and %d processed activities, want 1 and 1", before, processed())
	}
}

// An activity whose processes keep dying is not tried forever.
func TestSegmentRunGivesUpActivityAfterExpiredClaims(t *testing.T) {
	for _, tc := range []struct {
		attempts, matches    int
		activity, run, cause string
	}{
		{2, 1, "completed", "completed", ""},
		{3, 0, "failed", "failed", "activity_failed"},
	} {
		// A worker that is stopped before it ends the activity changes nothing.
		e := newImportedLiftEnv(t)
		runID := e.queueFinishRun(t)
		e.exec(t, `UPDATE segment_recalculation_run_activities SET status = 'running', claim_token = gen_random_uuid(),
			claimed_by = 'dead', claimed_until = NOW() - INTERVAL '1 second', attempt_count = $2 WHERE run_id = $1`, runID, tc.attempts)
		claim, err := e.h.DB.ClaimNextSegmentRecalculationActivity(t.Context(), "stopped", time.Minute)
		if err != nil || claim == nil || claim.RunID != runID {
			t.Fatalf("claim = %+v, %v", claim, err)
		}
		if err := e.h.DB.ReleaseSegmentRecalculationActivity(t.Context(), *claim); err != nil {
			t.Fatal(err)
		}
		e.h.processSegmentRecalculationRuns(t.Context())
		var activity, cause string
		if err := e.h.DB.Pool.QueryRow(t.Context(), `
			SELECT status, COALESCE(error_code, '') FROM segment_recalculation_run_activities WHERE run_id = $1`, runID).Scan(&activity, &cause); err != nil {
			t.Fatal(err)
		}
		if activity != tc.activity || cause != tc.cause {
			t.Errorf("after %d expired claims: activity %s (%s), want %s (%s)", tc.attempts, activity, cause, tc.activity, tc.cause)
		}
		if id, _ := e.current(t, e.drawn); (id != e.drawnEffort) != (tc.matches == 1) {
			t.Errorf("after %d expired claims: effort %s, before %s", tc.attempts, id, e.drawnEffort)
		}
		e.wantRun(t, "at the end", runID, tc.run, true)
	}
}
