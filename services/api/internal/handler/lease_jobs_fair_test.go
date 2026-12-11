package handler

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Bounded short-job runs, panics and dying workers (fixtures of
// lease_jobs_test.go, stream_recompute_test.go and value_transitions_test.go).

func setLeaseShortRunItems(t *testing.T, n int) {
	t.Helper()
	prev := leaseShortRunItems
	leaseShortRunItems = n
	t.Cleanup(func() { leaseShortRunItems = prev })
}

// driveLeaseRunner claims after every wake-up of r until the test ends (the
// runner loop without its tick and account-wide sweeps, which would touch
// other users' rows in the shared database).
func driveLeaseRunner(t *testing.T, r *leaseJobRunner) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.kick:
				r.claimAll(ctx)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// A user's stream_recompute queue that is refilled while it runs does not
// keep the short-job slot: one run ends after its budget and yields, and
// another user's value_transition that waits meanwhile is claimed before
// the refilled queue continues — within one run budget of the running
// job's steps. One slot is held by a long job throughout, as in a single
// process with two slots during a value re-check.
func TestLeaseJobRunner_RefilledShortQueueYieldsToAnotherUser(t *testing.T) {
	const budget = 3
	setLeaseShortRunItems(t, budget)
	e := newRVTEnv(t)
	e.srCleanupJobs()
	other := insertTestUser(t, e.pool)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, other)
	})

	r := newLeaseJobRunner(e.h)
	users := []string{e.userID, other}
	r.claim = func(ctx context.Context, workerID string, types []string, ttl time.Duration) (*database.LeaseJob, error) {
		return e.h.DB.ClaimUsersLeaseJob(ctx, workerID, users, types, ttl)
	}
	releaseLong := make(chan struct{})
	var releaseOnce atomic.Bool
	release := func() {
		if releaseOnce.CompareAndSwap(false, true) {
			close(releaseLong)
		}
	}
	t.Cleanup(release)
	var steps, insertedAt, claimedAt atomic.Int64
	insertedAt.Store(-1)
	claimedAt.Store(-1)
	otherClaimed := make(chan struct{})
	r.handlers = map[string]leaseJobRunFunc{
		database.JobTypeValueCheck: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, _ time.Duration) error {
			select {
			case <-releaseLong:
			case <-ctx.Done():
				return ctx.Err()
			}
			return h.DB.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{})
		},
		database.JobTypeStreamRecompute: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
			return h.runStreamRecomputeJob(ctx, job, workerID, ttl)
		},
		database.JobTypeValueTransition: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, _ time.Duration) error {
			claimedAt.Store(steps.Load())
			close(otherClaimed)
			return h.DB.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{})
		},
	}

	// The long job holds one slot.
	ljInsert(t, e.h, e.userID, database.JobTypeValueCheck)
	r.claimAll(t.Context())
	if got := r.long.Load(); got != 1 {
		t.Fatalf("long jobs %d, want 1", got)
	}

	var refill atomic.Bool
	refill.Store(true)
	srSetHook(t, func(stage, activityID string) error {
		if stage != "step" {
			return nil
		}
		n := steps.Add(1)
		if refill.Load() {
			// Queued again while it runs: the row stays for a later run.
			if _, err := e.pool.Exec(context.Background(),
				`UPDATE activity_derived_recompute_queue SET requested_at = clock_timestamp() WHERE activity_id = $1`, activityID); err != nil {
				t.Errorf("refill: %v", err)
			}
		}
		if n == 2 {
			if _, ok, err := e.h.DB.InsertLeaseJob(context.Background(), other, database.JobTypeValueTransition, []byte(`{}`)); err != nil || !ok {
				t.Errorf("insert the other user's job: %v %v", ok, err)
			}
			insertedAt.Store(n)
			r.wake()
		}
		return nil
	})
	e.srBare(3, false)
	driveLeaseRunner(t, r)
	r.wake()

	select {
	case <-otherClaimed:
	case <-time.After(60 * time.Second):
		t.Fatalf("the other user's job was not claimed (%d steps of the refilled queue ran)", steps.Load())
	}
	if waited := claimedAt.Load() - insertedAt.Load(); insertedAt.Load() < 0 || waited > budget {
		t.Fatalf("the other user's job waited %d steps of the refilled queue, want at most %d", waited, budget)
	}

	// Without refills the queue drains and its job completes.
	refill.Store(false)
	r.wake()
	deadline := time.Now().Add(60 * time.Second)
	for e.srRunningJobs() != 0 || e.srQueued() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("queue not drained: %d rows, %d running jobs", e.srQueued(), e.srRunningJobs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	release()
	for deadline := time.Now().Add(10 * time.Second); len(r.slots) > 0; {
		if time.Now().After(deadline) {
			t.Fatal("slots not freed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A worker that panics outside an item fails its job silently (a short
// job's rows stay for the sweep) and frees its slot; the process lives on.
func TestLeaseJobRunner_PanickingWorkerFailsItsJob(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	r := newLeaseJobRunner(e.h)
	r.claim = func(ctx context.Context, workerID string, types []string, ttl time.Duration) (*database.LeaseJob, error) {
		return e.h.DB.ClaimUserLeaseJob(ctx, workerID, e.userID, types, ttl)
	}
	r.handlers = map[string]leaseJobRunFunc{
		database.JobTypeValueTransition: func(context.Context, *Handler, *database.LeaseJob, string, time.Duration) error {
			panic("synthetic worker panic")
		},
	}
	id := ljInsert(t, e.h, e.userID, database.JobTypeValueTransition)
	r.claimAll(t.Context())
	for deadline := time.Now().Add(10 * time.Second); len(r.slots) > 0; {
		if time.Now().After(deadline) {
			t.Fatal("slot of the panicked job not freed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var status, errText string
	if err := e.pool.QueryRow(e.ctx, `SELECT status, COALESCE(error, '') FROM background_jobs WHERE id = $1`, id).Scan(&status, &errText); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || !strings.Contains(errText, "synthetic worker panic") {
		t.Fatalf("job %s %q, want failed with the panic", status, errText)
	}
	if n := e.vtrCount(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID); n != 0 {
		t.Fatalf("%d notifications for a failed short job", n)
	}
}

// A panic in one activity's recompute counts as a failed attempt of its
// row; the other rows are recomputed.
func TestStreamRecompute_PanicInActivityCountsAsFailure(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	ids := e.srBare(2, false)
	srSetHook(t, func(stage, activityID string) error {
		if stage == "step" && activityID == ids[0] {
			panic("synthetic step panic")
		}
		return nil
	})
	jobID := e.srRun()
	if status, failed, processed := e.srJob(jobID); status != "completed" || failed != 1 || processed != 2 {
		t.Fatalf("job %s failed %d processed %d, want completed 1 2", status, failed, processed)
	}
	var attempts int
	var lastError string
	if err := e.pool.QueryRow(e.ctx, `SELECT attempts, last_error FROM activity_derived_recompute_queue WHERE activity_id = $1`, ids[0]).
		Scan(&attempts, &lastError); err != nil || attempts != 1 || !strings.Contains(lastError, "synthetic step panic") {
		t.Fatalf("row of the panicked activity: attempts %d error %q (%v)", attempts, lastError, err)
	}
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1`, ids[1]); n != 0 {
		t.Fatal("row of the other activity kept")
	}
}

// When the workers' process died on one queue row repeatedly, the next run
// drops that row without running it and recomputes the rest; the job ends
// failed with a notification (a single change had queued the row).
func TestStreamRecompute_DropsTheRowTheProcessDiedOn(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	ids := e.srBare(2, false)
	calls := &srCalls{n: map[string]int{}}
	srSetHook(t, func(stage, activityID string) error {
		if stage == "step" {
			calls.add(activityID)
		}
		return nil
	})
	// Three runs died on ids[0] (each claim counted, none gave the job back).
	worker := "test-worker/" + uuid.NewString()
	job := e.srClaim(worker)
	e.exec(`UPDATE background_jobs SET lease_claims = $2, lease_item = $3, locked_by = NULL, lease_until = NULL WHERE id = $1`,
		job.ID, database.LeaseJobMaxCrashes, ids[0])
	notes := e.srNotifications()
	jobID := e.srRun()
	if calls.get(ids[0]) != 0 || calls.get(ids[1]) != 1 {
		t.Fatalf("steps %v, want only the other row", calls.n)
	}
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d rows left", n)
	}
	status, _, processed := e.srJob(jobID)
	if status != "failed" || processed != 2 {
		t.Fatalf("job %s processed %d, want failed 2", status, processed)
	}
	if n := e.srNotifications(); n != notes+1 {
		t.Fatalf("notifications %d, want %d", n, notes+1)
	}
}

// When the workers' process died on one transition repeatedly, the next
// run marks it failed without running it.
func TestValueTransitionJob_FailsTheTransitionTheProcessDiedOn(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	var calls atomic.Int32
	vtrSetTarget(t, valuecheck.MetricDistance, valuecheck.SourceGPS, func(context.Context, *Handler, database.ValueTransition) database.TransitionResult {
		calls.Add(1)
		return database.TransitionResult{}
	})
	bad := e.vtrRequest(valuecheck.MetricDistance, valuecheck.SourceGPS)
	good := e.vtrRequest(valuecheck.MetricDistance, valuecheck.SourceGPS)
	worker := "test-worker/" + uuid.NewString()
	job := e.vtrClaim(worker, vtrTTL)
	e.exec(`UPDATE background_jobs SET lease_claims = $2, lease_item = $3, locked_by = NULL, lease_until = NULL WHERE id = $1`,
		job.ID, database.LeaseJobMaxCrashes, bad+"/"+string(valuecheck.MetricDistance))
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("target ran %d times, want 1 (only the other transition)", calls.Load())
	}
	st, ok := e.vtrState(bad, valuecheck.MetricDistance)
	if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != database.ValueTransitionFailedTransient {
		t.Fatalf("state %+v (exists %v), want failed", st, ok)
	}
	if _, ok := e.vtrState(good, valuecheck.MetricDistance); ok {
		t.Fatal("the other transition kept its row")
	}
	if status, processed, failed := e.vtrJob(jobID); status != "failed" || processed != 2 || failed != 1 {
		t.Fatalf("job %s processed %d failed %d, want failed 2/1", status, processed, failed)
	}
}

// A panic in one transition counts as a transient failure of that row.
func TestValueTransitionJob_PanicInTransitionIsTransient(t *testing.T) {
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	vtrSetTarget(t, valuecheck.MetricDistance, valuecheck.SourceGPS, func(context.Context, *Handler, database.ValueTransition) database.TransitionResult {
		panic("synthetic transition panic")
	})
	id := e.vtrRequest(valuecheck.MetricDistance, valuecheck.SourceGPS)
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	st, ok := e.vtrState(id, valuecheck.MetricDistance)
	if !ok || st.State != database.ValueTransitionPending {
		t.Fatalf("state %+v (exists %v), want pending for a retry", st, ok)
	}
	var attempts int
	if err := e.pool.QueryRow(e.ctx, `SELECT attempts FROM activity_value_transitions WHERE activity_id = $1`, id).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("attempts %d (%v), want 1", attempts, err)
	}
	if status, _, _ := e.vtrJob(jobID); status != "completed" {
		t.Fatalf("job %s, want completed", status)
	}
}

// The runner's slots follow LEASE_JOB_CONCURRENCY, at least two and at
// most a quarter of the connection pool.
func TestLeaseJobConcurrency(t *testing.T) {
	for cfg, want := range map[int]int{0: 2, 1: 2, 2: 2, 5: 5} {
		h := &Handler{Config: &HandlerConfig{LeaseJobConcurrency: cfg}}
		if got, _, maxConns := h.leaseJobConcurrency(); got != want || maxConns != 0 {
			t.Errorf("LeaseJobConcurrency %d -> %d slots (pool %d), want %d without a pool", cfg, got, maxConns, want)
		}
	}
	if got, configured, _ := (&Handler{}).leaseJobConcurrency(); got != 2 || configured != 2 {
		t.Errorf("without config %d slots (configured %d), want 2 (2)", got, configured)
	}
	for _, c := range []struct {
		configured int
		maxConns   int32
		want       int
	}{
		{64, 40, 10},
		{10, 40, 10},
		{8, 40, 8},
		{64, 4, 2}, // never below the minimum
		{2, 4, 2},  // the minimum on a small pool: nothing lowered
		{64, 0, 64},
	} {
		if got := boundLeaseJobConcurrency(c.configured, c.maxConns); got != c.want {
			t.Errorf("bound(%d, MaxConns %d) = %d, want %d", c.configured, c.maxConns, got, c.want)
		}
	}
	r64 := newLeaseJobRunner(&Handler{Config: &HandlerConfig{LeaseJobConcurrency: 64}, DB: &database.DB{Pool: syntheticPool(t, 40)}})
	if cap(r64.slots) != 10 || r64.maxLong != 9 {
		t.Errorf("runner with 64 configured on 40 conns: slots %d max long %d, want 10 9", cap(r64.slots), r64.maxLong)
	}
	r := newLeaseJobRunner(&Handler{Config: &HandlerConfig{LeaseJobConcurrency: 4}, DB: &database.DB{}})
	if cap(r.slots) != 4 || r.maxLong != 3 {
		t.Errorf("runner slots %d max long %d, want 4 3", cap(r.slots), r.maxLong)
	}
}

// syntheticPool is a pool of maxConns connections that never connects.
func syntheticPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	pcfg, err := pgxpool.ParseConfig("postgres://synthetic@127.0.0.1:1/synthetic")
	if err != nil {
		t.Fatal(err)
	}
	pcfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), pcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// A runner starts on a pool too small for its slots with or without
// HandlerConfig (handler tests leave it nil), and warns only when the pool
// lowers the configured value: the minimum of two slots on a pool of four
// connections is not lowered.
func TestNewLeaseJobRunner_SmallPool(t *testing.T) {
	logs := &capturedLogs{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const warning = "LEASE_JOB_CONCURRENCY exceeds what the database pool can serve"

	for _, h := range []*Handler{
		{DB: &database.DB{Pool: syntheticPool(t, 4)}},
		{Config: &HandlerConfig{}, DB: &database.DB{Pool: syntheticPool(t, 4)}},
		{Config: &HandlerConfig{LeaseJobConcurrency: 2}, DB: &database.DB{Pool: syntheticPool(t, 4)}},
	} {
		if r := newLeaseJobRunner(h); cap(r.slots) != 2 || r.maxLong != 1 {
			t.Errorf("runner on 4 conns (config %+v): slots %d max long %d, want 2 1", h.Config, cap(r.slots), r.maxLong)
		}
	}
	if logs.contains(warning) {
		t.Errorf("warned although nothing was lowered: %v", logs.lines)
	}

	r := newLeaseJobRunner(&Handler{Config: &HandlerConfig{LeaseJobConcurrency: 8}, DB: &database.DB{Pool: syntheticPool(t, 12)}})
	if cap(r.slots) != 3 || r.maxLong != 2 {
		t.Errorf("runner with 8 configured on 12 conns: slots %d max long %d, want 3 2", cap(r.slots), r.maxLong)
	}
	if !logs.contains(warning, "configured=8", "effective=3", "pool_max_conns=12") {
		t.Errorf("no warning with the lowered value: %v", logs.lines)
	}
}
