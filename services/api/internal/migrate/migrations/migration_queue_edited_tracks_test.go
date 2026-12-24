package migrations_test

import "testing"

func TestMigration_QueueEditedTracks(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	upSQL := readMigrationSQL(t, "*_queue_edited_tracks.up.sql")
	downSQL := readMigrationSQL(t, "*_queue_edited_tracks.down.sql")
	for name, c := range map[string]struct {
		edit    string
		waiting bool
		queued  bool
	}{
		"trimmed":         {"trim", false, true},
		"split":           {"split", false, true},
		"already waiting": {"trim", true, true},
		"other edit":      {"fusion_merge", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sp.Rollback(ctx) }()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := sp.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`DELETE FROM activity_derived_recompute_queue`)
			if c.waiting {
				exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk, attempts, recompute_derived, recheck_totals, requested_at)
					VALUES ($1, $2, false, 2, false, true, now() - interval '1 day')`, f.activityA, f.userA)
			}
			exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, $3, '{}'), ($1, $2, $3, '{}')`, f.activityA, f.userA, c.edit)
			for _, sql := range []string{upSQL, downSQL, upSQL} {
				exec(sql)
			}
			var rows, asked int
			// Other tests can have left edited activities, which are queued too.
			if err := sp.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE user_id = $2
					AND recompute_derived AND attempts = 0 AND rebuild_track_at IS NOT NULL AND requested_at > now() - interval '1 hour'
					AND bulk = NOT $3 AND recheck_totals = $3)
				FROM activity_derived_recompute_queue WHERE activity_id IN ($1, $4)`, f.activityA, f.userA, c.waiting, f.activityB).Scan(&rows, &asked); err != nil {
				t.Fatal(err)
			}
			want := 0
			if c.queued {
				want = 1
			}
			if rows != want || asked != want {
				t.Errorf("%d rows, %d ask for a rebuild; want %d", rows, asked, want)
			}
		})
	}
}
