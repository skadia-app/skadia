package database

import (
	"testing"
)

// drqRunningJobs counts the running stream_recompute jobs of the user.
func drqRunningJobs(e *vtEnv) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `
		SELECT count(*) FROM background_jobs
		WHERE user_id = $1 AND job_type = $2 AND status = 'running'`, e.user, JobTypeStreamRecompute).Scan(&n); err != nil {
		e.t.Fatalf("count jobs: %v", err)
	}
	return n
}

func drqCleanupJobs(e *vtEnv) {
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, e.user)
	})
}

// A queued change inserts the user's job and wakes the runner; a second
// change while it runs inserts none.
func TestAfterTotalsChange_InsertsStreamRecomputeJob(t *testing.T) {
	e := newVTEnv(t)
	drqCleanupJobs(e)
	var woken []string
	e.db.SetDerivedRecomputeWake(func(u string) { woken = append(woken, u) })

	id := e.activity(vtAct{})
	if ch := e.apply(id, TotalsOptions{UserDecision: drqGPS()}); !ch.RecomputeQueued {
		t.Fatalf("decision change %+v, want queued", ch)
	}
	if n := drqRunningJobs(e); n != 1 {
		t.Fatalf("running jobs = %d, want 1", n)
	}
	if len(woken) != 1 || woken[0] != e.user {
		t.Fatalf("wake calls %v, want one for the user", woken)
	}
	other := e.activity(vtAct{})
	if ch := e.apply(other, TotalsOptions{UserDecision: drqGPS()}); !ch.RecomputeQueued {
		t.Fatalf("second change %+v, want queued", ch)
	}
	if n := drqRunningJobs(e); n != 1 {
		t.Fatalf("running jobs = %d after a second change, want still 1", n)
	}
	var params string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT run_params->>'user_id' FROM background_jobs
		WHERE user_id = $1 AND job_type = $2 AND status = 'running'`, e.user, JobTypeStreamRecompute).Scan(&params); err != nil || params != e.user {
		t.Fatalf("run_params user %q (err %v), want %q", params, err, e.user)
	}
}

// The sweep restores a job whose insert was lost; a second sweep adds none.
func TestEnsureDerivedRecomputeJobs_RestoresLostJob(t *testing.T) {
	e := newVTEnv(t)
	drqCleanupJobs(e)
	skipStreamRecomputeJobInsert = func() bool { return true }
	t.Cleanup(func() { skipStreamRecomputeJobInsert = nil })

	id := e.activity(vtAct{})
	if ch := e.apply(id, TotalsOptions{UserDecision: drqGPS()}); !ch.RecomputeQueued {
		t.Fatalf("decision change %+v, want queued", ch)
	}
	if n := drqRunningJobs(e); n != 0 {
		t.Fatalf("running jobs = %d with the insert skipped, want 0", n)
	}
	skipStreamRecomputeJobInsert = nil

	n, err := e.db.EnsureDerivedRecomputeJobs(e.ctx)
	if err != nil || n < 1 {
		t.Fatalf("EnsureDerivedRecomputeJobs = %d, %v; want at least the user's job", n, err)
	}
	if got := drqRunningJobs(e); got != 1 {
		t.Fatalf("running jobs = %d after the sweep, want 1", got)
	}
	if _, err := e.db.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if got := drqRunningJobs(e); got != 1 {
		t.Fatalf("running jobs = %d after the second sweep, want still 1", got)
	}
	users, err := e.db.UsersWithPendingDerivedRecompute(e.ctx, JobTypeStreamRecompute)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		if u == e.user {
			t.Fatal("the user is still pending a job after the sweep")
		}
	}
}

// The run of a job leaves out the rows that failed in it.
func TestClaimDerivedRecompute_Skip(t *testing.T) {
	e := newVTEnv(t)
	a, b := e.activity(vtAct{}), e.activity(vtAct{})
	drqEnqueue(e, a, false)
	drqEnqueue(e, b, false)
	items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, []string{a})
	if err != nil || len(items) != 1 || items[0].ActivityID != b {
		t.Fatalf("claim skipping %s = %v, %v; want only %s", a, drqIDs(items), err, b)
	}
}

// FinishDerivedRecompute reports the drop of a row at its last attempt.
func TestFinishDerivedRecompute_ReportsDrop(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{})
	drqEnqueue(e, id, false)
	for attempt := 1; attempt <= derivedRecomputeMaxAttempts; attempt++ {
		items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 1, nil)
		if err != nil || len(items) != 1 {
			t.Fatalf("attempt %d: claim %v, %v", attempt, drqIDs(items), err)
		}
		dropped, err := e.db.FinishDerivedRecompute(e.ctx, items[0], "fails")
		if err != nil {
			t.Fatal(err)
		}
		if want := attempt == derivedRecomputeMaxAttempts; dropped != want {
			t.Fatalf("attempt %d: dropped %v, want %v", attempt, dropped, want)
		}
	}
	if _, ok := drqLoad(e, id); ok {
		t.Fatal("row kept after the last attempt")
	}
}
