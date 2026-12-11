package migrations_test

import (
	"context"
	"testing"
)

// The up migration allows kind 'manual' only without timing columns and adds
// the rule request marker; the down migration deletes manual schedules and
// restores the old kind check. Everything runs in rolled-back transactions.
func TestMigration_TaskSchedulesManualRuleTrigger_UpAndDown(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// insertManual inserts a manual system schedule, with an interval when
	// withInterval; a refused insert leaves the transaction usable.
	insertManual := func(withInterval bool) error {
		var interval any
		if withInterval {
			interval = 600
		}
		if _, err := tx.Exec(ctx, `SAVEPOINT s`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_schedules (task_key, scope, label, kind, interval_seconds)
			VALUES ('mig.manual_rule', 'system', 'manual', 'manual', $1::integer)`, interval); err != nil {
			_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT s`)
			return err
		}
		_, err := tx.Exec(ctx, `RELEASE SAVEPOINT s`)
		return err
	}
	if err := insertManual(false); err != nil {
		t.Fatalf("manual schedule without timing refused: %v", err)
	}
	if err := insertManual(true); err == nil {
		t.Fatal("manual schedule with an interval accepted")
	}
	if _, err := tx.Exec(ctx, `UPDATE task_schedules SET last_rule_triggered_at = now() WHERE task_key = 'mig.manual_rule'`); err != nil {
		t.Fatalf("set marker: %v", err)
	}

	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_task_schedules_manual_rule_trigger.down.sql")); err != nil {
		t.Fatalf("down: %v", err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = 'mig.manual_rule'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("manual schedules after down = %d %v", n, err)
	}
	var col bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'task_schedules' AND column_name = 'last_rule_triggered_at')`).Scan(&col); err != nil || col {
		t.Fatalf("marker column after down = %v %v", col, err)
	}
	if err := insertManual(false); err == nil {
		t.Fatal("kind manual accepted after down")
	}

	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_task_schedules_manual_rule_trigger.up.sql")); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if err := insertManual(false); err != nil {
		t.Fatalf("manual schedule after up again: %v", err)
	}
}
