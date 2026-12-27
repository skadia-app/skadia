package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type takeoverFixture struct {
	db       *DB
	owner    string
	gear     string
	activity string
}

// newTakeoverFixture creates an account with one bike and one ride.
func newTakeoverFixture(t *testing.T, db *DB) takeoverFixture {
	t.Helper()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Tour")
	activity := insertActivityForUsageTest(t, db, owner, gear, 12000, 60, 90, 25, 20)
	return takeoverFixture{db: db, owner: owner, gear: gear, activity: activity}
}

func (f takeoverFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f takeoverFixture) operations(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_operations WHERE user_id=$1`, f.owner).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f takeoverFixture) takenOver(t *testing.T) bool {
	t.Helper()
	var active bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1 AND taken_over_at IS NOT NULL)`, f.owner).Scan(&active); err != nil {
		t.Fatal(err)
	}
	return active
}

type takeoverCheckRow struct {
	outcome, reason, zone, zoneSource string
	details, reconciliation           map[string]any
	revision                          *int64
	attempts                          int
	retry                             *time.Time
}

// check returns the stored outcome; a pending row holds none.
func (f takeoverFixture) check(t *testing.T) (takeoverCheckRow, bool) {
	t.Helper()
	var c takeoverCheckRow
	err := f.db.Pool.QueryRow(t.Context(), `SELECT outcome,reason,zone,zone_source,details,coalesce(reconciliation,'{}'),checked_revision,attempts,next_attempt_at
 FROM workshop_takeover_checks WHERE user_id=$1`, f.owner).Scan(&c.outcome, &c.reason, &c.zone, &c.zoneSource, &c.details, &c.reconciliation, &c.revision, &c.attempts, &c.retry)
	if err != nil || c.outcome == "pending" {
		return c, false
	}
	return c, true
}

// skips returns the number of attempts that stopped without an outcome and
// whether the sweep waits for the account.
func (f takeoverFixture) skips(t *testing.T) (int, bool) {
	t.Helper()
	var n int
	var waiting bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT skips, coalesce(skipped_until>now(),false) FROM workshop_takeover_checks WHERE user_id=$1`, f.owner).Scan(&n, &waiting); err != nil {
		t.Fatal(err)
	}
	return n, waiting
}

func (f takeoverFixture) run(t *testing.T, o WorkshopTakeoverOptions) WorkshopTakeoverResult {
	t.Helper()
	result, err := f.db.RunWorkshopTakeover(t.Context(), f.owner, o)
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	return result
}

// pendingTakeoverJob reports whether the sweep started a takeover job for
// the account.
func (f takeoverFixture) pendingTakeoverJob(t *testing.T) bool {
	t.Helper()
	var exists bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM background_jobs WHERE user_id=$1 AND job_type=$2 AND status='running')`, f.owner, JobTypeWorkshopTakeover).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func sweepWorkshopTakeovers(t *testing.T, db *DB) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE job_type=$1`, JobTypeWorkshopTakeover)
	})
	if _, err := db.EnsureWorkshopTakeoverJobs(t.Context(), 100000); err != nil {
		t.Fatal(err)
	}
}

func TestWorkshopTakeoverActivatesWithReviewPoints(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	f.exec(t, `UPDATE activities SET timezone='Asia/Tokyo' WHERE id=$1`, f.activity)
	for i, zone := range []string{"Europe/Vienna", "Europe/Vienna", "+01:00"} {
		id := insertActivityForUsageTest(t, db, f.owner, f.gear, 8000, 40, 60, 10, 10)
		f.exec(t, `UPDATE activities SET timezone=$2, started_at=now()-make_interval(days=>$3) WHERE id=$1`, id, zone, i+2)
	}
	// Open review points: a suggested part the user has not confirmed yet.
	var pending string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,review_status)
 VALUES($1,$2,'Suggested chain','bike.chain','active','pending_review') RETURNING id`, f.owner, f.gear).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	sweepWorkshopTakeovers(t, db)
	if !f.pendingTakeoverJob(t) {
		t.Fatal("sweep left out a due account")
	}

	result := f.run(t, WorkshopTakeoverOptions{})
	if result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	var zone string
	var sequence int64
	if err := db.Pool.QueryRow(ctx, `SELECT a.zone, o.sequence FROM workshop_accounts a JOIN workshop_operations o ON o.user_id=a.user_id WHERE a.user_id=$1`, f.owner).Scan(&zone, &sequence); err != nil {
		t.Fatal(err)
	}
	if zone != "Europe/Vienna" || sequence != 1 || f.operations(t) != 1 {
		t.Fatalf("zone %q sequence %d operations %d", zone, sequence, f.operations(t))
	}
	c, ok := f.check(t)
	if !ok || c.outcome != WorkshopTakeoverActivated || c.zone != "Europe/Vienna" || c.zoneSource != "activities" || c.reconciliation["before"] == nil || c.reconciliation["after"] == nil {
		t.Fatalf("check %+v", c)
	}
	var revision int64
	if err := db.Pool.QueryRow(ctx, `SELECT revision FROM workshop_accounts WHERE user_id=$1`, f.owner).Scan(&revision); err != nil || c.revision == nil || *c.revision != revision {
		t.Fatalf("checked revision %v, account %d: %v", c.revision, revision, err)
	}

	// The suggestion is still a question for the user, and the review point
	// stays visible.
	var review string
	if err := db.Pool.QueryRow(ctx, `SELECT review_status FROM gear_components WHERE id=$1`, pending).Scan(&review); err != nil || review != "pending_review" {
		t.Fatalf("pending item %q: %v", review, err)
	}
	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(view.LegacyConflicts, func(c workshop.LegacyConflict) bool { return c.Code == "unconfirmed_item" }) {
		t.Fatalf("review point missing: %+v", view.LegacyConflicts)
	}

	again := f.run(t, WorkshopTakeoverOptions{})
	if again.Skipped != WorkshopTakeoverActive || f.operations(t) != 1 {
		t.Fatalf("second run %+v, %d operations", again, f.operations(t))
	}
	f.exec(t, `DELETE FROM background_jobs WHERE job_type=$1`, JobTypeWorkshopTakeover)
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) {
		t.Fatal("sweep started a job for a switched account")
	}
}

// The zone chosen for the account wins over those of its activities.
func TestWorkshopTakeoverUsesAccountZone(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	f.exec(t, `UPDATE activities SET timezone='Asia/Tokyo' WHERE id=$1`, f.activity)
	f.exec(t, `UPDATE users SET timezone='America/Denver' WHERE id=$1`, f.owner)
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	if c, _ := f.check(t); c.zone != "America/Denver" || c.zoneSource != "profile" {
		t.Fatalf("zone %q from %q", c.zone, c.zoneSource)
	}
}

// overflowingTotals stores two part totals whose sum no count can hold, so
// that the legacy data does not reconcile. It returns one of the parts.
func (f takeoverFixture) overflowingTotals(t *testing.T) string {
	t.Helper()
	var part string
	for range 2 {
		if err := f.db.Pool.QueryRow(t.Context(), `INSERT INTO gear_components(user_id,name,type,status,total_distance_m) VALUES($1,'Wheel','bike.wheel','stored',1e308) RETURNING id`, f.owner).Scan(&part); err != nil {
			t.Fatal(err)
		}
	}
	return part
}

func TestWorkshopTakeoverUnbalancedStaysLegacy(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	part := f.overflowingTotals(t)

	result := f.run(t, WorkshopTakeoverOptions{})
	if result.Outcome != WorkshopTakeoverUnbalanced || result.Reason != "balance_loss" || f.takenOver(t) || f.operations(t) != 0 {
		t.Fatalf("result %+v", result)
	}
	c, ok := f.check(t)
	if !ok || c.outcome != WorkshopTakeoverUnbalanced || c.reason != "balance_loss" || c.details["metric"] == nil || c.retry != nil {
		t.Fatalf("check %+v", c)
	}
	// Nothing changed: the account is not evaluated again.
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) {
		t.Fatal("sweep repeats an unchanged evaluation")
	}

	// Negative control: the same account balances once the total is valid.
	f.exec(t, `UPDATE gear_components SET total_distance_m=0 WHERE id=$1`, part)
	sweepWorkshopTakeovers(t, db)
	if !f.pendingTakeoverJob(t) {
		t.Fatal("sweep ignored the changed account")
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated || !f.takenOver(t) {
		t.Fatalf("after the fix %+v", result)
	}
	if c, _ := f.check(t); c.outcome != WorkshopTakeoverActivated || c.reason != "" || len(c.details) != 0 {
		t.Fatalf("check after the fix %+v", c)
	}
}

func TestWorkshopTakeoverStaleBetweenPhases(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	result := f.run(t, WorkshopTakeoverOptions{beforeCommit: func() {
		f.exec(t, `UPDATE activities SET distance_m=14000 WHERE id=$1`, f.activity)
	}})
	if result.Skipped != WorkshopTakeoverChanged || f.takenOver(t) || f.operations(t) != 0 {
		t.Fatalf("result %+v", result)
	}
	if _, ok := f.check(t); ok {
		t.Fatal("a changed account must not store an outcome")
	}
	// The sweep waits before it picks the account again, longer after each
	// skip, instead of evaluating it on every tick.
	if n, waiting := f.skips(t); n != 1 || !waiting {
		t.Fatalf("skip %d waiting %v", n, waiting)
	}
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) {
		t.Fatal("sweep picked a skipped account at once")
	}
	var wait float64
	f.exec(t, `UPDATE workshop_takeover_checks SET skipped_until=now()-interval '1 second' WHERE user_id=$1`, f.owner)
	sweepWorkshopTakeovers(t, db)
	if !f.pendingTakeoverJob(t) {
		t.Fatal("sweep ignored the account after its wait")
	}
	f.exec(t, `DELETE FROM background_jobs WHERE user_id=$1::text AND job_type=$2`, f.owner, JobTypeWorkshopTakeover)
	if _, err := db.skipWorkshopTakeover(t.Context(), f.owner, WorkshopTakeoverBusy); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(t.Context(), `SELECT extract(epoch FROM skipped_until-now()) FROM workshop_takeover_checks WHERE user_id=$1`, f.owner).Scan(&wait); err != nil || wait < 100 || wait > 125 {
		t.Fatalf("second skip waits %.0f s: %v", wait, err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("next run %+v", result)
	}
	if n, waiting := f.skips(t); n != 0 || waiting {
		t.Fatalf("skips after the switch %d waiting %v", n, waiting)
	}
}

func TestWorkshopTakeoverLockContention(t *testing.T) {
	db := mapLayerTestDB(t)
	// An exclusive holder may be a switch that writes the check row itself, so
	// the losing run leaves the row alone. A shared holder never is.
	for lock, recorded := range map[string]int{"pg_advisory_xact_lock": 0, "pg_advisory_xact_lock_shared": 1} {
		t.Run(lock, func(t *testing.T) {
			f := newTakeoverFixture(t, db)
			ctx := t.Context()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `SELECT `+lock+`(hashtextextended('workshop:' || $1::text,0))`, f.owner); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			result := f.run(t, WorkshopTakeoverOptions{})
			if result.Skipped != WorkshopTakeoverBusy || time.Since(start) > 5*time.Second || f.takenOver(t) {
				t.Fatalf("result %+v after %s", result, time.Since(start))
			}
			if n, waiting := f.skips(t); n != recorded || waiting != (recorded > 0) {
				t.Fatalf("recorded %d skips, waiting %v", n, waiting)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
				t.Fatalf("after the lock %+v", result)
			}
		})
	}
}

// A run that saw the account switched keeps its check row when a restore has
// reset the switch since: without the row no sweep would find the account.
func TestWorkshopTakeoverActiveSkipKeepsResetAccount(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	if _, err := db.skipWorkshopTakeover(t.Context(), f.owner, WorkshopTakeoverActive); err != nil {
		t.Fatal(err)
	}
	sweepWorkshopTakeovers(t, db)
	if !f.pendingTakeoverJob(t) {
		t.Fatal("the sweep lost the account")
	}
}

func TestWorkshopTakeoverRacesManualTakeover(t *testing.T) {
	db := mapLayerTestDB(t)
	for range 5 {
		f := newTakeoverFixture(t, db)
		ctx := t.Context()
		var revision string
		if _, err := db.Pool.Exec(ctx, `INSERT INTO workshop_accounts(user_id) VALUES($1)`, f.owner); err != nil {
			t.Fatal(err)
		}
		if err := db.Pool.QueryRow(ctx, `SELECT revision::text FROM workshop_accounts WHERE user_id=$1`, f.owner).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		manual := WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []WorkshopChange{
			{Kind: "takeover", At: time.Now().UTC().Truncate(time.Microsecond), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
		}}
		preview, err := db.PreviewWorkshop(ctx, f.owner, manual)
		if err != nil {
			t.Fatal(err)
		}
		manual.Digest = preview.Digest
		var manualErr, autoErr error
		var auto WorkshopTakeoverResult
		var wg sync.WaitGroup
		wg.Go(func() { _, manualErr = db.CommitWorkshop(ctx, f.owner, manual) })
		wg.Go(func() { auto, autoErr = db.RunWorkshopTakeover(ctx, f.owner, WorkshopTakeoverOptions{}) })
		wg.Wait()
		if autoErr != nil {
			t.Fatalf("automatic takeover: %v", autoErr)
		}
		manualWon := manualErr == nil
		autoWon := auto.Outcome == WorkshopTakeoverActivated
		if manualWon == autoWon || f.operations(t) != 1 || !f.takenOver(t) {
			t.Fatalf("manual %v, automatic %+v, %d operations", manualErr, auto, f.operations(t))
		}
		if !manualWon && !errors.Is(manualErr, ErrWorkshopStale) && !errors.Is(manualErr, ErrWorkshopBusy) {
			t.Fatalf("manual after the automatic takeover: %v", manualErr)
		}
	}
}

func TestWorkshopTakeoverConcurrentRuns(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	var results [4]WorkshopTakeoverResult
	var errs [4]error
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i], errs[i] = db.RunWorkshopTakeover(t.Context(), f.owner, WorkshopTakeoverOptions{}) })
	}
	wg.Wait()
	activated := 0
	for i, r := range results {
		if errs[i] != nil {
			t.Fatalf("run %d: %v", i, errs[i])
		}
		if r.Outcome == WorkshopTakeoverActivated {
			activated++
		}
	}
	if activated != 1 || f.operations(t) != 1 {
		t.Fatalf("results %+v, %d operations", results, f.operations(t))
	}
}

func TestWorkshopTakeoverUserBoundary(t *testing.T) {
	db := mapLayerTestDB(t)
	f, other := newTakeoverFixture(t, db), newTakeoverFixture(t, db)
	if _, err := db.RunWorkshopTakeover(t.Context(), "not-a-user", WorkshopTakeoverOptions{}); !errors.Is(err, ErrWorkshopTarget) {
		t.Fatalf("invalid user: %v", err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	if other.takenOver(t) || other.operations(t) != 0 {
		t.Fatal("takeover reached another account")
	}
	if _, ok := other.check(t); ok {
		t.Fatal("outcome stored for another account")
	}
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) || !other.pendingTakeoverJob(t) {
		t.Fatal("sweep mixed up the accounts")
	}
	var params UserLeaseJobParams
	var raw []byte
	if err := db.Pool.QueryRow(t.Context(), `SELECT run_params FROM background_jobs WHERE user_id=$1 AND job_type=$2`, other.owner, JobTypeWorkshopTakeover).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.UserID != other.owner {
		t.Fatalf("params %s: %v", raw, err)
	}
}

func TestWorkshopTakeoverSwitchedOff(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	off := func() bool { return false }
	if result := f.run(t, WorkshopTakeoverOptions{Enabled: off}); result.Skipped != WorkshopTakeoverDisabled || f.takenOver(t) {
		t.Fatalf("result %+v", result)
	}
	// Switched off while the evaluation runs: the commit does not happen.
	var enabled atomic.Bool
	enabled.Store(true)
	result := f.run(t, WorkshopTakeoverOptions{Enabled: enabled.Load, beforeCommit: func() { enabled.Store(false) }})
	if result.Skipped != WorkshopTakeoverDisabled || f.takenOver(t) || f.operations(t) != 0 {
		t.Fatalf("result %+v", result)
	}
	if _, ok := f.check(t); ok {
		t.Fatal("outcome stored while switched off")
	}
}

func TestWorkshopTakeoverDefers(t *testing.T) {
	db := mapLayerTestDB(t)
	for _, jobType := range workshopTakeoverDeferringJobs {
		t.Run(jobType, func(t *testing.T) {
			f := newTakeoverFixture(t, db)
			job := uuid.NewString()
			f.exec(t, `INSERT INTO background_jobs(id,user_id,job_type,status) VALUES($1,$2,$3,'running')`, job, f.owner, jobType)
			t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id=$1`, job) })
			if result := f.run(t, WorkshopTakeoverOptions{}); result.Skipped != WorkshopTakeoverDeferred || f.takenOver(t) {
				t.Fatalf("result %+v", result)
			}
			sweepWorkshopTakeovers(t, db)
			if f.pendingTakeoverJob(t) {
				t.Fatal("sweep started a job during a deferring job")
			}
			// A deferring job that starts between evaluation and commit.
			f.exec(t, `UPDATE background_jobs SET status='completed' WHERE id=$1`, job)
			result := f.run(t, WorkshopTakeoverOptions{beforeCommit: func() {
				f.exec(t, `UPDATE background_jobs SET status='running' WHERE id=$1`, job)
			}})
			if result.Skipped == "" || f.takenOver(t) {
				t.Fatalf("result %+v", result)
			}
			f.exec(t, `UPDATE background_jobs SET status='completed' WHERE id=$1`, job)
			if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
				t.Fatalf("after the job %+v", result)
			}
		})
	}
}

// A restore without a job row holds the restore mark: no process switches
// the account while it is held, also not one that evaluated before the
// mark was taken, and the mark is scoped to its account.
func TestWorkshopTakeoverDefersForRestoreMark(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	other := newTakeoverFixture(t, db)
	release, err := db.HoldWorkshopRestore(t.Context(), f.owner)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			release()
		}
	})
	if _, err := db.HoldWorkshopRestore(t.Context(), f.owner); !errors.Is(err, ErrWorkshopRestoreRunning) {
		t.Fatalf("second mark: %v", err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Skipped != WorkshopTakeoverDeferred || f.takenOver(t) {
		t.Fatalf("result %+v", result)
	}
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) {
		t.Fatal("sweep started a job during a marked restore")
	}
	if !other.pendingTakeoverJob(t) {
		t.Fatal("the mark held back another account")
	}
	if result := other.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("other account %+v", result)
	}
	release()
	released = true
	// A mark taken between evaluation and commit.
	var again func()
	result := f.run(t, WorkshopTakeoverOptions{beforeCommit: func() {
		if again, err = db.HoldWorkshopRestore(t.Context(), f.owner); err != nil {
			t.Error(err)
		}
	}})
	if again == nil {
		t.FailNow()
	}
	if result.Skipped != WorkshopTakeoverDeferred || f.takenOver(t) {
		again()
		t.Fatalf("mark before commit %+v", result)
	}
	again()
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("after the restore %+v", result)
	}
}

// A mark that was not taken returns no release function, and the account
// can be marked afterwards.
func TestHoldWorkshopRestoreFailures(t *testing.T) {
	db := mapLayerTestDB(t)
	if release, err := db.HoldWorkshopRestore(t.Context(), "no-uuid"); !errors.Is(err, ErrWorkshopTarget) || release != nil {
		t.Fatalf("invalid account: %v, release returned = %v", err, release != nil)
	}
	user := uuid.NewString()
	failing := &DB{Pool: testdb.OpenFailing(t, "pg_try_advisory_lock")}
	release, err := failing.HoldWorkshopRestore(t.Context(), user)
	if err == nil || errors.Is(err, ErrWorkshopRestoreRunning) || release != nil {
		t.Fatalf("failed lock statement: %v, release returned = %v", err, release != nil)
	}
	if release, err = db.HoldWorkshopRestore(t.Context(), user); err != nil {
		t.Fatalf("mark after the failed attempt: %v", err)
	}
	release()
}

// Accounts without activities or files switch as well: a later restore
// resets an empty switch, and other data needs no archive.
func TestWorkshopTakeoverSwitchesAccountsWithoutActivities(t *testing.T) {
	db := mapLayerTestDB(t)
	empty := takeoverFixture{db: db, owner: insertTestUser(t, db)}
	sweepWorkshopTakeovers(t, db)
	if !empty.pendingTakeoverJob(t) {
		t.Fatal("sweep left an empty account out")
	}
	if result := empty.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated || !empty.takenOver(t) {
		t.Fatalf("empty account %+v", result)
	}
	// There is nothing to report, also once the account has equipment.
	if s := empty.takeoverState(t); s.State != WorkshopTakeoverStateActivated || s.Reconciliation != nil {
		t.Fatalf("empty account state %+v", s)
	}
	owner := insertTestUser(t, db)
	insertGearForUsageTest(t, db, owner, "Spare")
	f := takeoverFixture{db: db, owner: owner}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated || !f.takenOver(t) {
		t.Fatalf("account with gear only %+v", result)
	}
	if s := f.takeoverState(t); s.Reconciliation == nil {
		t.Fatalf("account with gear only %+v", s)
	}
}

func TestWorkshopTakeoverErrorBackoff(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	for attempt := 1; attempt <= 3; attempt++ {
		if err := db.RecordWorkshopTakeoverFailure(ctx, f.owner, errors.New("synthetic failure")); err != nil {
			t.Fatal(err)
		}
		c, ok := f.check(t)
		want := time.Minute
		for range attempt - 1 {
			want *= 5
		}
		if !ok || c.outcome != WorkshopTakeoverError || c.attempts != attempt || c.retry == nil {
			t.Fatalf("attempt %d: %+v", attempt, c)
		}
		if wait := time.Until(*c.retry); wait < want-time.Minute || wait > want+time.Minute {
			t.Fatalf("attempt %d retries in %s, want about %s", attempt, wait, want)
		}
	}
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) {
		t.Fatal("sweep ignored the retry time")
	}
	f.exec(t, `UPDATE workshop_takeover_checks SET next_attempt_at=now()-interval '1 second' WHERE user_id=$1`, f.owner)
	sweepWorkshopTakeovers(t, db)
	if !f.pendingTakeoverJob(t) {
		t.Fatal("sweep left out a due retry")
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("retry %+v", result)
	}
	// A later failure report never replaces the switch.
	if err := db.RecordWorkshopTakeoverFailure(ctx, f.owner, errors.New("late failure")); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.check(t); c.outcome != WorkshopTakeoverActivated || c.attempts != 0 {
		t.Fatalf("check %+v", c)
	}
}

// A failure is reported to the administrators once and is not repeated
// until the equipment data or the server change.
func TestWorkshopTakeoverStopsAfterFailures(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	admin := insertTestUser(t, db)
	if _, err := db.Pool.Exec(ctx, `UPDATE users SET is_admin=true WHERE id=$1`, admin); err != nil {
		t.Fatal(err)
	}
	notified := func() (n int) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id=$1 AND data->>'key'='notifications.workshopTakeoverFailed'`, admin).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	due := func(f takeoverFixture, want bool) {
		t.Helper()
		f.exec(t, `DELETE FROM background_jobs WHERE user_id=$1`, f.owner)
		sweepWorkshopTakeovers(t, db)
		if got := f.pendingTakeoverJob(t); got != want {
			t.Fatalf("sweep started a job: %v, want %v", got, want)
		}
	}

	// Transient failures end after the last retry.
	f := newTakeoverFixture(t, db)
	for attempt := 1; attempt < workshopTakeoverAttempts; attempt++ {
		if result, err := db.failWorkshopTakeover(ctx, f.owner, "", context.DeadlineExceeded); err == nil || result.Outcome != WorkshopTakeoverError {
			t.Fatalf("attempt %d: %+v %v", attempt, result, err)
		}
	}
	if notified() != 0 {
		t.Fatal("reported a failure that is still retried")
	}
	if result, _ := db.failWorkshopTakeover(ctx, f.owner, "", context.DeadlineExceeded); result.Outcome != WorkshopTakeoverFailed || result.Reason != WorkshopTakeoverExhausted {
		t.Fatalf("last attempt %+v", result)
	}
	if s := f.takeoverState(t); s.State != WorkshopTakeoverStateFailed || s.Reason != WorkshopTakeoverExhausted || s.Attempts != workshopTakeoverAttempts || s.NextAttemptAt != nil {
		t.Fatalf("exhausted %+v", s)
	}
	due(f, false)

	// Any other failure stops at once and is not reported a second time.
	g := newTakeoverFixture(t, db)
	if result, _ := db.failWorkshopTakeover(ctx, g.owner, "", errors.New("synthetic failure")); result.Outcome != WorkshopTakeoverFailed || result.Reason != WorkshopTakeoverPermanent {
		t.Fatalf("permanent %+v", result)
	}
	if err := db.RecordWorkshopTakeoverFailure(ctx, g.owner, fmt.Errorf("%w: synthetic", ErrLeaseItemPanicked)); err != nil {
		t.Fatal(err)
	}
	if c, _ := g.check(t); c.outcome != WorkshopTakeoverFailed || c.retry != nil {
		t.Fatalf("panic %+v", c)
	}
	due(g, false)
	if n := notified(); n != 1 {
		t.Fatalf("%d notifications", n)
	}

	// Changed data and another build start the next evaluation.
	g.exec(t, `UPDATE gear SET name='Renamed' WHERE user_id=$1`, g.owner)
	due(g, true)
	f.exec(t, `UPDATE workshop_takeover_checks SET details='{"build":"older"}' WHERE user_id=$1`, f.owner)
	due(f, true)
	for _, x := range []takeoverFixture{f, g} {
		if result := x.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
			t.Fatalf("after the failure %+v", result)
		}
	}
	// A later failure is news again.
	if _, err := db.failWorkshopTakeover(ctx, newTakeoverFixture(t, db).owner, "", errors.New("synthetic failure")); err == nil || notified() != 2 {
		t.Fatalf("%d notifications: %v", notified(), err)
	}
}

// A blocked account without a recorded change is evaluated once.
func TestWorkshopTakeoverBlockedIsNotRepeated(t *testing.T) {
	db := mapLayerTestDB(t)
	f := takeoverFixture{db: db, owner: insertTestUser(t, db)}
	if _, err := db.storeWorkshopTakeover(t.Context(), f.owner, workshopTakeoverCheck{outcome: WorkshopTakeoverBlocked, reason: "blocking_issue", revision: "0"}); err != nil {
		t.Fatal(err)
	}
	sweepWorkshopTakeovers(t, db)
	if f.pendingTakeoverJob(t) {
		t.Fatal("sweep repeats a blocked account")
	}
}

func (f takeoverFixture) takeoverState(t *testing.T) *WorkshopTakeoverState {
	t.Helper()
	view, err := f.db.WorkshopView(t.Context(), f.owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if view.Takeover == nil {
		t.Fatal("view without takeover state")
	}
	return view.Takeover
}

func TestWorkshopTakeoverViewState(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	empty := takeoverFixture{db: db, owner: insertTestUser(t, db)}
	if s := empty.takeoverState(t); s.State != WorkshopTakeoverStateChecking {
		t.Fatalf("empty account %+v", s)
	}

	f := newTakeoverFixture(t, db)
	var checks, jobs int
	counts := func() (int, int) {
		var c, j int
		if err := db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM workshop_takeover_checks WHERE user_id=$1),
 (SELECT count(*) FROM background_jobs WHERE user_id=$1::text)`, f.owner).Scan(&c, &j); err != nil {
			t.Fatal(err)
		}
		return c, j
	}
	checks, jobs = counts()
	if s := f.takeoverState(t); s.State != WorkshopTakeoverStateChecking || s.Reason != "" || s.Reconciliation != nil {
		t.Fatalf("new account %+v", s)
	}
	// Reading the view starts and stores nothing.
	if c, j := counts(); c != checks || j != jobs {
		t.Fatalf("view wrote %d checks, %d jobs", c-checks, j-jobs)
	}

	part := f.overflowingTotals(t)
	f.run(t, WorkshopTakeoverOptions{})
	if s := f.takeoverState(t); s.State != WorkshopTakeoverStateUnbalanced || s.Reason != "balance_loss" || s.Metric == "" || s.CheckedAt == nil {
		t.Fatalf("unbalanced %+v", s)
	}
	// A change after the evaluation waits for the next one.
	f.exec(t, `UPDATE gear_components SET total_distance_m=0 WHERE id=$1`, part)
	if s := f.takeoverState(t); s.State != WorkshopTakeoverStateChecking {
		t.Fatalf("changed %+v", s)
	}
	if err := db.RecordWorkshopTakeoverFailure(ctx, f.owner, errors.New("synthetic failure")); err != nil {
		t.Fatal(err)
	}
	if s := f.takeoverState(t); s.State != WorkshopTakeoverStateRetrying || s.NextAttemptAt == nil || s.Attempts != 1 {
		t.Fatalf("retrying %+v", s)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	s := f.takeoverState(t)
	if s.State != WorkshopTakeoverStateActivated || s.Reconciliation == nil || s.Reconciliation.Before.Gear != 1 || s.Reconciliation.After.Parts != 2 || s.Reconciliation.At.IsZero() {
		t.Fatalf("activated %+v", s)
	}

	// A manual switch stores no reconciliation.
	manual := newTakeoverFixture(t, db)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO workshop_accounts(user_id) VALUES($1)`, manual.owner); err != nil {
		t.Fatal(err)
	}
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC().Truncate(time.Microsecond), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, manual.owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision, req.Digest = preview.Revision, preview.Digest
	if _, err := db.CommitWorkshop(ctx, manual.owner, req); err != nil {
		t.Fatal(err)
	}
	if s := manual.takeoverState(t); s.State != WorkshopTakeoverStateActivated || s.Reconciliation != nil {
		t.Fatalf("manual %+v", s)
	}
}

func TestWorkshopTakeoverStateJSON(t *testing.T) {
	raw, err := json.Marshal(WorkshopView{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["takeover"]; ok {
		t.Fatal("a view without state names the takeover")
	}
	raw, err = json.Marshal(WorkshopTakeoverState{State: WorkshopTakeoverStateChecking})
	if err != nil || string(raw) != `{"state":"checking"}` {
		t.Fatalf("minimal state %s: %v", raw, err)
	}
}

// Rides recorded before the takeover precede every dated status of their
// gear. That gap is no contradiction: the account switches without a
// review point per ride, and the rides keep counting.
func TestWorkshopTakeoverKeepsRecordedRidesOutOfReview(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	for days := range 3 {
		id := insertActivityForUsageTest(t, db, f.owner, f.gear, 8000, 40, 60, 10, 10)
		f.exec(t, `UPDATE activities SET started_at=now()-make_interval(days=>$2) WHERE id=$1`, id, days+2)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	view, err := db.WorkshopView(t.Context(), f.owner, WorkshopQuery{Section: "conflicts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if view.Counts.Conflicts != 0 || len(view.Conflicts) != 0 {
		t.Fatalf("recorded rides reported as conflicts: %d %+v", view.Counts.Conflicts, view.Conflicts)
	}
	items, err := db.WorkshopView(t.Context(), f.owner, WorkshopQuery{View: "inventory", Section: "items", Gear: f.gear, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items.Items {
		if item.Target.ID == f.gear && item.Totals[workshop.Uses].Value != 4 {
			t.Fatalf("gear uses %+v", item.Totals[workshop.Uses])
		}
	}
}

// Legacy part prices and service costs had no currency of their own; the
// old cost summary showed them in the gear's currency. With one currency
// in the whole account the takeover books them in it, at the only gear the
// part was ever recorded at, or as stock, and records that.
func TestWorkshopTakeoverCompletesLegacyAmounts(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	var chain, spare string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at,purchase_price,purchase_date)
 VALUES($1,$2,'Chain','bike.chain','active',now()-interval '30 days',39.90,current_date-40) RETURNING id`, f.owner, f.gear).Scan(&chain); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status,purchase_price,purchase_date)
 VALUES($1,'Spare tyre','bike.tire','stored',64.90,current_date-20) RETURNING id`, f.owner).Scan(&spare); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO gear_service_events(component_id,performed_at,description,cost) VALUES($1,now()-interval '10 days','Waxed',8.50)`, chain)

	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	costs, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "costs"})
	if err != nil {
		t.Fatal(err)
	}
	if len(costs.Costs.Issues) != 0 || len(costs.Costs.Totals) != 1 || costs.Costs.Totals[0].Currency != "EUR" || costs.Costs.Totals[0].Amount != "113.3" {
		t.Fatalf("costs %+v", costs.Costs.CostReport)
	}
	for _, p := range costs.Costs.Postings {
		if p.Target.ID == spare && !p.Storage || p.Target.ID == chain && p.PayerGearID != f.gear {
			t.Fatalf("payer %+v", p)
		}
	}
	legacy, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(legacy.LegacyConflicts, func(c workshop.LegacyConflict) bool { return c.Code == "cost_currency" || c.Code == "cost_review" }) {
		t.Fatalf("completed amounts still under review: %+v", legacy.LegacyConflicts)
	}
	s := f.takeoverState(t)
	if c := s.Reconciliation.Costs; c == nil || c.Currency != "EUR" || c.CurrencyAmounts != 3 || c.GearPayers != 2 || c.StockPayers != 1 ||
		s.Reconciliation.Before.UnknownCurrency != 3 || s.Reconciliation.After.UnknownCurrency != 0 {
		t.Fatalf("reconciliation %+v costs %+v", s.Reconciliation, s.Reconciliation.Costs)
	}
}

// A second currency in the account leaves the legacy amounts open, one
// review point per amount, all with the same cause.
func TestWorkshopTakeoverLeavesAmountsOpenWithTwoCurrencies(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	other := insertGearForUsageTest(t, db, f.owner, "Travel")
	f.exec(t, `UPDATE gear SET currency='CHF' WHERE id=$1`, other)
	f.exec(t, `INSERT INTO gear_components(user_id,gear_id,name,type,status,purchase_price,purchase_date)
 VALUES($1,$2,'Chain','bike.chain','active',39.90,current_date-40)`, f.owner, f.gear)
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	legacy, err := db.WorkshopView(t.Context(), f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(legacy.LegacyConflicts, func(c workshop.LegacyConflict) bool { return c.Code == "cost_currency" }) {
		t.Fatalf("open currency missing: %+v", legacy.LegacyConflicts)
	}
	if s := f.takeoverState(t); s.Reconciliation.Costs == nil || s.Reconciliation.Costs.CurrencyAmounts != 0 || s.Reconciliation.Costs.GearPayers != 1 {
		t.Fatalf("costs %+v", s.Reconciliation.Costs)
	}
}

// A stored total that is no valid count, here a negative distance that the
// legacy part form cannot correct, does not hold the account back. The
// takeover leaves the value unknown and keeps a review point for the part
// and metric until a counter reading is recorded.
func TestWorkshopTakeoverInvalidTotalAsksForAReading(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	var chain string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at,total_distance_m)
 VALUES($1,$2,'Broken chain','bike.chain','active',now()-interval '30 days',-1500) RETURNING id`, f.owner, f.gear).Scan(&chain); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated || !f.takenOver(t) {
		t.Fatalf("result %+v", result)
	}
	target := workshop.Target{Kind: workshop.PartTarget, ID: chain}
	open := func() []workshop.LegacyConflict {
		t.Helper()
		v, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Part: chain, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		var out []workshop.LegacyConflict
		for _, c := range v.LegacyConflicts {
			if c.Code == workshop.LegacyInvalidTotal {
				out = append(out, c)
			}
		}
		return out
	}
	points := open()
	if len(points) != 1 || points[0].Target != target || points[0].Metric != workshop.DistanceM {
		t.Fatalf("review points %+v", points)
	}
	s := f.takeoverState(t)
	if s.State != WorkshopTakeoverStateActivated || s.Reconciliation == nil || !slices.ContainsFunc(s.Reconciliation.Explanations, func(e workshop.LegacyExplanation) bool {
		return e.Code == workshop.LegacyInvalidTotalRemoved && e.Scope == workshop.PartTarget && e.Metric == workshop.DistanceM
	}) {
		t.Fatalf("state %+v", s)
	}

	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	req := WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
		{Kind: "opening", At: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond), Target: WorkshopRef{Kind: "part", ID: chain}, Data: json.RawMessage(`{"balances":{"distance_m":420000},"estimated":true}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, f.owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision, req.Digest = preview.Revision, preview.Digest
	if _, err := db.CommitWorkshop(ctx, f.owner, req); err != nil {
		t.Fatal(err)
	}
	if points := open(); len(points) != 0 {
		t.Fatalf("still open after the reading: %+v", points)
	}
}

// A takeover that waits names the gear or part behind its cause, so that
// the notice can link to it.
func TestWorkshopTakeoverStateNamesAffectedItems(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	// Of two totals that overflow together, the later one in ID order
	// is named.
	var chain string
	for range 2 {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at,total_distance_m)
 VALUES($1,$2,'Broken chain','bike.chain','active',now()-interval '30 days',1e308) RETURNING id`, f.owner, f.gear).Scan(&id); err != nil {
			t.Fatal(err)
		}
		chain = max(chain, id)
	}
	f.run(t, WorkshopTakeoverOptions{})
	s := f.takeoverState(t)
	if s.State != WorkshopTakeoverStateUnbalanced || len(s.Items) != 1 {
		t.Fatalf("unbalanced %+v", s)
	}
	if item := s.Items[0]; item.Target != (workshop.Target{Kind: workshop.PartTarget, ID: chain}) || item.Code != "balance_loss" ||
		item.Metric != "distance_m" || item.Name != "Broken chain" || item.GearID != f.gear || item.GearName != "Tour" {
		t.Fatalf("item %+v", item)
	}

	// Nothing in the older records blocks a takeover any more; a build that
	// refuses one still names the part.
	b := newTakeoverFixture(t, db)
	var tyre string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at)
 VALUES($1,$2,'Tyre','bike.tire','active',now()-interval '30 days') RETURNING id`, b.owner, b.gear).Scan(&tyre); err != nil {
		t.Fatal(err)
	}
	var revision string
	if err := db.Pool.QueryRow(ctx, `SELECT revision::text FROM workshop_accounts WHERE user_id=$1`, b.owner).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := db.storeWorkshopTakeover(ctx, b.owner, workshopTakeoverCheck{outcome: WorkshopTakeoverBlocked, reason: "blocking_issue", revision: revision,
		details: map[string]any{"codes": []string{"invalidParent"}, "items": []workshopTakeoverItem{{Kind: workshop.PartTarget, ID: tyre, Code: "invalidParent"}}}}); err != nil {
		t.Fatal(err)
	}
	s = b.takeoverState(t)
	if s.State != WorkshopTakeoverStateBlocked || len(s.Items) != 1 || s.Items[0].Target.ID != tyre || s.Items[0].Name != "Tyre" || s.Items[0].GearName != "Tour" ||
		!slices.Equal(s.Codes, []string{"invalidParent"}) {
		t.Fatalf("blocked %+v", s)
	}
}

// A legacy chain rotation keeps its group. The swap time of the legacy
// rotation splits the use of both chains: the first chain rode until the
// swap and is in reserve since, the second rides since. Their legacy
// totals, which counted every ride on the gear for both, are an explained
// double count, not an opening.
func TestWorkshopTakeoverCarriesLegacyChainRotation(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	ride := func(days int, distance float64) {
		id := insertActivityForUsageTest(t, db, f.owner, f.gear, distance, 40, 60, 10, 10)
		f.exec(t, `UPDATE activities SET started_at=now()-make_interval(days=>$2) WHERE id=$1`, id, days)
	}
	ride(50, 1000)
	ride(40, 2000)
	ride(20, 4000)
	chain := func(name string) string {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at)
 VALUES($1,$2,$3,'bike.chain','active',now()-interval '60 days') RETURNING id`, f.owner, f.gear, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := chain("Chain A"), chain("Chain B")
	var group string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains') RETURNING id`, f.owner, f.gear).Scan(&group); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,last_swapped_at)
 VALUES($1,$2,1,false,now()-interval '30 days'),($1,$3,2,true,NULL)`, group, a, b)
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, f.gear); err != nil {
		t.Fatal(err)
	}

	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "inventory", Section: "items", Gear: f.gear, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Rotations) != 1 || !slices.Equal(view.Rotations[0].MemberIDs, []string{a, b}) || view.Rotations[0].Position != "chain" {
		t.Fatalf("rotations %+v", view.Rotations)
	}
	rows := map[string]WorkshopRow{}
	for _, row := range view.Items {
		rows[row.Target.ID] = row
	}
	// The fixture ride an hour ago is on chain B as well.
	if got := rows[a].Totals[workshop.DistanceM]; got.Value != 3000 || !got.Complete {
		t.Fatalf("chain A %+v", got)
	}
	if got := rows[b].Totals[workshop.DistanceM]; got.Value != 16000 || !got.Complete {
		t.Fatalf("chain B %+v", got)
	}
	if rows[a].Today.State != "stored" || !rows[a].Today.Free || rows[b].Today.State != "mounted" || rows[b].Today.Position != "chain" {
		t.Fatalf("today A %+v B %+v", rows[a].Today, rows[b].Today)
	}
	legacy, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(legacy.LegacyConflicts, func(c workshop.LegacyConflict) bool {
		return strings.HasPrefix(c.Code, "rotation_") || c.Code == "balance_conflict"
	}) {
		t.Fatalf("rotation under review: %+v", legacy.LegacyConflicts)
	}
	s := f.takeoverState(t)
	if r := s.Reconciliation; r == nil || r.Templates == 0 || r.Before.PartUsage[workshop.DistanceM] != 38000 || r.After.PartUsage[workshop.DistanceM] != 19000 {
		t.Fatalf("reconciliation %+v", s.Reconciliation)
	}
	// The report names the cause of each changed total, adding up to it.
	sums := map[string]float64{}
	for _, e := range s.Reconciliation.Explanations {
		sums[e.Scope+"/"+string(e.Metric)] += e.Delta
		if e.Scope == workshop.PartTarget && e.Metric == workshop.DistanceM && (e.Code != workshop.LegacyRotationDoubleCount || e.Delta != -19000 || e.Count != 2) {
			t.Fatalf("explanation %+v", e)
		}
	}
	r := s.Reconciliation
	for metric, before := range r.Before.PartUsage {
		if r.After.PartUsage[metric]-before != sums[workshop.PartTarget+"/"+string(metric)] {
			t.Fatalf("part %s: %v -> %v explained %v", metric, before, r.After.PartUsage[metric], r.Explanations)
		}
	}
	for metric, before := range r.Before.GearUsage {
		if r.After.GearUsage[metric]-before != sums[workshop.GearTarget+"/"+string(metric)] {
			t.Fatalf("gear %s: %v -> %v explained %v", metric, before, r.After.GearUsage[metric], r.Explanations)
		}
	}
	if sums[workshop.PartTarget+"/"+string(workshop.DistanceM)] != -19000 {
		t.Fatalf("explanations %+v", r.Explanations)
	}
}

// A bike that receives the bike layout for its chain rotation keeps its
// other parts in place: the takeover gives each the position its type or
// recorded side decides and lists the bike once for the rest. A part the
// layout has no position for, such as a dropper post, is neither placed nor
// left open. A spare tyre then replaces a mounted one without asking for a
// position.
func TestWorkshopTakeoverPlacesChildrenOfInferredLayout(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	part := func(name, typ, status string, parent any, attributes string) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,parent_component_id,name,type,type_key,status,installed_at,attributes)
 VALUES($1,$2,$3,$4,$5,$5,$6,now()-interval '60 days',$7::jsonb) RETURNING id`, f.owner, f.gear, parent, name, typ, status, attributes).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := part("Chain A", "bike.chain", "active", nil, `{}`), part("Chain B", "bike.chain", "active", nil, `{}`)
	var group string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains') RETURNING id`, f.owner, f.gear).Scan(&group); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,last_swapped_at)
 VALUES($1,$2,1,false,now()-interval '30 days'),($1,$3,2,true,NULL)`, group, a, b)
	front, rear := part("Wheel 1", "bike.wheel", "active", nil, `{}`), part("Wheel 2", "bike.wheel", "active", nil, `{}`)
	tire := part("Tyre 1", "bike.tire", "active", front, `{}`)
	part("Tyre 2", "bike.tire", "active", rear, `{}`)
	pads := part("Pads", "bike.brake_pads", "active", nil, `{"position.front_rear":"rear"}`)
	brake := part("Brake", "bike.brake", "active", nil, `{}`)
	fork := part("Fork", "bike.fork", "active", nil, `{}`)
	dropper := part("Dropper", "bike.dropper_post", "active", nil, `{}`)
	spare := part("Spare tyre", "bike.tire", "stored", nil, `{}`)
	part("Sealant", "bike.tubeless_sealant", "active", tire, `{}`)
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, f.gear); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	// The report counts the positions given and left open, and the fill
	// that stayed in its tyre.
	if r := f.takeoverState(t).Reconciliation; r == nil || r.Positions == nil || *r.Positions != (workshop.LegacyPositions{Placed: 4, Open: 3}) ||
		r.Fills == nil || *r.Fills != (workshop.LegacyFills{Count: 1, InAssembly: 1}) {
		t.Fatalf("reconciliation %+v", r)
	}
	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "inventory", Section: "items", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	slots := map[string]string{}
	var open []string
	for _, row := range view.Items {
		slots[row.Target.ID] = row.Today.Slot
		if row.Today.NeedsPosition {
			open = append(open, row.Target.ID)
		}
	}
	slices.Sort(open)
	if expected := []string{front, rear, brake}; !slices.Equal(open, slices.Sorted(slices.Values(expected))) {
		t.Errorf("parts that need a position %v, want %v", open, expected)
	}
	want := map[string]string{a: "", b: "chain", tire: "tire", pads: "pads_rear", fork: "fork", front: "", rear: "", brake: "", dropper: ""}
	for id, slot := range want {
		if slots[id] != slot {
			t.Errorf("part %s in %q, want %q", id, slots[id], slot)
		}
	}
	legacy, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var cases []workshop.LegacyConflict
	for _, c := range legacy.LegacyConflicts {
		if c.Code == workshop.LegacyPositionsUnresolved {
			cases = append(cases, c)
		}
	}
	if len(cases) != 1 || cases[0].Target != workshopGear(f.gear) {
		t.Fatalf("position cases %+v", legacy.LegacyConflicts)
	}

	// The takeover instant is the latest legacy change; work follows it.
	at := time.Now().UTC()
	moves, _ := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: spare, ParentID: front, Slot: "tire"}, {PartID: tire}}})
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision,
		Changes: []WorkshopChange{{Kind: "move", At: at, Order: 1, Target: WorkshopRef{Kind: "part", ID: spare}, Data: moves}}}
	preview, err := db.PreviewWorkshop(ctx, f.owner, r)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range preview.Issues {
		if issue.Severity == "blocking" {
			t.Fatalf("swap blocked %+v", preview.Issues)
		}
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, f.owner, r); err != nil {
		t.Fatalf("swap: %v %+v", err, preview.Issues)
	}
	// Placing the open parts ends the review point.
	if view, err = db.WorkshopView(ctx, f.owner, WorkshopQuery{}); err != nil {
		t.Fatal(err)
	}
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision}
	moves, _ = json.Marshal(workshop.Effects{Moves: []workshop.Move{
		{PartID: front, GearID: f.gear, Slot: "wheel_front"}, {PartID: rear, GearID: f.gear, Slot: "wheel_rear"},
		{PartID: brake, GearID: f.gear, Slot: "brake_rear"},
	}})
	r.Changes = []WorkshopChange{{Kind: "move", At: time.Now().UTC(), Order: 1, Target: WorkshopRef{Kind: "part", ID: front}, Data: moves}}
	if preview, err = db.PreviewWorkshop(ctx, f.owner, r); err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, f.owner, r); err != nil {
		t.Fatalf("place: %v %+v", err, preview.Issues)
	}
	if legacy, err = db.WorkshopView(ctx, f.owner, WorkshopQuery{Section: "legacyConflicts", Limit: 50}); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(legacy.LegacyConflicts, func(c workshop.LegacyConflict) bool { return c.Code == workshop.LegacyPositionsUnresolved }) {
		t.Fatalf("placed parts still listed %+v", legacy.LegacyConflicts)
	}
}

// A service carried over from the previous records belongs to its part's
// history: the part view lists it with its cost, also when the part was
// opened from its gear.
func TestWorkshopTakeoverKeepsLegacyServiceOnPart(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	var fork string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,type_key,status,installed_at)
 VALUES($1,$2,'Fork','bike.fork','bike.fork','active',now()-interval '400 days') RETURNING id`, f.owner, f.gear).Scan(&fork); err != nil {
		t.Fatal(err)
	}
	service := uuid.NewString()
	f.exec(t, `INSERT INTO gear_service_events(id,component_id,performed_at,notes,cost) VALUES($1,$2,now()-interval '100 days','Lower legs',89)`, service, fork)
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, f.gear); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	for _, gear := range []string{"", f.gear} {
		q := WorkshopQuery{View: "part", Part: fork, Gear: gear, Section: "events", Limit: 50}
		view, err := db.WorkshopView(ctx, f.owner, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Events) != 1 || !view.Events[0].Legacy || view.Events[0].Target != workshopPart(fork) || view.Events[0].Notes != "Lower legs" {
			t.Fatalf("gear %q: events %+v", gear, view.Events)
		}
		id := view.Events[0].ID
		q.View, q.Section = "costs", "items"
		if view, err = db.WorkshopView(ctx, f.owner, q); err != nil {
			t.Fatal(err)
		}
		if view.Costs == nil || !slices.ContainsFunc(view.Costs.Postings, func(p workshop.CostPosting) bool { return p.ServiceID == id && p.Amount == "89" }) {
			t.Fatalf("gear %q: costs %+v", gear, view.Costs)
		}
		// The imported entry can be off the page of loaded events, so the bookings name it themselves.
		if !slices.Equal(view.Costs.LegacyServices, []string{id}) {
			t.Fatalf("gear %q: imported services %v", gear, view.Costs.LegacyServices)
		}
	}
}

// An active legacy part without a proven mount is neither mounted nor a
// spare: its gear stays as a hint. A proven mount and a part recorded in
// storage keep their state, and recording the place settles the question.
func TestWorkshopTakeoverKeepsUnprovenPartsAtTheirGear(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	add := func(name, status string, dated bool) string {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,status,installed_at)
 VALUES($1,CASE WHEN $4='stored' THEN NULL ELSE $2::uuid END,$3,'bike.chain',$4,CASE WHEN $5 THEN now()-interval '30 days' END) RETURNING id`,
			f.owner, f.gear, name, status, dated).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	unproven, proven, stored := add("Unproven", "active", false), add("Proven", "active", true), add("Stored", "stored", false)
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	today := func() (map[string]WorkshopLocation, map[string]int) {
		t.Helper()
		view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{Kind: workshop.PartTarget})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]WorkshopLocation{}
		for _, row := range view.Items {
			out[row.Target.ID] = row.Today
		}
		return out, view.StatusCounts
	}
	presumed := func() []string {
		t.Helper()
		view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "equipment", Gear: f.gear, Mount: "presumed"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, row := range view.Items {
			out = append(out, row.Target.ID)
		}
		return out
	}
	rows, counts := today()
	if at := rows[unproven]; at.State != workshop.StatusUnknown || at.Free || at.GearID != "" || at.PresumedGearID != f.gear {
		t.Fatalf("unproven %+v", at)
	}
	if at := rows[proven]; at.State != workshop.StatusMounted || at.GearID != f.gear || at.PresumedGearID != "" {
		t.Fatalf("proven %+v", at)
	}
	if at := rows[stored]; at.State != workshop.StatusStored || !at.Free || at.PresumedGearID != "" {
		t.Fatalf("stored %+v", at)
	}
	if counts["available"] != 1 || counts[workshop.StatusUnknown] != 1 {
		t.Fatalf("counts %+v", counts)
	}
	if got := presumed(); !slices.Equal(got, []string{unproven}) {
		t.Fatalf("presumed %v", got)
	}
	if err := db.UpdateComponentStatus(ctx, unproven, f.owner, workshop.StatusStored); err != nil {
		t.Fatal(err)
	}
	if rows, _ = today(); !rows[unproven].Free || len(presumed()) != 0 {
		t.Fatalf("settled %+v", rows[unproven])
	}
}
