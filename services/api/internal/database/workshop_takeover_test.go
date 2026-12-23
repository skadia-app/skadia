package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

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
	for _, lock := range []string{"pg_advisory_xact_lock", "pg_advisory_xact_lock_shared"} {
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
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
				t.Fatalf("after the lock %+v", result)
			}
		})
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
	var params WorkshopTakeoverJobParams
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
