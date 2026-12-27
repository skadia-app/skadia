package database

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSportChangeVersionOwnerAndDeletion(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	_, foreign := activitiesParentTestDB(t)
	a, b := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(ctx, user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	choose := func(tuple RecordingGroupSportTuple, want int) {
		t.Helper()
		changed, err := db.SetRecordingGroupSportType(ctx, user, group.ID, tuple)
		if err != nil || len(changed) != want {
			t.Fatalf("queued %v, want %d: %v", changed, want, err)
		}
	}
	choose(RecordingGroupSportTuple{SportType: "walking"}, 2)
	choose(RecordingGroupSportTuple{SportType: "running"}, 2)
	choose(RecordingGroupSportTuple{SportType: "running"}, 0)
	if item, err := db.ClaimSportChange(ctx, foreign, a); err != nil || item != nil {
		t.Fatalf("other owner: %v %v", item, err)
	}
	old, err := db.ClaimSportChange(ctx, user, a)
	if err != nil || old == nil || !old.MovingTime {
		t.Fatalf("old choice: %+v %v", old, err)
	}
	choose(RecordingGroupSportTuple{IsIndoor: new(true)}, 2)
	current, err := db.GetActivity(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishSportChange(ctx, old, current); err != nil {
		t.Fatal(err)
	}
	next, err := db.ClaimSportChange(ctx, user, a)
	if err != nil || next == nil || next.Version == old.Version || !next.MovingTime {
		t.Fatalf("new choice lost: %+v %v", next, err)
	}
	if err := db.FinishSportChange(ctx, next, current); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM activities WHERE id=$1`, b); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activity_sport_changes WHERE activity_id IN ($1,$2)`, a, b).Scan(&left); err != nil || left != 0 {
		t.Fatalf("pending after success and deletion: %d %v", left, err)
	}
}

func TestSportChangeConcurrentClaimsAndBackoff(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	a, b := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(ctx, user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetRecordingGroupSportType(ctx, user, group.ID, RecordingGroupSportTuple{IsVirtual: new(true)}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	claims := make(chan *SportChange, 2)
	for range 2 {
		wg.Go(func() {
			c, err := db.ClaimSportChange(ctx, user, a)
			if err != nil {
				t.Error(err)
			}
			if c != nil {
				claims <- c
			}
		})
	}
	wg.Wait()
	if len(claims) != 1 {
		t.Fatalf("workers claimed %d versions", len(claims))
	}
	claimed := <-claims
	if claimed.MovingTime {
		t.Fatal("modifier alone requested a new time")
	}
	c, err := db.ClaimSportChange(ctx, user, "")
	if err != nil || c == nil || c.ActivityID != b {
		t.Fatalf("next recording: %+v %v", c, err)
	}
	for attempt := 1; attempt <= 11; attempt++ {
		if err := db.DelaySportChange(ctx, user, claimed, true); err != nil {
			t.Fatal(err)
		}
		wait := leaseJobBackoff(attempt)
		if attempt >= 10 {
			wait = 24 * time.Hour
		}
		var ok bool
		err := db.Pool.QueryRow(ctx, `SELECT attempts=$3 AND crashes=0 AND abs(extract(epoch FROM retry_at - now()) - $2::float8)<5
			FROM activity_sport_changes WHERE activity_id=$1`, a, wait.Seconds(), attempt).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("attempt %d did not back off: %v", attempt, err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE activity_sport_changes SET retry_at=now() WHERE activity_id=$1`, a); err != nil {
			t.Fatal(err)
		}
		if claimed, err = db.ClaimSportChange(ctx, user, a); err != nil || claimed == nil {
			t.Fatalf("attempt %d: %v %v", attempt, claimed, err)
		}
	}
}

// Simulate processes disappearing between claiming one activity and
// recording its outcome. Intervening jobs can still finish other work.
func TestSportChangeCrashDelaySurvivesJobs(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	a, b := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(ctx, user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	choose := func(sport string) {
		t.Helper()
		if _, err := db.SetRecordingGroupSportType(ctx, user, group.ID, RecordingGroupSportTuple{SportType: sport}); err != nil {
			t.Fatal(err)
		}
	}
	choose("walking")
	claim := func(id string) *SportChange {
		t.Helper()
		c, err := db.ClaimSportChange(ctx, user, id)
		if err != nil || c == nil {
			t.Fatalf("claim %s: %v %v", id, c, err)
		}
		return c
	}
	due := func() {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, "UPDATE activity_sport_changes SET retry_at=now() WHERE activity_id=$1", a); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= LeaseJobMaxCrashes; i++ {
		if started, err := db.InsertSportChangeJob(ctx, user); err != nil || !started {
			t.Fatalf("start %d: %v", i, err)
		}
		job, err := db.ClaimUserLeaseJob(ctx, "worker", user, []string{JobTypeSportChanges}, time.Minute)
		if err != nil || job == nil {
			t.Fatalf("job %d: %v", i, err)
		}
		due()
		claim(a) // no completion of this recording
		if i == 2 {
			other := claim("")
			if other.ActivityID != b {
				t.Fatal("abandoned activity held up other work")
			}
			act, err := db.GetActivity(ctx, b)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.FinishSportChange(ctx, other, act); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.CompleteLeaseJob(ctx, job.ID, "worker", LeaseJobCompletion{}); err != nil {
			t.Fatal(err)
		}
	}
	var held bool
	err = db.Pool.QueryRow(ctx, `SELECT attempts=0 AND crashes=$2 AND retry_at > now()+$3::interval
		FROM activity_sport_changes WHERE activity_id=$1`, a, LeaseJobMaxCrashes, trackRebuildCrashDelay-time.Minute).Scan(&held)
	if err != nil || !held {
		t.Fatalf("missing crash delay: %v", err)
	}
	due()
	c := claim(a)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.DelaySportChange(canceled, user, c, false); err != nil {
		t.Fatal(err)
	}
	assertReset := func() {
		t.Helper()
		var reset bool
		err := db.Pool.QueryRow(ctx, `SELECT attempts=0 AND crashes=0 AND claim_id IS NULL
			FROM activity_sport_changes WHERE activity_id=$1`, a).Scan(&reset)
		if err != nil || !reset {
			t.Fatalf("claim still active: %v", err)
		}
	}
	assertReset()
	due()
	claim(a)
	choose("running")
	assertReset()
}

func TestSportChangeWaitsForAccountAndImport(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	a, b := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(ctx, user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetRecordingGroupSportType(ctx, user, group.ID, RecordingGroupSportTuple{SportType: "walking"}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		query, id string
		want      int64
	}{
		{"UPDATE users SET deleted_at=now() WHERE id=$1", user, 0},
		{"UPDATE activities SET import_pending_hash='pending' WHERE id=$1", a, 0},
		{"UPDATE users SET deleted_at=NULL WHERE id=$1", user, 1},
		{"UPDATE activities SET import_pending_hash=NULL WHERE id=$1", a, 2},
	} {
		if _, err := db.Pool.Exec(ctx, step.query, step.id); err != nil {
			t.Fatal(err)
		}
		if n, err := db.CountSportChanges(ctx, user); err != nil || n != step.want {
			t.Fatalf("%s: %d pending, want %d: %v", step.query, n, step.want, err)
		}
		if step.want < 2 {
			if c, err := db.ClaimSportChange(ctx, user, a); err != nil || c != nil {
				t.Fatalf("claimed unavailable activity: %v %v", c, err)
			}
		}
	}
}

func TestSportChoiceBusyLeavesNoChange(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	a, b := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(ctx, user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	busy := func(t *testing.T) {
		t.Helper()
		if _, err := db.SetRecordingGroupSportType(ctx, user, group.ID, RecordingGroupSportTuple{SportType: "running"}); !errors.Is(err, ErrFusionOperationInProgress) {
			t.Fatalf("busy: %v", err)
		}
		if n, err := db.CountSportChanges(ctx, user); err != nil || n != 0 {
			t.Fatalf("pending: %d %v", n, err)
		}
	}
	for name, lock := range map[string]func(pgx.Tx) error{
		"tags":   func(tx pgx.Tx) error { return LockUserTagAutomationLifecycleTx(ctx, tx, user) },
		"fusion": func(tx pgx.Tx) error { return requireFusionLockTx(ctx, tx, user) },
		"group": func(tx pgx.Tx) error {
			return lockOwnedRecordingGroupsTx(ctx, tx, user, []string{group.ID}, "FOR UPDATE")
		},
		"activity": func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT FROM activities WHERE id=$1 FOR UPDATE`, b)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			if err := lock(tx); err != nil {
				t.Fatal(err)
			}
			busy(t)
		})
	}
	release, err := db.HoldWorkshopRestore(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	busy(t)
}

func TestSportChangeRollbackAndLockedRequest(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	a, b := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(ctx, user, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	choice := RecordingGroupSportTuple{SportType: "walking"}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := LockSportChoiceTx(ctx, tx, user); err != nil {
		t.Fatal(err)
	}
	if err := requireFusionLockTx(ctx, tx, user); err != nil {
		t.Fatal(err)
	}
	if err := lockOwnedRecordingGroupAndMembersTx(ctx, tx, user, group.ID, false); err != nil {
		t.Fatal(err)
	}
	if ids, err := db.SetRecordingGroupSportTypeTx(ctx, tx, group.ID, choice); err != nil || len(ids) != 2 {
		t.Fatalf("write: %v %v", ids, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := db.CountSportChanges(ctx, user); err != nil || n != 0 {
		t.Fatalf("work survived rollback: %d %v", n, err)
	}
	act, err := db.GetActivity(ctx, a)
	if err != nil || act.SportType != "cycling" {
		t.Fatalf("choice survived rollback: %v", err)
	}
	if _, err := db.SetRecordingGroupSportType(ctx, user, group.ID, choice); err != nil {
		t.Fatal(err)
	}
	locked, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(ctx) //nolint:errcheck
	if _, err := locked.Exec(ctx, `SELECT FROM activity_sport_changes WHERE activity_id=$1 FOR UPDATE`, a); err != nil {
		t.Fatal(err)
	}
	claimCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := db.ClaimSportChange(claimCtx, user, "")
	if err != nil || c == nil || c.ActivityID != b {
		t.Fatalf("blocked behind locked request: %+v %v", c, err)
	}
}
