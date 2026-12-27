package database

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The ApplyActivityTotals fixtures (newVTEnv, vtHike, vtReference) live in
// value_totals_test.go and value_totals_gen_test.go of this package.

// drqRow is the stored queue row of an activity.
type drqRow struct {
	RequestedAt time.Time
	Bulk        bool
	Attempts    int
	LastError   *string
}

func drqLoad(e *vtEnv, id string) (drqRow, bool) {
	e.t.Helper()
	var r drqRow
	err := e.pool.QueryRow(e.ctx, `
		SELECT requested_at, bulk, attempts, last_error
		FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).
		Scan(&r.RequestedAt, &r.Bulk, &r.Attempts, &r.LastError)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r, false
		}
		e.t.Fatalf("load queue row: %v", err)
	}
	return r, true
}

// drqEnqueue writes a queue row the way the totals write path does.
func drqEnqueue(e *vtEnv, id string, bulk bool) {
	e.t.Helper()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // committed below
	if err := enqueueDerivedRecomputeTx(e.ctx, tx, id, e.user, bulk); err != nil {
		e.t.Fatalf("enqueue: %v", err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		e.t.Fatalf("commit: %v", err)
	}
}

func TestEnqueueDerivedRecompute_MissingActivity(t *testing.T) {
	e := newVTEnv(t)
	err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error {
		return enqueueDerivedRecomputeTx(e.ctx, tx, uuid.NewString(), e.user, false)
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("enqueue of a missing activity: %v, want ErrNotFound", err)
	}
}

func drqIDs(items []DerivedRecomputeItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ActivityID
	}
	return out
}

func drqGPS() *UserDecision {
	return &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}
}

func TestApplyActivityTotals_EnqueuesDerivedRecompute(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})

	// The importer's call: the totals are established (an effective
	// change), the derived results follow from the caller.
	ch := e.apply(id, TotalsOptions{File: vtNotableDistance(ref), DerivedFollows: true})
	if !ch.EffectiveChanged || ch.RecomputeQueued {
		t.Fatalf("DerivedFollows: change %+v, want an effective change without queueing", ch)
	}
	if _, ok := drqLoad(e, id); ok {
		t.Fatal("DerivedFollows wrote a queue row")
	}

	// A decision change enqueues in the same transaction.
	ch = e.apply(id, TotalsOptions{UserDecision: drqGPS()})
	if !ch.EffectiveChanged || !ch.RecomputeQueued {
		t.Fatalf("decision change %+v, want queued", ch)
	}
	r, ok := drqLoad(e, id)
	if !ok {
		t.Fatal("no queue row after the decision change")
	}
	if r.Bulk || r.Attempts != 0 || r.LastError != nil {
		t.Fatalf("queue row %+v, want non-bulk, 0 attempts, no error", r)
	}
	if n, err := e.db.CountDerivedRecompute(e.ctx, e.user); err != nil || n != 1 {
		t.Fatalf("count = %d, %v; want 1", n, err)
	}

	// The same call again changes nothing: the row stays as it is.
	ch = e.apply(id, TotalsOptions{UserDecision: drqGPS()})
	if ch.EffectiveChanged || ch.RecomputeQueued {
		t.Fatalf("repeated decision %+v, want no change", ch)
	}
	if r2, _ := drqLoad(e, id); !r2.RequestedAt.Equal(r.RequestedAt) {
		t.Fatalf("requested_at moved from %v to %v without a change", r.RequestedAt, r2.RequestedAt)
	}

	// ExistingOnly without decision rows does nothing.
	other := e.activity(vtAct{})
	if ch := e.apply(other, TotalsOptions{ExistingOnly: true}); ch.RecomputeQueued {
		t.Fatalf("ExistingOnly without rows queued: %+v", ch)
	}
	if _, ok := drqLoad(e, other); ok {
		t.Fatal("ExistingOnly without rows wrote a queue row")
	}
}

func TestApplyActivityTotals_ParentNotQueued(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	parent := e.activity(vtAct{noStream: true})
	e.activity(vtAct{parentID: parent})

	if ch := e.apply(parent, TotalsOptions{File: vtImpossibleDistance(ref)}); ch.RecomputeQueued {
		t.Fatalf("parent queued: %+v", ch)
	}
	if _, ok := drqLoad(e, parent); ok {
		t.Fatal("parent has a queue row")
	}
}

// The queue row is part of the caller's transaction: a rollback drops it
// together with the effective change.
func TestApplyActivityTotals_QueueRowRollsBack(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtNotableDistance(ref), DerivedFollows: true})
	before := e.cols(id)

	errAbort := errors.New("abort")
	err := e.db.WithActivityStreamsLock(e.ctx, id, func(tx pgx.Tx) error {
		ch, err := e.db.ApplyActivityTotalsTx(e.ctx, tx, id, TotalsOptions{UserDecision: drqGPS()})
		if err != nil {
			return err
		}
		if !ch.RecomputeQueued {
			t.Errorf("change %+v, want queued inside the transaction", ch)
		}
		var n int
		if err := tx.QueryRow(e.ctx, `SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("queue rows inside the transaction = %d, want 1", n)
		}
		return errAbort
	})
	if !errors.Is(err, errAbort) {
		t.Fatalf("WithActivityStreamsLock: %v, want the abort error", err)
	}
	if _, ok := drqLoad(e, id); ok {
		t.Fatal("queue row survived the rollback")
	}
	if after := e.cols(id); !vtNear(after.DistanceM, *before.DistanceM) {
		t.Fatalf("distance %v after rollback, want %v", after.DistanceM, *before.DistanceM)
	}
}

func TestDerivedRecompute_BulkMergeAndReenqueueWhileClaimed(t *testing.T) {
	e := newVTEnv(t)
	a := e.activity(vtAct{noStream: true})
	b := e.activity(vtAct{noStream: true})

	// bulk + bulk stays bulk; bulk + non-bulk becomes non-bulk; non-bulk +
	// bulk stays non-bulk.
	drqEnqueue(e, a, true)
	drqEnqueue(e, a, true)
	if r, _ := drqLoad(e, a); !r.Bulk {
		t.Fatal("bulk + bulk: row not bulk")
	}
	drqEnqueue(e, a, false)
	if r, _ := drqLoad(e, a); r.Bulk {
		t.Fatal("bulk + non-bulk: row still bulk")
	}
	drqEnqueue(e, b, false)
	drqEnqueue(e, b, true)
	if r, _ := drqLoad(e, b); r.Bulk {
		t.Fatal("non-bulk + bulk: row became bulk")
	}

	items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
	if err != nil || len(items) != 2 {
		t.Fatalf("claim = %v, %v; want 2 items", items, err)
	}
	var itemA DerivedRecomputeItem
	for _, it := range items {
		if it.ActivityID == a {
			itemA = it
		}
	}
	if itemA.ActivityID == "" {
		t.Fatalf("claim %v misses %s", drqIDs(items), a)
	}

	// A failure is counted, then a re-enqueue during the run resets it.
	if _, err := e.db.FinishDerivedRecompute(e.ctx, itemA, "boom"); err != nil {
		t.Fatalf("finish failure: %v", err)
	}
	if r, _ := drqLoad(e, a); r.Attempts != 1 || r.LastError == nil || *r.LastError != "boom" {
		t.Fatalf("after a failure: %+v", r)
	}
	drqEnqueue(e, a, true)
	r, ok := drqLoad(e, a)
	if !ok || r.RequestedAt.Equal(itemA.RequestedAt) || r.Attempts != 0 || r.LastError != nil || r.Bulk {
		t.Fatalf("re-enqueued row %+v (claimed at %v), want bumped, reset, non-bulk", r, itemA.RequestedAt)
	}

	// Success and failure of the stale claim leave the re-enqueued row.
	if _, err := e.db.FinishDerivedRecompute(e.ctx, itemA, ""); err != nil {
		t.Fatalf("finish success: %v", err)
	}
	if _, err := e.db.FinishDerivedRecompute(e.ctx, itemA, "late"); err != nil {
		t.Fatalf("finish stale failure: %v", err)
	}
	if r2, ok := drqLoad(e, a); !ok || !r2.RequestedAt.Equal(r.RequestedAt) || r2.Attempts != 0 {
		t.Fatalf("stale finish touched the re-enqueued row: %+v, %v", r2, ok)
	}

	// A fresh claim finishes it.
	items, err = e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if _, err := e.db.FinishDerivedRecompute(e.ctx, it, ""); err != nil {
			t.Fatalf("finish: %v", err)
		}
	}
	if n, err := e.db.CountDerivedRecompute(e.ctx, e.user); err != nil || n != 0 {
		t.Fatalf("count after finishing = %d, %v; want 0", n, err)
	}
}

func TestDerivedRecompute_ClaimOrderAndSkipLocked(t *testing.T) {
	e := newVTEnv(t)
	bulkOld := e.activity(vtAct{noStream: true})
	single := e.activity(vtAct{noStream: true})
	singleNew := e.activity(vtAct{noStream: true})
	drqEnqueue(e, bulkOld, true)
	drqEnqueue(e, single, false)
	drqEnqueue(e, singleNew, false)
	base := time.Date(2032, 6, 2, 8, 0, 0, 0, time.UTC)
	for i, id := range []string{bulkOld, single, singleNew} {
		e.exec(`UPDATE activity_derived_recompute_queue SET requested_at = $2 WHERE activity_id = $1`,
			id, base.Add(time.Duration(i)*time.Minute))
	}

	items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := drqIDs(items), []string{single, singleNew, bulkOld}; !slices.Equal(got, want) {
		t.Fatalf("claim order %v, want %v (non-bulk first, then oldest)", got, want)
	}
	if items, _ := e.db.ClaimDerivedRecompute(e.ctx, e.user, 1, nil); len(items) != 1 || items[0].ActivityID != single {
		t.Fatalf("limit 1: %v", drqIDs(items))
	}

	// A claim inside an open transaction holds its rows; a concurrent
	// claim skips them.
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	first, err := claimDerivedRecompute(e.ctx, tx, e.user, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	defer cancel()
	second, err := e.db.ClaimDerivedRecompute(ctx, e.user, 10, nil)
	if err != nil {
		t.Fatalf("concurrent claim: %v", err)
	}
	if len(first) != 2 || len(second) != 1 {
		t.Fatalf("claims %v and %v, want 2 and 1 rows", drqIDs(first), drqIDs(second))
	}
	for _, it := range second {
		if slices.Contains(drqIDs(first), it.ActivityID) {
			t.Fatalf("claims overlap: %v and %v", drqIDs(first), drqIDs(second))
		}
	}
}

func TestDerivedRecompute_AttemptsLimitDropsRow(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	drqEnqueue(e, id, false)
	items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 1, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %v, %v", items, err)
	}
	for i := 1; i <= derivedRecomputeMaxAttempts; i++ {
		if _, err := e.db.FinishDerivedRecompute(e.ctx, items[0], "fails"); err != nil {
			t.Fatalf("finish failure %d: %v", i, err)
		}
		r, ok := drqLoad(e, id)
		if i < derivedRecomputeMaxAttempts {
			if !ok || r.Attempts != i {
				t.Fatalf("after failure %d: row %+v, present %v", i, r, ok)
			}
			continue
		}
		if ok {
			t.Fatalf("row kept after %d failures: %+v", i, r)
		}
	}
}

func TestDerivedRecompute_UsersWithPending(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})

	pending := func() bool {
		t.Helper()
		users, err := e.db.UsersWithPendingDerivedRecompute(e.ctx, JobTypeStreamRecompute)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(users, e.user)
	}
	if pending() {
		t.Fatal("user without queue rows listed")
	}
	drqEnqueue(e, id, false)
	if !pending() {
		t.Fatal("user with queue rows not listed")
	}
	jobID, started, err := e.db.InsertLeaseJob(e.ctx, e.user, JobTypeStreamRecompute, nil)
	if err != nil || !started {
		t.Fatalf("insert job: %v, started %v", err, started)
	}
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
	})
	if pending() {
		t.Fatal("user with a running stream_recompute job listed")
	}
	if users, err := e.db.UsersWithPendingDerivedRecompute(e.ctx, JobTypeValueCheck); err != nil || !slices.Contains(users, e.user) {
		t.Fatalf("other job type: %v, %v; want the user listed", users, err)
	}
}

// Every attempt would fail while the activity is being imported, so the row
// waits instead of using its attempts, but not forever. The rows of a deleted
// account wait until it is restored.
func TestDerivedRecompute_WaitsForImportAndDeletedAccount(t *testing.T) {
	const (
		importing = `UPDATE activities SET import_pending_hash = 'pending' WHERE id = $1`
		deleted   = `UPDATE users SET deleted_at = now() WHERE id = (SELECT user_id FROM activities WHERE id = $1)`
	)
	for name, c := range map[string]struct {
		change string
		parent bool
		ready  bool
		// restored: ready once the account is no longer deleted.
		restored bool
	}{
		"no import":                 {change: `SELECT $1::uuid`, ready: true},
		"import running":            {change: importing},
		"another part is imported":  {change: importing, parent: true, ready: true},
		"import stopped":            {change: `WITH i AS (` + importing + `) UPDATE activity_derived_recompute_queue SET requested_at = now() - interval '2 hours' WHERE activity_id = $1`, ready: true},
		"re-check during an import": {change: `WITH i AS (` + importing + `) UPDATE activity_derived_recompute_queue SET recheck_totals = true WHERE activity_id = $1`, ready: true},
		"rebuild, import stopped":   {change: `WITH i AS (` + importing + `) UPDATE activity_derived_recompute_queue SET requested_at = now() - interval '2 hours', recheck_totals = true, rebuild_track_at = now() WHERE activity_id = $1`},
		"account deleted":           {change: deleted, restored: true},
		"re-check, account deleted": {change: `WITH u AS (` + deleted + `) UPDATE activity_derived_recompute_queue SET recheck_totals = true WHERE activity_id = $1`, restored: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newVTEnv(t)
			id, parent := e.activity(vtAct{noStream: true}), e.activity(vtAct{noStream: true})
			if _, err := e.pool.Exec(e.ctx, `UPDATE activities SET parent_id = $2 WHERE id = $1`, id, parent); err != nil {
				t.Fatal(err)
			}
			drqEnqueue(e, id, true)
			target := id
			if c.parent {
				target = parent
			}
			if _, err := e.pool.Exec(e.ctx, c.change, target); err != nil {
				t.Fatal(err)
			}
			check := func(when string, ready bool) {
				t.Helper()
				items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
				if err != nil {
					t.Fatal(err)
				}
				n, err := e.db.CountDerivedRecompute(e.ctx, e.user)
				if err != nil {
					t.Fatal(err)
				}
				users, err := e.db.UsersWithPendingDerivedRecompute(e.ctx, JobTypeStreamRecompute)
				if err != nil {
					t.Fatal(err)
				}
				if listed := slices.Contains(users, e.user); (len(items) == 1) != ready || (n == 1) != ready || listed != ready {
					t.Errorf("%s: claimed %d, counted %d, user listed %v; want ready = %v for all", when, len(items), n, listed, ready)
				}
			}
			check("after the change", c.ready)
			if _, err := e.pool.Exec(e.ctx, `UPDATE users SET deleted_at = NULL WHERE id = $1`, e.user); err != nil {
				t.Fatal(err)
			}
			check("account restored", c.ready || c.restored)
		})
	}
}

// A rebuild request ends with the run that served it. A later request stays,
// and other requests for the activity neither end nor renew it.
func TestDerivedRecompute_TrackRebuildRequest(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	inTx := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(e.ctx, e.pool, fn); err != nil {
			t.Fatal(err)
		}
	}
	rebuild := func(tx pgx.Tx) error { return queueTrackRebuildTx(e.ctx, tx, id, e.user) }
	recheck := func(tx pgx.Tx) error {
		_, err := enqueueValueRecheckIDsTx(e.ctx, tx, []string{id}, false)
		return err
	}
	claim := func() DerivedRecomputeItem {
		t.Helper()
		items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
		if err != nil || len(items) != 1 {
			t.Fatalf("claimed %d items: %v", len(items), err)
		}
		return items[0]
	}
	finish := func(it DerivedRecomputeItem) {
		t.Helper()
		if err := e.db.FinishTrackRebuild(e.ctx, it); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.FinishDerivedRecompute(e.ctx, it, ""); err != nil {
			t.Fatal(err)
		}
	}

	inTx(rebuild)
	first := claim()
	if first.RebuildTrackAt == nil || !first.RecomputeDerived {
		t.Fatalf("claimed %+v, want a rebuild", first)
	}
	inTx(recheck)
	if it := claim(); it.RebuildTrackAt == nil || !it.RebuildTrackAt.Equal(*first.RebuildTrackAt) {
		t.Fatalf("a re-check changed the rebuild request: %+v", it)
	}
	finish(first)
	if it := claim(); it.RebuildTrackAt != nil || !it.RecheckTotals {
		t.Fatalf("after the rebuild: %+v, want only the re-check", it)
	}

	inTx(rebuild)
	second := claim()
	inTx(rebuild)
	finish(second)
	third := claim()
	if third.RebuildTrackAt == nil || !third.RebuildTrackAt.After(*second.RebuildTrackAt) {
		t.Fatalf("a request during the run was lost: %+v", third)
	}
	finish(third)
	if _, found := drqLoad(e, id); found {
		t.Fatal("the queue row survived its last request")
	}
}

// The check of a group member waits for the merging process, but not for a pause
// after failures. What is left once the process is done waits no longer.
func TestDerivedRecompute_FusionDelay(t *testing.T) {
	e := newVTEnv(t)
	merged, member := e.activity(vtAct{noStream: true}), e.activity(vtAct{noStream: true})
	inTx := func(f func(tx pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(e.ctx, e.pool, f); err != nil {
			t.Fatal(err)
		}
	}
	waits := func(what string, want bool) {
		t.Helper()
		var got bool
		if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(retry_at > now() + interval '9 minutes', false) FROM activity_derived_recompute_queue WHERE activity_id = $1`, merged).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: waits %v, %v", what, got, err)
		}
	}
	setWait := func(attempts int, wait string) {
		t.Helper()
		if _, err := e.pool.Exec(e.ctx, `UPDATE activity_derived_recompute_queue SET attempts = $2, retry_at = now() + $3::interval WHERE activity_id = $1`, merged, attempts, wait); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.CreateRecordingGroup(e.ctx, e.user, []string{merged, member}, merged, "running"); err != nil {
		t.Fatal(err)
	}
	recheck := func() {
		t.Helper()
		if err := e.db.recheckGroupPeers(e.ctx, member, false); err != nil {
			t.Fatal(err)
		}
	}

	inTx(func(tx pgx.Tx) error { return QueueFusionResultTx(e.ctx, tx, e.user, merged) })
	waits("merged", true)
	recheck()
	waits("check of a member", true)
	setWait(0, "1 minute")
	it, err := e.db.StartFusionRecompute(e.ctx, e.user, merged)
	if err != nil || it == nil || !it.RecheckTotals {
		t.Fatalf("start: %+v, %v", it, err)
	}
	waits("process started", true)
	if _, err := e.db.RecheckQueuedTotals(e.ctx, *it); err != nil {
		t.Fatal(err)
	}
	waits("totals checked during the merge", true)
	if err := e.db.EndFusionDelay(e.ctx, e.user, merged); err != nil {
		t.Fatal(err)
	}
	waits("process done", false)
	if it, err := e.db.StartFusionRecompute(e.ctx, e.user, merged); err != nil || it == nil {
		t.Fatalf("start without a delay: %+v, %v", it, err)
	}
	waits("a request that lifted the delay", false)

	setWait(derivedRecomputeMaxAttempts, "6 hours")
	if err := e.db.EndFusionDelay(e.ctx, e.user, merged); err != nil {
		t.Fatal(err)
	}
	waits("pause after failures", true)
	recheck()
	waits("check of a member after failures", false)
}

// Nothing else would repeat a rebuild of the track, so its row outlives the
// attempts and waits for a later one or a new request.
func TestDerivedRecompute_FailedTrackRebuildWaits(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{noStream: true})
	request := func() {
		t.Helper()
		if err := pgx.BeginFunc(e.ctx, e.pool, func(tx pgx.Tx) error { return queueTrackRebuildTx(e.ctx, tx, id, e.user) }); err != nil {
			t.Fatal(err)
		}
	}
	claim := func() []DerivedRecomputeItem {
		t.Helper()
		items, err := e.db.ClaimDerivedRecompute(e.ctx, e.user, 10, nil)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	failAll := func() {
		t.Helper()
		for i := 1; i <= derivedRecomputeMaxAttempts; i++ {
			items := claim()
			if len(items) != 1 {
				t.Fatalf("attempt %d: claimed %+v", i, items)
			}
			if dropped, err := e.db.FinishDerivedRecompute(e.ctx, items[0], "fails"); err != nil || dropped {
				t.Fatalf("attempt %d: dropped %v, %v", i, dropped, err)
			}
		}
		if items := claim(); len(items) != 0 {
			t.Fatalf("claimed again at once: %+v", items)
		}
		users, err := e.db.UsersWithPendingDerivedRecompute(e.ctx, JobTypeStreamRecompute)
		if err != nil || slices.Contains(users, e.user) {
			t.Fatalf("a waiting row starts jobs: %v, %v", users, err)
		}
	}

	request()
	failAll()
	if _, err := e.pool.Exec(e.ctx, `UPDATE activity_derived_recompute_queue SET retry_at = now() - interval '1 second' WHERE activity_id = $1 AND retry_at > now() + interval '1 hour'`, id); err != nil {
		t.Fatal(err)
	}
	later := claim()
	if len(later) != 1 || later[0].RebuildTrackAt == nil {
		t.Fatalf("after the pause: %+v", later)
	}
	if dropped, err := e.db.FinishDerivedRecompute(e.ctx, later[0], "fails"); err != nil || dropped || len(claim()) != 0 {
		t.Fatalf("a late failure ended the request (%v, %v)", dropped, err)
	}

	request()
	failAll()
	if pending, err := derivedRecomputePendingTx(e.ctx, e.pool, id); err != nil || pending {
		t.Fatalf("a waiting row shows as running (%v)", err)
	}

	request()
	if found, dropped, _, err := e.db.DropDerivedRecompute(e.ctx, e.user, id, "crashed"); err != nil || !found || dropped || len(claim()) != 0 {
		t.Fatalf("after the workers died: found %v, %v", found, err)
	}
	if r, ok := drqLoad(e, id); !ok || r.Attempts != derivedRecomputeMaxAttempts {
		t.Fatalf("the request is lost with the workers: %+v", r)
	}
}
