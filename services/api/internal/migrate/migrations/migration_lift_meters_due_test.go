package migrations_test

import "testing"

// The meters of every stored lift ride are due after the migration, and so are
// those of a ride that a process of an older version adds. Nothing else about
// the rides changes.
func TestMigration_LiftMetersDue(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	ride := func(hours int) {
		t.Helper()
		exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, confirmed)
			VALUES ($1, now() + make_interval(hours => $2), now() + make_interval(hours => $2, mins => 5), 300, 120, 0, true)`, f.activityA, hours)
	}
	up, down := migrationSQLFilesByTopic(t, "lift_meters_due")
	exec(down)
	ride(0)
	exec(up)
	exec(down)
	exec(up)
	ride(1)
	var due int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND meters_due_at <= now() AND confirmed AND ascent_m = 120 AND duration_s = 300`, f.activityA).Scan(&due); err != nil || due != 2 {
		t.Errorf("%d of 2 rides due, %v", due, err)
	}
}
