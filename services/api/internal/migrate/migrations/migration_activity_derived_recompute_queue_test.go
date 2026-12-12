package migrations_test

// Integration tests for the activity_derived_recompute_queue migration.
//
// Requires TEST_DATABASE_URL pointing at a fully migrated test database.
// Every test runs inside one transaction that is rolled back.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readMigrationDerivedRecomputeQueueSQL(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	read := func(pattern string) string {
		t.Helper()
		m, err := filepath.Glob(pattern)
		if err != nil || len(m) != 1 {
			t.Fatalf("locate %s: %v (matches %v)", pattern, err, m)
		}
		b, err := os.ReadFile(m[0])
		if err != nil {
			t.Fatalf("read %s: %v", m[0], err)
		}
		return string(b)
	}
	return read("*_activity_derived_recompute_queue.up.sql"), read("*_activity_derived_recompute_queue.down.sql")
}

type derivedQueueFixture struct {
	userA, userB         string
	activityA, activityB string
}

func beginDerivedQueueTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(ctx); err != nil && err.Error() != "tx is closed" {
			t.Logf("rollback: %v", err)
		}
	})
	return ctx, tx
}

func seedDerivedQueueFixture(t *testing.T, ctx context.Context, tx pgx.Tx) derivedQueueFixture {
	t.Helper()
	f := derivedQueueFixture{
		userA: uuid.NewString(), userB: uuid.NewString(),
		activityA: uuid.NewString(), activityB: uuid.NewString(),
	}
	for _, u := range []struct{ id, name string }{
		{f.userA, "drq_a_" + f.userA[:8]},
		{f.userB, "drq_b_" + f.userB[:8]},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
			VALUES ($1, $2, $3, true, 'test', false)
		`, u.id, u.name, u.name+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	for _, a := range []struct{ id, user string }{
		{f.activityA, f.userA},
		{f.activityB, f.userB},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at)
			VALUES ($1, $2, 'cycling', now())
		`, a.id, a.user); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
	}
	return f
}

// execFailsInSavepoint runs sql inside a savepoint and asserts an error
// containing want.
func execFailsInSavepoint(t *testing.T, ctx context.Context, tx pgx.Tx, name, want, sql string, args ...any) {
	t.Helper()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: savepoint: %v", name, err)
	}
	_, execErr := sp.Exec(ctx, sql, args...)
	if rbErr := sp.Rollback(ctx); rbErr != nil {
		t.Fatalf("%s: rollback savepoint: %v", name, rbErr)
	}
	if execErr == nil || !strings.Contains(execErr.Error(), want) {
		t.Errorf("%s: error = %v, want it to contain %q", name, execErr, want)
	}
}

func countDerivedQueue(t *testing.T, ctx context.Context, tx pgx.Tx, where string, arg string) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM activity_derived_recompute_queue WHERE `+where, arg).Scan(&n); err != nil {
		t.Fatalf("count queue rows: %v", err)
	}
	return n
}

func TestMigration_ActivityDerivedRecomputeQueue_ConstraintsAndCascades(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)

	insert := `INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)`
	execFailsInSavepoint(t, ctx, tx, "foreign user", "activity_derived_recompute_queue_user_match user_id mismatch",
		insert, f.activityA, f.userB)

	if _, err := tx.Exec(ctx, insert, f.activityA, f.userA); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var bulk bool
	var attempts int
	var lastErrNull, requestedSet bool
	if err := tx.QueryRow(ctx, `
		SELECT bulk, attempts, last_error IS NULL, requested_at IS NOT NULL
		FROM activity_derived_recompute_queue WHERE activity_id = $1`, f.activityA).
		Scan(&bulk, &attempts, &lastErrNull, &requestedSet); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if bulk || attempts != 0 || !lastErrNull || !requestedSet {
		t.Errorf("defaults: bulk=%v attempts=%d last_error null=%v requested_at set=%v", bulk, attempts, lastErrNull, requestedSet)
	}
	execFailsInSavepoint(t, ctx, tx, "user update", "activity_derived_recompute_queue_user_match user_id mismatch",
		`UPDATE activity_derived_recompute_queue SET user_id = $1 WHERE activity_id = $2`, f.userB, f.activityA)
	execFailsInSavepoint(t, ctx, tx, "duplicate activity", "duplicate key",
		insert, f.activityA, f.userA)

	// CASCADE on activity delete.
	if _, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1`, f.activityA); err != nil {
		t.Fatalf("delete activity: %v", err)
	}
	if n := countDerivedQueue(t, ctx, tx, "activity_id = $1", f.activityA); n != 0 {
		t.Errorf("rows after activity delete = %d, want 0", n)
	}

	// CASCADE on user delete.
	if _, err := tx.Exec(ctx, insert, f.activityB, f.userB); err != nil {
		t.Fatalf("insert B: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, f.userB); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if n := countDerivedQueue(t, ctx, tx, "user_id = $1", f.userB); n != 0 {
		t.Errorf("rows after user delete = %d, want 0", n)
	}
}

func TestMigration_ActivityDerivedRecomputeQueue_ReadonlyIsolation(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	for _, r := range [][2]string{{f.activityA, f.userA}, {f.activityB, f.userB}} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)
		`, r[0], r[1]); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, f.userA); err != nil {
		t.Fatalf("set current_user_id: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true)`); err != nil {
		t.Fatalf("set role skadia_readonly: %v", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT user_id::text FROM activity_derived_recompute_queue WHERE activity_id IN ($1, $2)
	`, f.activityA, f.activityB)
	if err != nil {
		t.Fatalf("query as readonly: %v", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(users) != 1 || users[0] != f.userA {
		t.Errorf("readonly as userA sees %v, want only [%s]", users, f.userA)
	}
}

func TestMigration_ActivityDerivedRecomputeQueue_DownUp(t *testing.T) {
	upSQL, downSQL := readMigrationDerivedRecomputeQueueSQL(t)
	ctx, tx := beginDerivedQueueTx(t)

	exists := func(sql string) bool {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql).Scan(&ok); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return ok
	}
	const tableSQL = `SELECT to_regclass('public.activity_derived_recompute_queue') IS NOT NULL`
	const indexSQL = `SELECT to_regclass('public.idx_activity_derived_recompute_queue_user') IS NOT NULL`
	const fnSQL = `SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'activity_derived_recompute_queue_user_match')`

	if !exists(tableSQL) {
		t.Fatal("table missing before down; is the test DB migrated?")
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	if exists(tableSQL) || exists(fnSQL) {
		t.Error("table or trigger function still exists after down")
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	if !exists(tableSQL) || !exists(indexSQL) || !exists(fnSQL) {
		t.Error("table, index or trigger function missing after re-applied up")
	}
	if !exists(`SELECT relrowsecurity FROM pg_class WHERE oid = 'public.activity_derived_recompute_queue'::regclass`) {
		t.Error("row level security not enabled after up")
	}
	if !exists(`SELECT has_table_privilege('skadia_readonly', 'public.activity_derived_recompute_queue', 'SELECT')`) {
		t.Error("skadia_readonly lacks SELECT after up")
	}
}
