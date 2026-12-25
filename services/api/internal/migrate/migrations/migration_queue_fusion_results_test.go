package migrations_test

import "testing"

func TestMigration_QueueFusionResults(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	activity := func(hasGPS, merged bool, points string) (id string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `INSERT INTO activities (user_id, sport_type, started_at, has_gps) VALUES ($1, 'cycling', now(), $2) RETURNING id`,
			f.userA, hasGPS).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if merged {
			exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, id, f.activityA, f.userA)
		}
		if points != "" {
			exec(`INSERT INTO activity_streams (activity_id, time, lat, lng, heart_rate) VALUES ($1, now(), `+points+`)`, id)
		}
		return id
	}
	const position, heartRate = `10, 20, NULL`, `NULL, NULL, 120`
	merged, waiting := activity(true, true, position), activity(true, true, position)
	for name, id := range map[string]string{
		"without stored positions": activity(true, true, heartRate),
		"without points":           activity(true, true, ""),
		"without GPS":              activity(false, true, heartRate),
		"not merged":               activity(true, false, position),
	} {
		exec(`DELETE FROM activity_derived_recompute_queue`)
		exec(readMigrationSQL(t, "*_queue_fusion_results.up.sql"))
		if n := countDerivedQueue(t, ctx, tx, `activity_id = $1`, id); n != 0 {
			t.Errorf("%s: queued", name)
		}
	}

	exec(`DELETE FROM activity_derived_recompute_queue`)
	// A request that waits already keeps its priority, but not the wait after a
	// failure.
	exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk, attempts, recompute_derived, recheck_totals, retry_at, requested_at)
		VALUES ($1, $2, false, 2, false, true, now() + interval '6 hours', now() - interval '1 day')`, waiting, f.userA)
	upSQL := readMigrationSQL(t, "*_queue_fusion_results.up.sql")
	for _, sql := range []string{upSQL, readMigrationSQL(t, "*_queue_fusion_results.down.sql"), upSQL} {
		exec(sql)
	}
	const asked = `recompute_derived AND rebuild_track_at IS NOT NULL AND attempts = 0 AND retry_at IS NULL AND requested_at > now() - interval '1 hour' AND `
	if n := countDerivedQueue(t, ctx, tx, asked+`bulk AND NOT recheck_totals AND activity_id = $1`, merged); n != 1 {
		t.Error("the merged activity is not queued for a rebuild")
	}
	if n := countDerivedQueue(t, ctx, tx, asked+`NOT bulk AND recheck_totals AND activity_id = $1`, waiting); n != 1 {
		t.Error("the waiting request does not ask for a rebuild, or lost what it asked for")
	}
}
