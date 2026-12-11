package database

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Synthetic activities of the vtEnv fixture; no stream unless a test needs
// the totals path.

type vqRow struct {
	target                *string
	requestedAt           time.Time
	attempts              int
	failedCode, lastError *string
	failedRev             *int64
	failedTiles           *string
	failedPct             *float64
}

func vqLoad(e *vtEnv, id string, m valuecheck.Metric) (vqRow, bool) {
	e.t.Helper()
	var r vqRow
	err := e.pool.QueryRow(e.ctx, `
		SELECT target_source, requested_at, attempts, failed_code, last_error,
		       failed_streams_rev, failed_dem_tiles, failed_coverage_pct
		FROM activity_value_transitions WHERE activity_id = $1 AND metric = $2`, id, string(m)).
		Scan(&r.target, &r.requestedAt, &r.attempts, &r.failedCode, &r.lastError, &r.failedRev, &r.failedTiles, &r.failedPct)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false
	}
	if err != nil {
		e.t.Fatalf("load transition: %v", err)
	}
	return r, true
}

// vqEnqueue requests a transition in its own transaction.
func vqEnqueue(e *vtEnv, id string, m valuecheck.Metric, target valuecheck.Source) {
	e.t.Helper()
	if err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error {
		return EnqueueValueTransitionTx(e.ctx, tx, id, e.user, m, target)
	}); err != nil {
		e.t.Fatalf("enqueue %s %s: %v", m, target, err)
	}
}

func vqCancel(e *vtEnv, id string, m valuecheck.Metric) {
	e.t.Helper()
	if err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error {
		return CancelValueTransitionTx(e.ctx, tx, id, m)
	}); err != nil {
		e.t.Fatalf("cancel: %v", err)
	}
}

func vqClaim(e *vtEnv, limit int, skip []ValueTransitionKey) []ValueTransition {
	e.t.Helper()
	items, err := e.db.ClaimValueTransitions(e.ctx, e.user, limit, skip)
	if err != nil {
		e.t.Fatalf("claim: %v", err)
	}
	return items
}

func vqFinish(e *vtEnv, it ValueTransition, res TransitionResult) bool {
	e.t.Helper()
	failed, err := e.db.FinishValueTransition(e.ctx, it, res)
	if err != nil {
		e.t.Fatalf("finish: %v", err)
	}
	return failed
}

// vqLock runs LockValueTransitionTx in its own transaction.
func vqLock(e *vtEnv, it ValueTransition) error {
	e.t.Helper()
	return pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error {
		return LockValueTransitionTx(e.ctx, tx, it)
	})
}

func vqKeys(items []ValueTransition) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ActivityID + "/" + string(it.Metric)
	}
	return out
}

func vqCleanupJobs(e *vtEnv) {
	e.t.Cleanup(func() {
		_, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, e.user)
	})
}

// A re-request replaces the target, bumps requested_at and clears the
// failure; cancel removes the row.
func TestValueTransition_EnqueueReRequestCancel(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})

	vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceDEM)
	first, ok := vqLoad(e, id, valuecheck.MetricElevation)
	if !ok || first.target == nil || *first.target != "dem" || first.attempts != 0 || first.failedCode != nil {
		t.Fatalf("enqueued row %+v (exists %v)", first, ok)
	}

	items := vqClaim(e, 10, nil)
	if len(items) != 1 {
		t.Fatalf("claim = %v", vqKeys(items))
	}
	if !vqFinish(e, items[0], TransitionResult{FailedCode: "coverage_partial", Permanent: true, Err: errors.New("partial"),
		StreamsRev: new(int64(7)), DEMTiles: "fp-1", CoveragePct: new(42.5)}) {
		t.Fatal("permanent failure did not mark the row failed")
	}
	failed, _ := vqLoad(e, id, valuecheck.MetricElevation)
	if failed.failedCode == nil || *failed.failedCode != "coverage_partial" || failed.failedRev == nil || *failed.failedRev != 7 ||
		failed.failedTiles == nil || *failed.failedTiles != "fp-1" || failed.failedPct == nil || *failed.failedPct != 42.5 ||
		failed.lastError == nil || *failed.lastError != "partial" || failed.attempts != 1 {
		t.Fatalf("failed row %+v", failed)
	}

	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, id, valuecheck.MetricElevation, "")
	again, _ := vqLoad(e, id, valuecheck.MetricElevation)
	if again.target != nil || !again.requestedAt.After(first.requestedAt) || again.attempts != 0 ||
		again.failedCode != nil || again.lastError != nil || again.failedRev != nil || again.failedTiles != nil || again.failedPct != nil {
		t.Fatalf("re-requested row %+v, want clear target, newer requested_at, no failure", again)
	}

	vqCancel(e, id, valuecheck.MetricElevation)
	if _, ok := vqLoad(e, id, valuecheck.MetricElevation); ok {
		t.Fatal("row still exists after cancel")
	}
	// Cancelling a missing row is fine.
	vqCancel(e, id, valuecheck.MetricElevation)
}

// The Go check and the table CHECK both reject a target the metric cannot
// have.
func TestValueTransition_InvalidTargetRejected(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	for _, c := range []struct {
		m valuecheck.Metric
		s valuecheck.Source
	}{
		{valuecheck.MetricElevation, valuecheck.SourceGPS},
		{valuecheck.MetricDistance, valuecheck.SourceDEM},
		{valuecheck.MetricDistance, valuecheck.SourceRecording},
		{"speed", valuecheck.SourceFile},
	} {
		err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error {
			return EnqueueValueTransitionTx(e.ctx, tx, id, e.user, c.m, c.s)
		})
		if err == nil {
			t.Errorf("enqueue %s → %s accepted", c.m, c.s)
		}
	}
	// The table's CHECK, bypassing the Go check.
	_, err := e.pool.Exec(e.ctx, `
		INSERT INTO activity_value_transitions (activity_id, user_id, metric, target_source)
		VALUES ($1, $2, 'elevation', 'gps')`, id, e.user)
	if err == nil {
		t.Fatal("CHECK accepted elevation → gps")
	}
}

// Claims run oldest request first, skip failed and skipped rows, and
// respect the limit.
func TestValueTransition_ClaimOrderAndSkip(t *testing.T) {
	e := newVTEnv(t)
	a, b, c := e.activity(vtAct{noStream: true}), e.activity(vtAct{noStream: true}), e.activity(vtAct{noStream: true})
	vqEnqueue(e, b, valuecheck.MetricDistance, valuecheck.SourceGPS)
	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, a, valuecheck.MetricElevation, valuecheck.SourceDEM)
	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, a, valuecheck.MetricDistance, valuecheck.SourceFile)
	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, c, valuecheck.MetricElevation, valuecheck.SourceRecording)
	e.exec(`UPDATE activity_value_transitions SET failed_code = 'no_gps' WHERE activity_id = $1`, c)

	got := vqKeys(vqClaim(e, 10, nil))
	want := []string{b + "/distance", a + "/elevation", a + "/distance"}
	if !slices.Equal(got, want) {
		t.Fatalf("claim order %v, want %v", got, want)
	}
	if got := vqKeys(vqClaim(e, 1, nil)); !slices.Equal(got, want[:1]) {
		t.Fatalf("claim limit 1 = %v", got)
	}
	got = vqKeys(vqClaim(e, 10, []ValueTransitionKey{{ActivityID: b, Metric: valuecheck.MetricDistance}, {ActivityID: a, Metric: valuecheck.MetricElevation}}))
	if !slices.Equal(got, want[2:]) {
		t.Fatalf("claim with skip = %v, want %v", got, want[2:])
	}
	items := vqClaim(e, 1, nil)
	if items[0].UserID != e.user || items[0].Target != valuecheck.SourceGPS || items[0].Attempts != 0 {
		t.Fatalf("claimed item %+v", items[0])
	}
}

// Finish acts only on the claimed request; transient failures count up to
// the limit and then keep the row as failed, no longer claimable.
func TestValueTransition_FinishGuardAndAttempts(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceGPS)
	claimed := vqClaim(e, 1, nil)[0]

	// Re-requested during the run: neither success nor failure touches it.
	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceGPS)
	vqFinish(e, claimed, TransitionResult{})
	if _, ok := vqLoad(e, id, valuecheck.MetricDistance); !ok {
		t.Fatal("success of a stale claim deleted the re-requested row")
	}
	vqFinish(e, claimed, TransitionResult{Err: errors.New("boom")})
	if r, _ := vqLoad(e, id, valuecheck.MetricDistance); r.attempts != 0 || r.lastError != nil {
		t.Fatalf("failure of a stale claim counted: %+v", r)
	}

	for attempt := 1; attempt <= valueTransitionMaxAttempts; attempt++ {
		items := vqClaim(e, 1, nil)
		if len(items) != 1 || items[0].Attempts != attempt-1 {
			t.Fatalf("attempt %d: claim %+v", attempt, items)
		}
		failed := vqFinish(e, items[0], TransitionResult{Err: errors.New("transient")})
		if failed != (attempt == valueTransitionMaxAttempts) {
			t.Fatalf("attempt %d: failed = %v", attempt, failed)
		}
	}
	r, ok := vqLoad(e, id, valuecheck.MetricDistance)
	if !ok || r.failedCode == nil || *r.failedCode != ValueTransitionFailedTransient || r.attempts != valueTransitionMaxAttempts {
		t.Fatalf("row after the last attempt %+v (exists %v)", r, ok)
	}
	if items := vqClaim(e, 10, nil); len(items) != 0 {
		t.Fatalf("failed row claimable: %v", vqKeys(items))
	}
	n, err := e.db.CountPendingValueTransitions(e.ctx, e.user)
	if err != nil || n != 0 {
		t.Fatalf("pending = %d, %v; want 0", n, err)
	}

	// Success and superseded delete the claimed row.
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceFile)
	vqFinish(e, vqClaim(e, 1, nil)[0], TransitionResult{})
	if _, ok := vqLoad(e, id, valuecheck.MetricDistance); ok {
		t.Fatal("success kept the row")
	}
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceFile)
	vqFinish(e, vqClaim(e, 1, nil)[0], TransitionResult{Superseded: true, Err: ErrValueTransitionSuperseded})
	if _, ok := vqLoad(e, id, valuecheck.MetricDistance); ok {
		t.Fatal("superseded kept the claimed row")
	}
}

// The lock refuses a claim whose row is gone, failed, retargeted or
// re-requested.
func TestValueTransition_LockSuperseded(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	claim := func() ValueTransition {
		t.Helper()
		vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceDEM)
		return vqClaim(e, 1, nil)[0]
	}

	it := claim()
	if err := vqLock(e, it); err != nil {
		t.Fatalf("current claim: %v", err)
	}

	vqCancel(e, id, valuecheck.MetricElevation)
	if err := vqLock(e, it); !errors.Is(err, ErrValueTransitionSuperseded) {
		t.Fatalf("gone row: %v", err)
	}

	it = claim()
	e.exec(`UPDATE activity_value_transitions SET target_source = 'recording' WHERE activity_id = $1`, id)
	if err := vqLock(e, it); !errors.Is(err, ErrValueTransitionSuperseded) {
		t.Fatalf("changed target: %v", err)
	}

	it = claim()
	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceDEM)
	if err := vqLock(e, it); !errors.Is(err, ErrValueTransitionSuperseded) {
		t.Fatalf("newer requested_at: %v", err)
	}

	it = claim()
	e.exec(`UPDATE activity_value_transitions SET failed_code = 'no_gps' WHERE activity_id = $1`, id)
	if err := vqLock(e, it); !errors.Is(err, ErrValueTransitionSuperseded) {
		t.Fatalf("failed row: %v", err)
	}
}

// ApplyQueuedValueDecision applies the claimed decision; a superseded
// claim writes nothing.
func TestValueTransition_ApplyQueuedValueDecision(t *testing.T) {
	e := newVTEnv(t)
	vqCleanupJobs(e)
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{})

	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceGPS)
	stale := vqClaim(e, 1, nil)[0]
	time.Sleep(2 * time.Millisecond)
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceGPS)
	if _, err := e.db.ApplyQueuedValueDecision(e.ctx, stale, TotalsOptions{}); !errors.Is(err, ErrValueTransitionSuperseded) {
		t.Fatalf("stale claim: %v, want superseded", err)
	}
	if d := e.rows(id)[valuecheck.MetricDistance].Decision; d != nil && d.Origin == valuecheck.OriginUser {
		t.Fatalf("stale claim wrote a user decision %+v", d)
	}

	it := vqClaim(e, 1, nil)[0]
	if _, err := e.db.ApplyQueuedValueDecision(e.ctx, it, TotalsOptions{}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	d := e.rows(id)[valuecheck.MetricDistance].Decision
	if d == nil || d.Source != valuecheck.SourceGPS || d.Origin != valuecheck.OriginUser {
		t.Fatalf("decision after apply %+v, want user gps", d)
	}

	// A clear request removes the user's decision.
	vqEnqueue(e, id, valuecheck.MetricDistance, "")
	if _, err := e.db.ApplyQueuedValueDecision(e.ctx, vqClaim(e, 1, nil)[0], TotalsOptions{}); err != nil {
		t.Fatalf("apply clear: %v", err)
	}
	if d := e.rows(id)[valuecheck.MetricDistance].Decision; d != nil && d.Origin == valuecheck.OriginUser {
		t.Fatalf("decision after clear %+v, want no user decision", d)
	}
}

// The read path sees pending and failed transitions with their facts.
func TestValueTransition_States(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	vqEnqueue(e, id, valuecheck.MetricDistance, "")
	vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceDEM)
	for _, it := range vqClaim(e, 10, nil) {
		if it.Metric == valuecheck.MetricElevation {
			vqFinish(e, it, TransitionResult{FailedCode: "coverage_partial", Permanent: true,
				StreamsRev: new(int64(3)), DEMTiles: "fp", CoveragePct: new(80.0)})
		}
	}
	states, err := ValueTransitionStates(e.ctx, e.pool, id)
	if err != nil {
		t.Fatal(err)
	}
	dist, elev := states[valuecheck.MetricDistance], states[valuecheck.MetricElevation]
	if len(states) != 2 || dist.State != ValueTransitionPending || !dist.Clear || dist.Target != "" || dist.RequestedAt.IsZero() {
		t.Fatalf("distance state %+v (states %d)", dist, len(states))
	}
	if elev.State != ValueTransitionFailed || elev.Clear || elev.Target != valuecheck.SourceDEM || elev.FailedCode != "coverage_partial" ||
		elev.FailedStreamsRev == nil || *elev.FailedStreamsRev != 3 || elev.FailedDEMTiles != "fp" ||
		elev.FailedCoveragePct == nil || *elev.FailedCoveragePct != 80 {
		t.Fatalf("elevation state %+v", elev)
	}
	other := e.activity(vtAct{noStream: true})
	if s, err := ValueTransitionStates(e.ctx, e.pool, other); err != nil || len(s) != 0 {
		t.Fatalf("states without rows = %v, %v", s, err)
	}
}

// The sweep inserts one job per user with pending rows, a second sweep
// none; an insert while the job runs returns the running job's id.
func TestValueTransition_JobsSweepAndInsert(t *testing.T) {
	e := newVTEnv(t)
	vqCleanupJobs(e)
	running := func() int {
		t.Helper()
		var n int
		if err := e.pool.QueryRow(e.ctx, `
			SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2 AND status = 'running'`,
			e.user, JobTypeValueTransition).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A failed row alone needs no job.
	failedAct := e.activity(vtAct{noStream: true})
	vqEnqueue(e, failedAct, valuecheck.MetricElevation, valuecheck.SourceDEM)
	e.exec(`UPDATE activity_value_transitions SET failed_code = 'no_gps' WHERE activity_id = $1`, failedAct)
	if _, err := e.db.EnsureValueTransitionJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := running(); n != 0 {
		t.Fatalf("jobs for a failed row only = %d, want 0", n)
	}

	id := e.activity(vtAct{noStream: true})
	vqEnqueue(e, id, valuecheck.MetricDistance, valuecheck.SourceGPS)
	vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceDEM)
	n, err := e.db.EnsureValueTransitionJobs(e.ctx)
	if err != nil || n < 1 || running() != 1 {
		t.Fatalf("sweep = %d, %v; running %d; want the user's job", n, err, running())
	}
	if _, err := e.db.EnsureValueTransitionJobs(e.ctx); err != nil || running() != 1 {
		t.Fatalf("second sweep: %v; running %d, want still 1", err, running())
	}

	var jobID, params string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT id, run_params->>'user_id' FROM background_jobs
		WHERE user_id = $1 AND job_type = $2 AND status = 'running'`, e.user, JobTypeValueTransition).Scan(&jobID, &params); err != nil {
		t.Fatal(err)
	}
	if params != e.user {
		t.Fatalf("run_params user %q, want %q", params, e.user)
	}
	got, started, err := e.db.InsertValueTransitionJob(e.ctx, e.user)
	if err != nil || started || got != jobID {
		t.Fatalf("insert while running = %q, %v, %v; want %q, false", got, started, err, jobID)
	}

	e.exec(`UPDATE background_jobs SET status = 'completed' WHERE id = $1`, jobID)
	got, started, err = e.db.InsertValueTransitionJob(e.ctx, e.user)
	if err != nil || !started || got == "" || got == jobID {
		t.Fatalf("insert after completion = %q, %v, %v; want a new job", got, started, err)
	}
}

// Deleting the activity removes its transitions.
func TestValueTransition_CascadeOnActivityDelete(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	vqEnqueue(e, id, valuecheck.MetricElevation, valuecheck.SourceDEM)
	e.exec(`DELETE FROM activities WHERE id = $1`, id)
	if _, ok := vqLoad(e, id, valuecheck.MetricElevation); ok {
		t.Fatal("transition survived the activity delete")
	}
}
