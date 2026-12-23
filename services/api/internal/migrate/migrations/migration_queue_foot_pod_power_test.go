package migrations_test

import "testing"

func TestMigration_QueueFootPodPower(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	upSQL := readMigrationSQL(t, "*_queue_foot_pod_power.up.sql")
	downSQL := readMigrationSQL(t, "*_queue_foot_pod_power.down.sql")
	const (
		field = `INSERT INTO developer_field_definitions (application_id, developer_data_index, field_definition_number, field_name)
			VALUES ('\x01', 0, 0, 'Power')`
		app = `INSERT INTO activity_developer_apps (activity_id, application_id) VALUES ($1, '\x01')`
	)
	for name, c := range map[string]struct {
		sport      string
		format     any
		field, app bool
		queued     bool
	}{
		"run":                           {"running", "fit", true, false, true},
		"snowshoe hike":                 {"snowshoeing", "fit", true, false, true},
		"format unknown":                {"running", nil, true, false, true},
		"no recording has such a field": {"running", "fit", false, false, false},
		"no developer fields in a GPX":  {"running", "gpx", true, false, false},
		"ride without the sensor":       {"cycling", "fit", true, false, false},
		"ride with the sensor":          {"cycling", "fit", true, true, true},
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
			exec(`DELETE FROM developer_field_definitions WHERE field_name = 'Power'`)
			exec(`UPDATE activities SET sport_type = $2, original_file_format = $3 WHERE id = $1`, f.activityA, c.sport, c.format)
			if c.field {
				exec(field)
			}
			if c.app {
				exec(app, f.activityA)
			}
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
