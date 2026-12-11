package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// drainQueuedRecompute runs the user's stream_recompute jobs (queued
// re-checks of the totals and derived recomputes) until none is left, and
// fails when queue rows stay behind without a job (a caller that queued
// rows must start the job) or the jobs keep coming.
func drainQueuedRecompute(t *testing.T, ctx context.Context, h *Handler, userID string) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = h.DB.Pool.Exec(context.Background(),
			`DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`, userID, database.JobTypeStreamRecompute)
	})
	for range 10 {
		worker := "test-worker/" + uuid.NewString()
		job, err := h.DB.ClaimUserLeaseJob(ctx, worker, userID, []string{database.JobTypeStreamRecompute}, time.Minute)
		if err != nil {
			t.Fatalf("claim stream_recompute job: %v", err)
		}
		if job == nil {
			n, err := h.DB.CountDerivedRecompute(ctx, userID)
			if err != nil {
				t.Fatalf("count queue: %v", err)
			}
			if n != 0 {
				t.Fatalf("%d queue rows without a stream_recompute job", n)
			}
			return
		}
		if err := h.runStreamRecomputeJob(ctx, job, worker, time.Minute); err != nil {
			t.Fatalf("runStreamRecomputeJob: %v", err)
		}
	}
	t.Fatal("stream_recompute jobs keep coming")
}

// A re-check whose input change committed but whose process died before
// the job ran (no job row): the sweep starts the job in any process, the
// job re-checks the totals and, because they changed, recomputes the
// derived results in the same run, silently.
func TestStreamRecompute_QueuedRecheckAfterRestart(t *testing.T) {
	e, _ := newVCEnv(t)
	e.srCleanupJobs()
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFITScaled(t, rvtRound(total*0.5), 0.5))
	if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "auto" {
		t.Fatalf("after import: %s/%s, want auto gps", rvtStr(r.Origin), rvtStr(r.Source))
	}
	e.srDrain()

	// The state a crash leaves behind: the input change and its queue row
	// committed, no job.
	e.exec(`UPDATE activities SET is_indoor = true WHERE id = $1`, id)
	e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, recheck_totals, recompute_derived)
	        VALUES ($1, $2, true, false)`, id, e.userID)
	if e.srRunningJobs() != 0 {
		t.Fatal("setup: a job is running")
	}
	stages := map[string]int{}
	srSetHook(t, func(stage, activityID string) error {
		if activityID == id {
			stages[stage]++
		}
		return nil
	})
	notes := e.srNotifications()

	if n, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil || n < 1 {
		t.Fatalf("sweep = %d, %v; want the user's job", n, err)
	}
	jobID := e.srRun()
	if status, failed, processed := e.srJob(jobID); status != "completed" || failed != 0 || processed != 1 {
		t.Fatalf("job %s failed %d processed %d, want completed 0 1", status, failed, processed)
	}
	if stages["recheck"] != 1 || stages["step"] != 1 {
		t.Fatalf("stages %v, want one re-check and one derived recompute", stages)
	}
	if r, _ := e.row(id, valuecheck.MetricDistance); r.Source != nil {
		t.Fatalf("after the re-check: %s/%s, want no decision (indoor)", rvtStr(r.Origin), rvtStr(r.Source))
	}
	if e.srQueued() != 0 || e.srRunningJobs() != 0 {
		t.Fatalf("queue %d, jobs %d after the run", e.srQueued(), e.srRunningJobs())
	}
	if n := e.srNotifications(); n != notes {
		t.Fatalf("notifications %d, want %d (a re-check is silent)", n, notes)
	}

	// Nothing changes now: a second re-check skips the derived recompute.
	e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, recheck_totals, recompute_derived)
	        VALUES ($1, $2, true, false)`, id, e.userID)
	e.h.DB.StartQueuedRecompute(e.ctx, e.userID)
	e.srRun()
	if stages["recheck"] != 2 || stages["step"] != 1 {
		t.Fatalf("stages %v, want a second re-check without a derived recompute", stages)
	}
	if e.srQueued() != 0 {
		t.Fatalf("queue %d after the unchanged re-check", e.srQueued())
	}
}

// A failing re-check keeps its row (with the re-check still requested) for
// the next run, like a failing derived recompute.
func TestStreamRecompute_FailingRecheckKeepsRow(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	id := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', $3)`, id, e.userID, rvtStart)
	e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, recheck_totals, recompute_derived)
	        VALUES ($1, $2, true, false)`, id, e.userID)
	e.h.DB.StartQueuedRecompute(e.ctx, e.userID)
	srSetHook(t, func(stage, _ string) error {
		if stage == "recheck" {
			return errors.New("synthetic re-check failure")
		}
		return nil
	})
	jobID := e.srRun()
	if status, failed, _ := e.srJob(jobID); status != "completed" || failed != 1 {
		t.Fatalf("job %s failed %d, want completed 1", status, failed)
	}
	var recheck bool
	var attempts int
	if err := e.pool.QueryRow(e.ctx, `
		SELECT recheck_totals, attempts FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).
		Scan(&recheck, &attempts); err != nil || !recheck || attempts != 1 {
		t.Fatalf("row: recheck %v attempts %d (err %v), want true 1", recheck, attempts, err)
	}
}
