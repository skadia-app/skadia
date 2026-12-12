package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// insertUserScheduleFixtures adds two users with one user schedule each and
// one system schedule inside tx. It returns the two user ids.
func insertUserScheduleFixtures(t *testing.T, ctx context.Context, tx pgx.Tx) (string, string) {
	t.Helper()
	u1, u2 := uuid.NewString(), uuid.NewString()
	for _, uid := range []string{u1, u2} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			uid, "mig_tsua_"+uid[:8], "mig_tsua_"+uid[:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO task_schedules (task_key, scope, user_id, label, kind, interval_seconds)
			VALUES ('mig.user_access', 'user', $1, $2, 'interval', 600)`, uid, "own-"+uid[:8]); err != nil {
			t.Fatalf("insert user schedule: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_schedules (task_key, scope, label, kind, interval_seconds)
		VALUES ('mig.user_access', 'system', 'system', 'interval', 600)`); err != nil {
		t.Fatalf("insert system schedule: %v", err)
	}
	return u1, u2
}

// visibleLabels returns the labels of the fixture schedules the current role
// sees.
func visibleLabels(t *testing.T, ctx context.Context, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `SELECT label FROM task_schedules WHERE task_key = 'mig.user_access' ORDER BY label`)
	if err != nil {
		t.Fatalf("select schedules: %v", err)
	}
	labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect labels: %v", err)
	}
	return labels
}

func TestMigration_TaskSchedulesUserAccess_ReadonlySeesOwnUserSchedulesOnly(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	var roSelect, rls bool
	if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), 'task_schedules', 'SELECT')`).Scan(&roSelect); err != nil {
		t.Fatalf("privilege: %v", err)
	}
	if !roSelect {
		t.Fatal("skadia_readonly lacks SELECT on task_schedules")
	}
	if err := pool.QueryRow(ctx, `SELECT rowsecurity FROM pg_tables WHERE schemaname = 'public' AND tablename = 'task_schedules'`).Scan(&rls); err != nil {
		t.Fatalf("rls: %v", err)
	}
	if !rls {
		t.Fatal("row level security not enabled on task_schedules")
	}
	for _, priv := range []string{"INSERT", "UPDATE", "DELETE"} {
		var has bool
		if err := pool.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), 'task_schedules', $1)`, priv).Scan(&has); err != nil {
			t.Fatalf("privilege %s: %v", priv, err)
		}
		if has {
			t.Fatalf("skadia_readonly must not have %s on task_schedules", priv)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	u1, u2 := insertUserScheduleFixtures(t, ctx, tx)

	// The owner sees every row, RLS is not forced on it.
	if got := visibleLabels(t, ctx, tx); len(got) != 3 {
		t.Fatalf("owner sees %v, want all three", got)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true)`); err != nil {
		t.Fatalf("set role: %v", err)
	}
	if got := visibleLabels(t, ctx, tx); len(got) != 0 {
		t.Fatalf("without app.current_user_id the reader sees %v, want none", got)
	}
	for _, uid := range []string{u1, u2} {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, uid); err != nil {
			t.Fatalf("set user: %v", err)
		}
		got := visibleLabels(t, ctx, tx)
		if len(got) != 1 || got[0] != "own-"+uid[:8] {
			t.Fatalf("user %s sees %v, want only its own schedule", uid[:8], got)
		}
	}
}

func TestMigration_TaskSchedulesUserAccess_InteractiveDefaultsFalse(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	insertUserScheduleFixtures(t, ctx, tx)
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = 'mig.user_access' AND NOT interactive`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 3 {
		t.Fatalf("rows with interactive = false: %d, want 3", n)
	}
	var nullable string
	if err := tx.QueryRow(ctx, `
		SELECT is_nullable FROM information_schema.columns
		 WHERE table_schema = 'public' AND table_name = 'task_schedules' AND column_name = 'interactive'`).Scan(&nullable); err != nil {
		t.Fatalf("column: %v", err)
	}
	if nullable != "NO" {
		t.Fatalf("interactive is_nullable = %s, want NO", nullable)
	}
}

func TestMigration_TaskSchedulesUserAccess_DownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "task_schedules_user_access")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down: %v", err)
	}
	var roSelect, rls, column bool
	state := func() {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege('skadia_readonly', 'task_schedules', 'SELECT')`).Scan(&roSelect); err != nil {
			t.Fatalf("privilege: %v", err)
		}
		if err := tx.QueryRow(ctx, `SELECT rowsecurity FROM pg_tables WHERE schemaname = 'public' AND tablename = 'task_schedules'`).Scan(&rls); err != nil {
			t.Fatalf("rls: %v", err)
		}
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM information_schema.columns
			                WHERE table_schema = 'public' AND table_name = 'task_schedules' AND column_name = 'interactive')`).Scan(&column); err != nil {
			t.Fatalf("column: %v", err)
		}
	}
	state()
	if roSelect || rls || column {
		t.Fatalf("after down: select=%v rls=%v column=%v, want all false", roSelect, rls, column)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up: %v", err)
	}
	state()
	if !roSelect || !rls || !column {
		t.Fatalf("after up: select=%v rls=%v column=%v, want all true", roSelect, rls, column)
	}
}
