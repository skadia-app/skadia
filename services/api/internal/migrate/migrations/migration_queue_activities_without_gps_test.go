package migrations_test

import "testing"

func TestMigration_QueueActivitiesWithoutGPS(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var waiting string
	if err := tx.QueryRow(ctx, `INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'cycling', now()) RETURNING id`, f.userA).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE activities SET has_gps = true WHERE id = $1`, f.activityB)
	exec(`DELETE FROM activity_derived_recompute_queue`)
	// A request that waits already keeps its priority and its track rebuild, but
	// not the wait after a failure.
	exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk, attempts, recompute_derived, recheck_totals, rebuild_track_at, retry_at, requested_at)
		VALUES ($1, $2, false, 2, true, true, now(), now() + interval '6 hours', now() - interval '1 day')`, waiting, f.userA)

	upSQL := readMigrationSQL(t, "*_queue_activities_without_gps.up.sql")
	for _, sql := range []string{upSQL, readMigrationSQL(t, "*_queue_activities_without_gps.down.sql"), upSQL} {
		exec(sql)
	}
	for name, c := range map[string]struct {
		activity, user string
		kept, queued   bool
	}{
		"without GPS":     {f.activityA, f.userA, false, true},
		"already waiting": {waiting, f.userA, true, true},
		"with GPS":        {f.activityB, f.userB, false, false},
	} {
		var rows, asked int
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE user_id = $2 AND recompute_derived AND attempts = 0
				AND retry_at IS NULL AND requested_at > now() - interval '1 hour' AND bulk = NOT $3 AND recheck_totals = $3 AND (rebuild_track_at IS NOT NULL) = $3)
			FROM activity_derived_recompute_queue WHERE activity_id = $1`, c.activity, c.user, c.kept).Scan(&rows, &asked); err != nil {
			t.Fatal(err)
		}
		want := 0
		if c.queued {
			want = 1
		}
		if rows != want || asked != want {
			t.Errorf("%s: %d rows, %d as expected; want %d", name, rows, asked, want)
		}
	}
}
