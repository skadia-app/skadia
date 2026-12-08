package handler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// value_transition job tests on bare synthetic activities with test
// targets.

const vtrTTL = time.Minute

// vtrSetTarget installs a worker target for the test (nil: none) and
// restores the previous one when the test ends.
func vtrSetTarget(t *testing.T, m valuecheck.Metric, target valuecheck.Source, fn valueTransitionTarget) {
	t.Helper()
	k := transitionKey{metric: m, target: target}
	prev, had := valueTransitionTargets[k]
	if fn == nil {
		delete(valueTransitionTargets, k)
	} else {
		valueTransitionTargets[k] = fn
	}
	t.Cleanup(func() {
		if had {
			valueTransitionTargets[k] = prev
		} else {
			delete(valueTransitionTargets, k)
		}
	})
}

func (e *rvtEnv) vtrCleanupJobs() {
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, e.userID)
	})
}

func (e *rvtEnv) vtrCount(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (e *rvtEnv) vtrRunningJobs() int {
	return e.vtrCount(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2 AND status = 'running'`,
		e.userID, database.JobTypeValueTransition)
}

// vtrRequest inserts a bare activity, requests the transition and inserts
// the user's job; it returns the activity id.
func (e *rvtEnv) vtrRequest(m valuecheck.Metric, target valuecheck.Source) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', $3)`,
		id, e.userID, rvtStart)
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := database.EnqueueValueTransitionTx(e.ctx, tx, id, e.userID, m, target); err != nil {
		_ = tx.Rollback(e.ctx)
		e.t.Fatalf("enqueue: %v", err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.h.DB.InsertValueTransitionJob(e.ctx, e.userID); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *rvtEnv) vtrClaim(worker string, ttl time.Duration) *database.LeaseJob {
	e.t.Helper()
	j, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeValueTransition}, ttl)
	if err != nil {
		e.t.Fatalf("claim: %v", err)
	}
	return j
}

// vtrRun claims the user's job and runs it; it returns the job id and the
// run's error.
func (e *rvtEnv) vtrRun(ttl time.Duration) (string, error) {
	e.t.Helper()
	worker := "test-worker/" + uuid.NewString()
	job := e.vtrClaim(worker, ttl)
	if job == nil {
		e.t.Fatal("no value_transition job to claim")
	}
	return job.ID, e.h.runValueTransitionJob(e.ctx, job, worker, ttl)
}

func (e *rvtEnv) vtrJob(id string) (status string, processed, failed int) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `
		SELECT status, COALESCE((metadata->'value_transition'->>'processed')::int, 0),
		       COALESCE((metadata->'value_transition'->>'failed')::int, 0)
		FROM background_jobs WHERE id = $1`, id).Scan(&status, &processed, &failed); err != nil {
		e.t.Fatalf("load job: %v", err)
	}
	return status, processed, failed
}

func (e *rvtEnv) vtrState(id string, m valuecheck.Metric) (database.ValueTransitionState, bool) {
	e.t.Helper()
	states, err := database.ValueTransitionStates(e.ctx, e.pool, id)
	if err != nil {
		e.t.Fatal(err)
	}
	st, ok := states[m]
	return st, ok
}

// A transition without a target fails permanently: the row stays failed,
// the job ends failed with a notification and no new job starts.
func TestValueTransitionJob_UnsupportedTarget(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	vtrSetTarget(t, valuecheck.MetricElevation, valuecheck.SourceDEM, nil)
	id := e.vtrRequest(valuecheck.MetricElevation, valuecheck.SourceDEM)

	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != valueTransitionCodeUnsupported {
		t.Fatalf("state %+v (exists %v), want failed unsupported", st, ok)
	}
	if status, processed, failed := e.vtrJob(jobID); status != "failed" || processed != 1 || failed != 1 {
		t.Fatalf("job %s processed %d failed %d, want failed 1/1", status, processed, failed)
	}
	if n := e.vtrCount(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID); n != 1 {
		t.Fatalf("notifications = %d, want 1", n)
	}
	if n := e.vtrRunningJobs(); n != 0 {
		t.Fatalf("running jobs after a failed row = %d, want 0", n)
	}
}

// Successes delete their rows silently; a transient failure is retried by
// the next run (the job re-inserts itself) until the attempt limit.
func TestValueTransitionJob_SuccessAndTransientRetry(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	var okCalls, failCalls atomic.Int32
	vtrSetTarget(t, valuecheck.MetricDistance, valuecheck.SourceGPS, func(context.Context, *Handler, database.ValueTransition) database.TransitionResult {
		okCalls.Add(1)
		return database.TransitionResult{}
	})
	vtrSetTarget(t, valuecheck.MetricElevation, valuecheck.SourceRecording, func(context.Context, *Handler, database.ValueTransition) database.TransitionResult {
		failCalls.Add(1)
		return database.TransitionResult{Err: errors.New("synthetic transient failure")}
	})
	vtrSetTarget(t, valuecheck.MetricDistance, "", func(context.Context, *Handler, database.ValueTransition) database.TransitionResult {
		return database.TransitionResult{Err: database.ErrValueTransitionSuperseded}
	})
	okID := e.vtrRequest(valuecheck.MetricDistance, valuecheck.SourceGPS)
	failID := e.vtrRequest(valuecheck.MetricElevation, valuecheck.SourceRecording)
	supID := e.vtrRequest(valuecheck.MetricDistance, "")

	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if okCalls.Load() != 1 || failCalls.Load() != 1 {
		t.Fatalf("calls ok %d fail %d, want 1 each (a failed row waits for the next run)", okCalls.Load(), failCalls.Load())
	}
	if _, ok := e.vtrState(okID, valuecheck.MetricDistance); ok {
		t.Fatal("successful transition kept its row")
	}
	if _, ok := e.vtrState(supID, valuecheck.MetricDistance); ok {
		t.Fatal("superseded transition kept the claimed row")
	}
	if st, ok := e.vtrState(failID, valuecheck.MetricElevation); !ok || st.State != database.ValueTransitionPending {
		t.Fatalf("transient failure state %+v (exists %v), want pending", st, ok)
	}
	if status, processed, failed := e.vtrJob(jobID); status != "completed" || processed != 3 || failed != 0 {
		t.Fatalf("job %s processed %d failed %d, want completed 3/0", status, processed, failed)
	}
	if n := e.vtrCount(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID); n != 0 {
		t.Fatalf("notifications after a successful run = %d, want 0", n)
	}
	if n := e.vtrRunningJobs(); n != 1 {
		t.Fatalf("running jobs after a run with a pending row = %d, want 1 (re-inserted)", n)
	}

	var last string
	for range 2 {
		if last, err = e.vtrRun(vtrTTL); err != nil {
			t.Fatalf("retry run: %v", err)
		}
	}
	if failCalls.Load() != 3 {
		t.Fatalf("failing target ran %d times, want 3", failCalls.Load())
	}
	st, ok := e.vtrState(failID, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != database.ValueTransitionFailedTransient {
		t.Fatalf("state after the last attempt %+v (exists %v)", st, ok)
	}
	if status, _, failed := e.vtrJob(last); status != "failed" || failed != 1 {
		t.Fatalf("last job %s failed %d, want failed 1", status, failed)
	}
	if n := e.vtrRunningJobs(); n != 0 {
		t.Fatalf("running jobs after the row failed = %d, want 0", n)
	}
}

// The lease is renewed while one item runs longer than its TTL: a second
// worker cannot claim the job meanwhile.
func TestValueTransitionJob_RenewsLeaseWhileItemRuns(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	const ttl = 3 * time.Second
	var otherClaimed atomic.Bool
	var claimErr atomic.Value
	vtrSetTarget(t, valuecheck.MetricElevation, valuecheck.SourceDEM, func(ctx context.Context, h *Handler, _ database.ValueTransition) database.TransitionResult {
		// Past the TTL: without renewal the lease has expired here.
		select {
		case <-ctx.Done():
			return database.TransitionResult{Err: ctx.Err()}
		case <-time.After(ttl + 500*time.Millisecond):
		}
		j, err := h.DB.ClaimUserLeaseJob(context.Background(), "other-worker/"+uuid.NewString(), e.userID, []string{database.JobTypeValueTransition}, ttl)
		if err != nil {
			claimErr.Store(err)
		}
		otherClaimed.Store(j != nil)
		select {
		case <-ctx.Done():
			return database.TransitionResult{Err: ctx.Err()}
		case <-time.After(time.Second):
		}
		return database.TransitionResult{}
	})
	id := e.vtrRequest(valuecheck.MetricElevation, valuecheck.SourceDEM)

	jobID, err := e.vtrRun(ttl)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if v := claimErr.Load(); v != nil {
		t.Fatalf("second claim: %v", v)
	}
	if otherClaimed.Load() {
		t.Fatal("a second worker claimed the job while an item ran")
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		t.Fatal("finished transition kept its row")
	}
	if status, processed, _ := e.vtrJob(jobID); status != "completed" || processed != 1 {
		t.Fatalf("job %s processed %d, want completed 1", status, processed)
	}
}

// A lost lease cancels the running item and stops the job; the row stays
// pending for the worker that took the job over.
func TestValueTransitionJob_LeaseLostCancelsItem(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	const ttl = 3 * time.Second
	var cancelled atomic.Bool
	vtrSetTarget(t, valuecheck.MetricElevation, valuecheck.SourceDEM, func(ctx context.Context, h *Handler, _ database.ValueTransition) database.TransitionResult {
		// Another worker takes the job over.
		if _, err := h.DB.Pool.Exec(context.Background(),
			`UPDATE background_jobs SET locked_by = 'other-worker' WHERE user_id = $1 AND job_type = $2 AND status = 'running'`,
			e.userID, database.JobTypeValueTransition); err != nil {
			return database.TransitionResult{Err: err}
		}
		select {
		case <-ctx.Done():
			cancelled.Store(true)
			return database.TransitionResult{Err: ctx.Err()}
		case <-time.After(10 * time.Second):
			return database.TransitionResult{}
		}
	})
	id := e.vtrRequest(valuecheck.MetricElevation, valuecheck.SourceDEM)

	_, err := e.vtrRun(ttl)
	if !errors.Is(err, database.ErrLeaseLost) {
		t.Fatalf("run = %v, want ErrLeaseLost", err)
	}
	if !cancelled.Load() {
		t.Fatal("the item's context was not cancelled")
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionPending {
		t.Fatalf("state %+v (exists %v), want pending", st, ok)
	}
	if n := e.vtrCount(`SELECT attempts FROM activity_value_transitions WHERE activity_id = $1`, id); n != 0 {
		t.Fatalf("attempts = %d after a lost lease, want 0", n)
	}
}

// A job of another user's params fails without touching rows.
func TestValueTransitionJob_ParamsUserMismatch(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	id := e.vtrRequest(valuecheck.MetricElevation, valuecheck.SourceDEM)
	e.exec(`UPDATE background_jobs SET run_params = jsonb_build_object('user_id', $2::text)
		WHERE user_id = $1 AND job_type = $3 AND status = 'running'`, e.userID, uuid.NewString(), database.JobTypeValueTransition)
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if status, processed, _ := e.vtrJob(jobID); status != "failed" || processed != 0 {
		t.Fatalf("job %s processed %d, want failed 0", status, processed)
	}
	if st, ok := e.vtrState(id, valuecheck.MetricElevation); !ok || st.State != database.ValueTransitionPending {
		t.Fatalf("state %+v (exists %v), want pending", st, ok)
	}
}
