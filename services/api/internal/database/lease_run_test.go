package database

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Lease runs: claim counting, crash skipping, fair yields, panics in an
// item, dry-run notifications and wake-ups (fixtures of jobs_lease_test.go).

func (e *vtEnv) leaseClaims(id string) (claims int, item string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT lease_claims, COALESCE(lease_item, '') FROM background_jobs WHERE id = $1`, id).
		Scan(&claims, &item); err != nil {
		e.t.Fatalf("lease claims: %v", err)
	}
	return claims, item
}

// A claim counts until the job makes progress or a worker gives it back
// cleanly; a worker that dies leaves its item and the count for the next.
func TestLeaseJob_ClaimCountAndItem(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(2)
	id := e.valueCheckJob(ValueCheckJobParams{})

	j := e.claim("w-1", time.Minute)
	if j.Claims != 1 || j.Item != "" || j.Crashed() {
		t.Fatalf("first claim: %+v", j)
	}
	// The worker starts an item without progress, then dies.
	if _, err := e.db.storeLease(e.ctx, id, "w-1", LeaseState{}, false, ids[0], time.Minute); err != nil {
		t.Fatalf("begin: %v", err)
	}
	for n := 2; n <= LeaseJobMaxCrashes+1; n++ {
		e.expireLease(id)
		j = e.claim("w-"+string(rune('0'+n)), time.Minute)
		if j.Claims != n || j.Item != ids[0] || j.Crashed() != (n > LeaseJobMaxCrashes) {
			t.Fatalf("claim %d: claims %d item %q crashed %v", n, j.Claims, j.Item, j.Crashed())
		}
	}
	// A heartbeat keeps the item; progress resets the count, a plain
	// advance clears the item.
	if _, err := e.db.storeLease(e.ctx, id, j.LockedBy, LeaseState{}, true, "", time.Minute); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if c, item := e.leaseClaims(id); c != LeaseJobMaxCrashes+1 || item != ids[0] {
		t.Fatalf("after heartbeat: claims %d item %q", c, item)
	}
	if err := e.db.AdvanceLeaseJob(e.ctx, id, j.LockedBy, ids[0], 1, time.Minute); err != nil {
		t.Fatalf("advance: %v", err)
	}
	if c, item := e.leaseClaims(id); c != 0 || item != "" {
		t.Fatalf("after progress: claims %d item %q", c, item)
	}

	// Clean give-backs reset the count: release, retry backoff, yield.
	for name, giveBack := range map[string]func(worker string) error{
		"release": func(w string) error { return e.db.ReleaseLeaseJob(e.ctx, id, w) },
		"retry":   func(w string) error { return e.db.RetryLeaseJobLater(e.ctx, id, w, 1, time.Millisecond) },
		"yield": func(w string) error {
			return e.db.YieldLeaseJob(e.ctx, id, w, LeaseState{Cursor: ids[0], Progress: 1})
		},
	} {
		e.expireLease(id)
		j = e.claim("w-"+name, time.Minute)
		if j == nil {
			t.Fatalf("%s: no claim", name)
		}
		if _, err := e.db.storeLease(e.ctx, id, j.LockedBy, LeaseState{Cursor: ids[0], Progress: 1}, false, ids[1], time.Minute); err != nil {
			t.Fatalf("%s: begin: %v", name, err)
		}
		if err := giveBack(j.LockedBy); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c, item := e.leaseClaims(id); c != 0 || item != "" {
			t.Fatalf("%s: claims %d item %q", name, c, item)
		}
	}
}

// A yielded job joins the end of the claim order: the job of another user
// that waited meanwhile is claimed first.
func TestLeaseJob_YieldGoesToTheEndOfTheClaimOrder(t *testing.T) {
	e := newVTEnv(t)
	o := &vtEnv{t: t, ctx: e.ctx, pool: e.pool, db: e.db, user: vcUser(t, e.ctx, e.pool)}
	users := []string{e.user, o.user}
	claim := func(worker string) *LeaseJob {
		t.Helper()
		j, err := e.db.ClaimUsersLeaseJob(e.ctx, worker, users, []string{JobTypeValueCheck}, time.Minute)
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		return j
	}
	first := e.valueCheckJob(ValueCheckJobParams{})
	second := o.valueCheckJob(ValueCheckJobParams{})
	e.exec(`UPDATE background_jobs SET started_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, first)

	j := claim("w-a")
	if j == nil || j.ID != first {
		t.Fatalf("first claim %+v, want the older job %s", j, first)
	}
	if err := e.db.YieldLeaseJob(e.ctx, j.ID, "w-a", LeaseState{}); err != nil {
		t.Fatalf("yield: %v", err)
	}
	if j := claim("w-b"); j == nil || j.ID != second {
		t.Fatalf("after the yield claimed %+v, want the other user's job %s", j, second)
	}
	if j := claim("w-c"); j == nil || j.ID != first {
		t.Fatalf("then claimed %+v, want the yielded job %s", j, first)
	}
	// A lost lease cannot yield.
	if err := e.db.YieldLeaseJob(e.ctx, first, "w-a", LeaseState{}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("yield by a former holder: %v, want ErrLeaseLost", err)
	}
}

// When the workers died on one activity LeaseJobMaxCrashes times, the next
// run skips it as an error and checks the rest.
func TestValueCheckJob_SkipsTheActivityTheProcessDiedOn(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(3)
	id := e.valueCheckJob(ValueCheckJobParams{})
	meta, _ := json.Marshal(valueCheckJobMetadata{ValueCheck: &ValueCheckJobCounts{Processed: 1}})
	e.exec(`UPDATE background_jobs
		SET cursor_activity_id = $2::uuid, progress_current = 1, progress_total = 3, metadata = $3::jsonb,
		    lease_claims = $4, lease_item = $5
		WHERE id = $1`, id, ids[0], string(meta), LeaseJobMaxCrashes, ids[1])
	steps := recordValueCheckSteps(t, nil)
	j := e.claim("w-a", time.Minute)
	if !j.Crashed() || j.Item != ids[1] {
		t.Fatalf("claim %+v, want crashed on %s", j, ids[1])
	}
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-a", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := steps(); len(got) != 1 || got[0] != ids[2] {
		t.Fatalf("processed %v, want only %s", got, ids[2])
	}
	r, c := e.jobRow(id), e.jobCounts(id)
	if r.Status != "completed" || r.Progress != 3 || c.Processed != 3 || c.Errors != 1 {
		t.Fatalf("job %+v counts %+v", r, c)
	}
	if got := e.checkedActivities(); got[ids[1]] || !got[ids[2]] {
		t.Fatalf("checked %v", got)
	}

	// Without an item the job fails.
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)
	id = e.valueCheckJob(ValueCheckJobParams{})
	e.exec(`UPDATE background_jobs SET lease_claims = $2 WHERE id = $1`, id, LeaseJobMaxCrashes)
	j = e.claim("w-b", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-b", time.Minute); err != nil {
		t.Fatalf("run without item: %v", err)
	}
	if r := e.jobRow(id); r.Status != "failed" {
		t.Fatalf("job without item %+v, want failed", r)
	}
}

// A panic in one activity counts as its error; the run goes on.
func TestValueCheckJob_PanicInActivityCountsAsError(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(3)
	id := e.valueCheckJob(ValueCheckJobParams{})
	// The step of the second activity panics: the hook runs inside it.
	prev := valueCheckJobStepHook
	valueCheckJobStepHook = func(activityID string) {
		if activityID == ids[1] {
			panic("synthetic step panic")
		}
	}
	t.Cleanup(func() { valueCheckJobStepHook = prev })
	j := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-a", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	r, c := e.jobRow(id), e.jobCounts(id)
	if r.Status != "completed" || c.Processed != 3 || c.Errors != 1 {
		t.Fatalf("job %+v counts %+v", r, c)
	}
	if got := e.checkedActivities(); got[ids[1]] || !got[ids[0]] || !got[ids[2]] {
		t.Fatalf("checked %v", got)
	}
}

// A dry run notifies nobody, also when it fails; a real run that fails
// notifies.
func TestValueCheckJob_DryRunFailureIsSilent(t *testing.T) {
	e := newVTEnv(t)
	other := vcUser(t, e.ctx, e.pool)
	before := e.notificationCount()

	// Unreadable params: the preview phase marks the dry run.
	id, ok, err := e.db.InsertLeaseJobWithPhase(e.ctx, e.user, JobTypeValueCheck, JobPhaseValueCheckPreview, []byte(`"not an object"`))
	if err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, id) })
	j := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-a", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if r := e.jobRow(id); r.Status != "failed" {
		t.Fatalf("job %+v", r)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)

	// Params of another user: refused by normalize.
	id = e.valueCheckJob(ValueCheckJobParams{DryRun: true, UserID: other})
	j = e.claim("w-b", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-b", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if r := e.jobRow(id); r.Status != "failed" {
		t.Fatalf("job %+v", r)
	}
	if n := e.notificationCount(); n != before {
		t.Fatalf("%d notifications for failed dry runs", n-before)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, id)

	id = e.valueCheckJob(ValueCheckJobParams{UserID: other})
	j = e.claim("w-c", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-c", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	if n := e.notificationCount(); n != before+1 {
		t.Fatalf("%d notifications for a failed real run, want 1", n-before)
	}
}

// Queued rows wake the lease runner only when they started a job: a
// running job drains them anyway.
func TestStartQueuedRecompute_WakesOnlyWhenAJobStarts(t *testing.T) {
	e := newVTEnv(t)
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, e.user)
	})
	var wakes atomic.Int32
	e.db.SetDerivedRecomputeWake(func(string) { wakes.Add(1) })
	t.Cleanup(func() { e.db.SetDerivedRecomputeWake(nil) })

	e.db.StartQueuedRecompute(e.ctx, e.user)
	if n := wakes.Load(); n != 1 {
		t.Fatalf("%d wake-ups after the job started, want 1", n)
	}
	e.db.StartQueuedRecompute(e.ctx, e.user)
	e.db.StartQueuedRecompute(e.ctx, e.user)
	if n := wakes.Load(); n != 1 {
		t.Fatalf("%d wake-ups with the job running, want 1", n)
	}
}

// The supersede token of a queue row is the statement's clock time: a
// re-request in a transaction that began before the previous request
// committed still gets a later, distinct requested_at (with the
// transaction start it would sort before the request it replaces).
func TestQueueRequestedAtIsStatementTime(t *testing.T) {
	e := newVTEnv(t)
	id := e.bareActivities(1)[0]
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM activity_value_transitions WHERE activity_id = $1`, id)
	})
	readAt := func(sql string) time.Time {
		t.Helper()
		var at time.Time
		if err := e.pool.QueryRow(e.ctx, sql, id).Scan(&at); err != nil {
			t.Fatalf("read requested_at: %v", err)
		}
		return at
	}
	inTx := func(fn func(tx pgx.Tx) error) {
		t.Helper()
		tx, err := e.pool.Begin(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(e.ctx) }()
		if err := fn(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name    string
		enqueue func(tx pgx.Tx) error
		read    string
	}{
		{"derived recompute", func(tx pgx.Tx) error { return enqueueDerivedRecomputeTx(e.ctx, tx, id, e.user, false) },
			`SELECT requested_at FROM activity_derived_recompute_queue WHERE activity_id = $1`},
		{"value re-check", func(tx pgx.Tx) error {
			_, err := enqueueValueRecheckTx(e.ctx, tx, false, `$1::uuid`, id)
			return err
		}, `SELECT requested_at FROM activity_derived_recompute_queue WHERE activity_id = $1`},
		{"value transition", func(tx pgx.Tx) error {
			return EnqueueValueTransitionTx(e.ctx, tx, id, e.user, valuecheck.MetricDistance, valuecheck.SourceGPS)
		}, `SELECT requested_at FROM activity_value_transitions WHERE activity_id = $1`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The long transaction starts first.
			long, err := e.pool.Begin(e.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = long.Rollback(e.ctx) }()
			if _, err := long.Exec(e.ctx, `SELECT 1`); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			inTx(c.enqueue)
			first := readAt(c.read)
			if err := c.enqueue(long); err != nil {
				t.Fatalf("re-request: %v", err)
			}
			if err := long.Commit(e.ctx); err != nil {
				t.Fatal(err)
			}
			if second := readAt(c.read); !second.After(first) {
				t.Fatalf("re-request requested_at %v, want after %v", second, first)
			}
		})
	}
}
