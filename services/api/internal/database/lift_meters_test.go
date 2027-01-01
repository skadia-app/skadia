package database_test

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Due meters are claimed once, and again later if nobody finished them. An
// activity that is being imported and the account of a deleted user wait.
func TestClaimLiftMeters(t *testing.T) {
	fx := newLiftDedupFixture(t)
	db := &database.DB{Pool: fx.pool}
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := fx.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	claimed := func() bool {
		t.Helper()
		id, err := db.ClaimLiftMeters(ctx, fx.userID)
		if err != nil || (id != "" && id != fx.activityID) {
			t.Fatalf("claim = %q, %v", id, err)
		}
		return id != ""
	}
	started := func() bool {
		t.Helper()
		users, err := db.UsersWithPendingDerivedRecompute(ctx, database.JobTypeStreamRecompute)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(users, fx.userID)
	}
	if claimed() || started() {
		t.Fatal("work without lifts")
	}
	fx.liftCandidate(t, fx.activityID, 1, nil, "heuristic", true, false, 60, 20, 0.0, 200.0)

	exec(`UPDATE activities SET import_pending_hash = 'synthetic' WHERE id = $1`, fx.activityID)
	if started() || claimed() {
		t.Error("the job takes an activity that is being imported")
	}
	exec(`UPDATE activities SET import_pending_hash = NULL WHERE id = $1`, fx.activityID)
	exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, fx.userID)
	if started() {
		t.Error("a job for a deleted account")
	}
	exec(`UPDATE users SET deleted_at = NULL WHERE id = $1`, fx.userID)

	if !started() || !claimed() {
		t.Fatal("the ride is not due")
	}
	if claimed() || started() {
		t.Error("claimed twice")
	}
	exec(`UPDATE activity_lift_candidates SET meters_due_at = now() WHERE activity_id = $1`, fx.activityID)
	if !started() || !claimed() {
		t.Error("an unfinished claim never comes back")
	}

	// While a detection replaces the rides, they stay due.
	lock, err := db.TryLiftLock(ctx, fx.activityID, time.Second)
	if err != nil || lock == nil {
		t.Fatalf("lift lock = %v, %v", lock, err)
	}
	err = db.RecomputeLiftMeters(ctx, fx.userID, fx.activityID)
	lock.Unlock()
	var due bool
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.pool.QueryRow(ctx, `SELECT meters_due_at IS NOT NULL FROM activity_lift_candidates WHERE activity_id = $1`, fx.activityID).Scan(&due); err != nil || !due {
		t.Errorf("due = %t, %v", due, err)
	}

	// Without a recording the meters stay, and the work is done.
	if err := db.RecomputeLiftMeters(ctx, fx.userID, fx.activityID); err != nil {
		t.Fatal(err)
	}
	var ascent float64
	if err := fx.pool.QueryRow(ctx, `SELECT meters_due_at IS NOT NULL, ascent_m FROM activity_lift_candidates WHERE activity_id = $1`, fx.activityID).Scan(&due, &ascent); err != nil || due || ascent != 20 {
		t.Errorf("due = %t, %.0f m, %v; want done with 20 m", due, ascent, err)
	}
}
