package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_RulePreviewApps_ReadsOwnRowsOnly(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // nothing is kept
	var users, activities [2]string
	for i, name := range []string{"rule-preview-apps-a", "rule-preview-apps-b"} {
		if err := tx.QueryRow(ctx, `
			WITH owner AS (INSERT INTO users (username, email, registration_source) VALUES ($1, $1 || '@example.test', 'test') RETURNING id)
			INSERT INTO activities (user_id, sport_type, started_at) SELECT id, 'cycling', now() FROM owner RETURNING user_id::text, id::text`, name,
		).Scan(&users[i], &activities[i]); err != nil {
			t.Fatal(err)
		}
		recordingsViewExec(t, tx, `INSERT INTO activity_developer_apps (activity_id, application_id) VALUES ($1, '\x01')`, activities[i])
	}

	for _, direction := range []string{"down", "up"} {
		recordingsViewExec(t, tx, readMigrationSQL(t, "*_rule_preview_apps."+direction+".sql"))
		var links, names bool
		if err := tx.QueryRow(ctx, `
			SELECT has_column_privilege(reader, 'activity_developer_apps', 'device_id', 'SELECT'),
			       has_column_privilege(reader, 'activity_developer_apps', 'app_name', 'SELECT')
			FROM public.skadia_db_role('skadia_readonly') reader`).Scan(&links, &names); err != nil {
			t.Fatal(err)
		}
		if links != (direction == "up") || names {
			t.Errorf("%s: the read-only role reads links %v, names %v", direction, links, names)
		}
	}
	for i := range users {
		recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true), set_config('role', public.skadia_db_role('skadia_readonly'), true)`, users[i])
		rows, err := tx.Query(ctx, `SELECT activity_id::text FROM activity_developer_apps`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, []string{activities[i]}) {
			t.Fatalf("account %d reads the apps of %v (%v), want only %s", i, got, err, activities[i])
		}
		recordingsViewExec(t, tx, `RESET ROLE`)
	}
}
