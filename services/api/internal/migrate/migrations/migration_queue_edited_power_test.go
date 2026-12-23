package migrations_test

import "testing"

func TestMigration_QueueEditedPower(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	upSQL := readMigrationSQL(t, "*_queue_edited_power.up.sql")
	downSQL := readMigrationSQL(t, "*_queue_edited_power.down.sql")
	for name, c := range map[string]struct {
		edit   string
		power  any
		queued bool
	}{
		"trimmed":       {"trim", 200, true},
		"split":         {"split", 200, true},
		"other edit":    {"fusion_merge", 200, false},
		"stored as 0 W": {"trim", 0, true},
		"without power": {"trim", nil, false},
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
			exec(`UPDATE activities SET avg_power_w = $2 WHERE id = $1`, f.activityA, c.power)
			exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data) VALUES ($1, $2, $3, '{}')`, f.activityA, f.userA, c.edit)
			for _, sql := range []string{upSQL, downSQL, upSQL} {
				exec(sql)
			}
			var queued bool
			if err := sp.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_derived_recompute_queue
				WHERE activity_id = $1 AND user_id = $2 AND recompute_derived)`, f.activityA, f.userA).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if queued != c.queued {
				t.Errorf("queued = %v, want %v", queued, c.queued)
			}
		})
	}
}
