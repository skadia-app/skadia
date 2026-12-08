package database

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// A pending split in one step keeps its elevation transition row until it is
// done or failed: no elevation request replaces or cancels it, with or
// without the stream lock. Synthetic activities of the vtEnv fixture.

// vqSplit requests a split in one step in its own transaction.
func vqSplit(e *vtEnv, id string, at time.Time) (ValueTransitionSplit, error) {
	e.t.Helper()
	split := ValueTransitionSplit{At: at, NewActivityID: uuid.NewString()}
	err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error {
		return EnqueueSplitTransitionTx(e.ctx, tx, id, e.user, split)
	})
	return split, err
}

func vqTry(e *vtEnv, fn func(tx pgx.Tx) error) error {
	e.t.Helper()
	return pgx.BeginFunc(e.ctx, e.pool, fn)
}

// vqSplitUnchanged fails unless the elevation row is still the pending split
// with its first requested_at.
func vqSplitUnchanged(e *vtEnv, id string, want ValueTransitionSplit, requestedAt time.Time) {
	e.t.Helper()
	ps, err := PendingSplitTransition(e.ctx, e.pool, id)
	if err != nil || ps == nil || ps.NewActivityID != want.NewActivityID || !ps.At.Equal(want.At) {
		e.t.Fatalf("pending split %+v, %v; want %+v", ps, err, want)
	}
	row, ok := vqLoad(e, id, valuecheck.MetricElevation)
	if !ok || !row.requestedAt.Equal(requestedAt) || row.target == nil || *row.target != "dem" || row.failedCode != nil {
		e.t.Fatalf("elevation row %+v (exists %t), want the untouched split request", row, ok)
	}
}

// Every elevation write path refuses with ErrValueSplitInProgress and leaves the
// split row as it was; distance has its own row and is not affected. Once
// the split failed, a new request replaces it.
func TestValueTransition_PendingSplitKept(t *testing.T) {
	e := newVTEnv(t)
	vqCleanupJobs(e)
	id := e.activity(vtAct{})
	at := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)

	split, err := vqSplit(e, id, at)
	if err != nil {
		t.Fatalf("split enqueue: %v", err)
	}
	first, _ := vqLoad(e, id, valuecheck.MetricElevation)

	time.Sleep(2 * time.Millisecond)
	for _, target := range []valuecheck.Source{valuecheck.SourceDEM, valuecheck.SourceFile, valuecheck.SourceRecording, ""} {
		if err := vqTry(e, func(tx pgx.Tx) error {
			return EnqueueValueTransitionTx(e.ctx, tx, id, e.user, valuecheck.MetricElevation, target)
		}); !errors.Is(err, ErrValueSplitInProgress) {
			t.Fatalf("enqueue elevation %q: %v, want ErrValueSplitInProgress", target, err)
		}
	}
	if err := vqTry(e, func(tx pgx.Tx) error {
		return CancelValueTransitionTx(e.ctx, tx, id, valuecheck.MetricElevation)
	}); !errors.Is(err, ErrValueSplitInProgress) {
		t.Fatalf("cancel elevation: %v, want ErrValueSplitInProgress", err)
	}
	// The error carries the pending split.
	for name, fn := range map[string]func(tx pgx.Tx) error{
		"enqueue": func(tx pgx.Tx) error {
			return EnqueueValueTransitionTx(e.ctx, tx, id, e.user, valuecheck.MetricElevation, valuecheck.SourceFile)
		},
		"cancel": func(tx pgx.Tx) error { return CancelValueTransitionTx(e.ctx, tx, id, valuecheck.MetricElevation) },
	} {
		var sip *SplitInProgressError
		if err := vqTry(e, fn); !errors.As(err, &sip) || sip.Split.NewActivityID != split.NewActivityID || !sip.Split.At.Equal(at) {
			t.Fatalf("%s: %v, want SplitInProgressError with the pending split", name, err)
		}
	}
	if _, err := vqSplit(e, id, at.Add(time.Minute)); !errors.Is(err, ErrValueSplitInProgress) {
		t.Fatalf("second split: %v, want ErrValueSplitInProgress", err)
	}
	if _, err := vqSplit(e, id, at); !errors.Is(err, ErrValueSplitInProgress) {
		t.Fatalf("same split again: %v, want ErrValueSplitInProgress (the handler answers a retry without enqueueing)", err)
	}
	for _, ud := range []UserDecision{
		{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM},
		{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile},
		{Metric: valuecheck.MetricElevation, Clear: true},
		{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile, IfVersion: new(99)},
	} {
		if _, err := e.db.RequestActivityValueDecision(e.ctx, id, e.user, ud, ValueRequestOptions{}); !errors.Is(err, ErrValueSplitInProgress) {
			t.Fatalf("request %+v: %v, want ErrValueSplitInProgress", ud, err)
		}
	}
	if _, err := e.db.SetActivityValueDecision(e.ctx, id, UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile}); !errors.Is(err, ErrValueSplitInProgress) {
		t.Fatalf("set elevation decision: %v, want ErrValueSplitInProgress", err)
	}
	vqSplitUnchanged(e, id, split, first.requestedAt)

	// Distance: own row, unaffected.
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceGPS)
	vqCancel(e, id, valuecheck.MetricDistance)
	vqSplitUnchanged(e, id, split, first.requestedAt)

	// The read path marks the elevation state as the split's interim state.
	vc, err := e.db.GetActivityValueCheck(e.ctx, id)
	if err != nil || !vc.Elevation.SplitPending || vc.Distance.SplitPending || vc.Elevation.Transition == nil || vc.Elevation.Transition.Split == nil {
		t.Fatalf("value_check while pending: %+v, %v; want elevation split_pending", vc.Elevation.Transition, err)
	}

	// The split fails: no longer pending, no marker, a new request replaces it.
	items := vqClaim(e, 10, nil)
	if len(items) != 1 || items[0].Split == nil {
		t.Fatalf("claim = %v, want the split", vqKeys(items))
	}
	vqFinish(e, items[0], TransitionResult{FailedCode: "split_invalid", Permanent: true})
	if ps, err := PendingSplitTransition(e.ctx, e.pool, id); err != nil || ps != nil {
		t.Fatalf("pending split after failure = %+v, %v; want none", ps, err)
	}
	vc, err = e.db.GetActivityValueCheck(e.ctx, id)
	if err != nil || vc.Elevation.SplitPending || vc.Elevation.Transition == nil || vc.Elevation.Transition.Split == nil ||
		vc.Elevation.Transition.State != ValueTransitionFailed {
		t.Fatalf("value_check after failure: %+v, %v; want the failed split without split_pending", vc.Elevation.Transition, err)
	}
	vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceFile)
	states, err := ValueTransitionStates(e.ctx, e.pool, id)
	if st := states[valuecheck.MetricElevation]; err != nil || st.Split != nil || st.Target != valuecheck.SourceFile || st.State != ValueTransitionPending {
		t.Fatalf("after the failed split: %+v, %v; want the file request without split", st, err)
	}

	// Done: the worker deletes the row; the marker is gone with it.
	vqCancel(e, id, valuecheck.MetricElevation)
	if _, err := vqSplit(e, id, at); err != nil {
		t.Fatal(err)
	}
	items = vqClaim(e, 10, nil)
	vqFinish(e, items[0], TransitionResult{})
	vc, err = e.db.GetActivityValueCheck(e.ctx, id)
	if err != nil || vc.Elevation.SplitPending || vc.Elevation.Transition != nil {
		t.Fatalf("value_check after the split: %+v, %v; want no transition and no marker", vc.Elevation.Transition, err)
	}
}

// Concurrent elevation requests outside the stream lock never replace a
// pending split, also while the worker holds the split's row lock; and a
// split racing a plain request on a free row ends as the pending split
// either way (the plain request lost, or was replaced by the split).
func TestValueTransition_PendingSplitRace(t *testing.T) {
	e := newVTEnv(t)
	vqCleanupJobs(e)
	id := e.activity(vtAct{noStream: true})
	at := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	split, err := vqSplit(e, id, at)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := vqLoad(e, id, valuecheck.MetricElevation)
	item := vqClaim(e, 10, nil)[0]

	// The worker holds the row lock (LockValueTransitionTx) while the
	// requests arrive; they wait for it and then still find the split.
	// Worker and requests get a pool of their own with a connection each,
	// and the wait is polled on e.pool, so neither waits for a connection
	// whatever the default pool size; ctx bounds every wait. On a failure
	// the deferred rollback and cancel end the requests before wg.Wait.
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	defer cancel()
	pcfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	pcfg.MaxConns = n + 1
	lockPool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lockPool.Close)
	worker, err := lockPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = worker.Rollback(e.ctx) }()
	if err := LockValueTransitionTx(ctx, worker, item); err != nil {
		t.Fatalf("worker lock: %v", err)
	}
	for i := range n {
		wg.Go(func() {
			errs[i] = pgx.BeginFunc(ctx, lockPool, func(tx pgx.Tx) error {
				if i%2 == 0 {
					return EnqueueValueTransitionTx(ctx, tx, id, e.user, valuecheck.MetricElevation, valuecheck.SourceFile)
				}
				return CancelValueTransitionTx(ctx, tx, id, valuecheck.MetricElevation)
			})
		})
	}
	// Commit only once every request waits on the row lock, so the
	// assertions below cover the lock-wait path.
	for waiting := 0; waiting < n; {
		if err := e.pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid()
			  AND wait_event_type = 'Lock' AND query ILIKE '%activity_value_transitions%'`).Scan(&waiting); err != nil {
			t.Fatalf("count waiting requests (%d of %d waited on the worker's row lock): %v", waiting, n, err)
		}
		if waiting < n {
			select {
			case <-ctx.Done():
				t.Fatalf("%d of %d requests wait on the worker's row lock: %v", waiting, n, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	if err := worker.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, ErrValueSplitInProgress) {
			t.Fatalf("concurrent request %d: %v, want ErrValueSplitInProgress", i, err)
		}
	}
	vqSplitUnchanged(e, id, split, first.requestedAt)

	// Split and plain request on a free row at the same time.
	for round := range 5 {
		other := e.activity(vtAct{noStream: true})
		var splitErr, plainErr error
		var s ValueTransitionSplit
		var race sync.WaitGroup
		race.Go(func() { s, splitErr = vqSplit(e, other, at) })
		race.Go(func() {
			plainErr = vqTry(e, func(tx pgx.Tx) error {
				return EnqueueValueTransitionTx(e.ctx, tx, other, e.user, valuecheck.MetricElevation, valuecheck.SourceDEM)
			})
		})
		race.Wait()
		if splitErr != nil || (plainErr != nil && !errors.Is(plainErr, ErrValueSplitInProgress)) {
			t.Fatalf("round %d: split %v, plain %v", round, splitErr, plainErr)
		}
		ps, err := PendingSplitTransition(e.ctx, e.pool, other)
		if err != nil || ps == nil || ps.NewActivityID != s.NewActivityID {
			t.Fatalf("round %d: pending split %+v, %v; want the split", round, ps, err)
		}
	}
}
