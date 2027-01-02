package migrations_test

import "testing"

func TestMigration_DisabledRunNow_UpAndDown(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_disabled_run_now.down.sql")); err != nil {
		t.Fatal(err)
	}
	var removed bool
	if err := tx.QueryRow(ctx, `SELECT to_regprocedure('task_schedule_enable_request()') IS NULL AND
		NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid = 'task_schedules'::regclass AND tgname = 'task_schedule_enable_request')`).Scan(&removed); err != nil || !removed {
		t.Fatalf("trigger or function still installed: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO task_schedules (task_key, scope, kind, enabled, next_run_at, next_trigger)
		VALUES ('test.legacy', 'system', 'manual', false, now(), 'manual')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_disabled_run_now.up.sql")); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT disabled_run_requested_at IS NOT NULL FROM task_schedules
		WHERE task_key = 'test.legacy'`).Scan(&pending); err != nil || pending {
		t.Fatalf("legacy request became pending: %v %v", pending, err)
	}

	if _, err := tx.Exec(ctx, `UPDATE task_schedules SET disabled_run_requested_at = now(),
		next_trigger = NULL, next_run_at = NULL WHERE task_key = 'test.legacy'`); err != nil {
		t.Fatal(err)
	}
	var converted bool
	if err := tx.QueryRow(ctx, `UPDATE task_schedules SET enabled = true WHERE task_key = 'test.legacy'
		RETURNING disabled_run_requested_at IS NULL AND next_trigger = 'manual' AND next_run_at = now() AND ignore_window_once`).Scan(&converted); err != nil || !converted {
		t.Fatalf("enable did not transfer request: %v", err)
	}
}
