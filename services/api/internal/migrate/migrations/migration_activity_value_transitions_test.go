package migrations_test

// Integration tests for the activity_value_transitions migration.
//
// Requires TEST_DATABASE_URL pointing at a fully migrated test database.
// Every test runs inside one transaction that is rolled back.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readMigrationValueTransitionsSQL(t *testing.T) (upSQL, downSQL string) {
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
	return read("*_activity_value_transitions.up.sql"), read("*_activity_value_transitions.down.sql")
}

type valueTransitionsFixture struct {
	userA, userB         string
	activityA, activityB string
}

func beginValueTransitionsTx(t *testing.T) (context.Context, pgx.Tx) {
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

func seedValueTransitionsFixture(t *testing.T, ctx context.Context, tx pgx.Tx) valueTransitionsFixture {
	t.Helper()
	f := valueTransitionsFixture{
		userA: uuid.NewString(), userB: uuid.NewString(),
		activityA: uuid.NewString(), activityB: uuid.NewString(),
	}
	for _, u := range []struct{ id, name string }{
		{f.userA, "avt_a_" + f.userA[:8]},
		{f.userB, "avt_b_" + f.userB[:8]},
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

func countValueTransitions(t *testing.T, ctx context.Context, tx pgx.Tx, where string, arg string) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM activity_value_transitions WHERE `+where, arg).Scan(&n); err != nil {
		t.Fatalf("count transition rows: %v", err)
	}
	return n
}

func TestMigration_ActivityValueTransitions_ConstraintsAndCascades(t *testing.T) {
	ctx, tx := beginValueTransitionsTx(t)
	f := seedValueTransitionsFixture(t, ctx, tx)

	insert := `INSERT INTO activity_value_transitions (activity_id, user_id, metric, target_source) VALUES ($1, $2, $3, $4)`
	execFailsInSavepoint(t, ctx, tx, "foreign user", "activity_value_transitions_user_match user_id mismatch",
		insert, f.activityA, f.userB, "elevation", "dem")
	for _, c := range [][2]any{
		{"elevation", "gps"},
		{"distance", "dem"},
		{"distance", "recording"},
		{"speed", nil},
		{"elevation", "group"},
	} {
		execFailsInSavepoint(t, ctx, tx, "check "+c[0].(string), "activity_value_transitions_target_check",
			insert, f.activityA, f.userA, c[0], c[1])
	}

	// A split goes with the elevation target dem only, and split_at with
	// the id of the second part.
	splitInsert := `INSERT INTO activity_value_transitions (activity_id, user_id, metric, target_source, split_at, split_activity_id)
		VALUES ($1, $2, $3, $4, $5, $6)`
	splitID := uuid.NewString()
	for _, c := range [][4]any{
		{"elevation", "file", time.Now(), splitID},
		{"elevation", nil, time.Now(), splitID},
		{"distance", "gps", time.Now(), splitID},
		{"elevation", "dem", time.Now(), nil},
		{"elevation", "dem", nil, splitID},
	} {
		execFailsInSavepoint(t, ctx, tx, fmt.Sprintf("split check %v", c), "activity_value_transitions_split_check",
			splitInsert, f.activityA, f.userA, c[0], c[1], c[2], c[3])
	}
	if _, err := tx.Exec(ctx, splitInsert, f.activityB, f.userB, "elevation", "dem", time.Now(), splitID); err != nil {
		t.Fatalf("insert split: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM activity_value_transitions WHERE activity_id = $1`, f.activityB); err != nil {
		t.Fatalf("delete split: %v", err)
	}

	for _, c := range [][2]any{
		{"elevation", "dem"},
		{"distance", nil},
	} {
		if _, err := tx.Exec(ctx, insert, f.activityA, f.userA, c[0], c[1]); err != nil {
			t.Fatalf("insert %v: %v", c, err)
		}
	}
	var attempts int
	var pending, requestedSet bool
	if err := tx.QueryRow(ctx, `
		SELECT attempts, failed_code IS NULL AND last_error IS NULL AND failed_streams_rev IS NULL
		       AND failed_dem_tiles IS NULL AND failed_coverage_pct IS NULL,
		       requested_at IS NOT NULL
		FROM activity_value_transitions WHERE activity_id = $1 AND metric = 'elevation'`, f.activityA).
		Scan(&attempts, &pending, &requestedSet); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if attempts != 0 || !pending || !requestedSet {
		t.Errorf("defaults: attempts=%d pending=%v requested_at set=%v", attempts, pending, requestedSet)
	}
	execFailsInSavepoint(t, ctx, tx, "user update", "activity_value_transitions_user_match user_id mismatch",
		`UPDATE activity_value_transitions SET user_id = $1 WHERE activity_id = $2`, f.userB, f.activityA)
	execFailsInSavepoint(t, ctx, tx, "duplicate metric", "duplicate key",
		insert, f.activityA, f.userA, "elevation", "recording")

	// CASCADE on activity delete.
	if _, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1`, f.activityA); err != nil {
		t.Fatalf("delete activity: %v", err)
	}
	if n := countValueTransitions(t, ctx, tx, "activity_id = $1", f.activityA); n != 0 {
		t.Errorf("rows after activity delete = %d, want 0", n)
	}

	// CASCADE on user delete.
	if _, err := tx.Exec(ctx, insert, f.activityB, f.userB, "elevation", "file"); err != nil {
		t.Fatalf("insert B: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, f.userB); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if n := countValueTransitions(t, ctx, tx, "user_id = $1", f.userB); n != 0 {
		t.Errorf("rows after user delete = %d, want 0", n)
	}
}

func TestMigration_ActivityValueTransitions_ReadonlyIsolation(t *testing.T) {
	ctx, tx := beginValueTransitionsTx(t)
	f := seedValueTransitionsFixture(t, ctx, tx)
	for _, r := range [][2]string{{f.activityA, f.userA}, {f.activityB, f.userB}} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_value_transitions (activity_id, user_id, metric, target_source)
			VALUES ($1, $2, 'elevation', 'dem')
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
		SELECT user_id::text FROM activity_value_transitions WHERE activity_id IN ($1, $2)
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

func TestMigration_ActivityValueTransitions_DownUp(t *testing.T) {
	upSQL, downSQL := readMigrationValueTransitionsSQL(t)
	ctx, tx := beginValueTransitionsTx(t)

	exists := func(sql string) bool {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql).Scan(&ok); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return ok
	}
	const tableSQL = `SELECT to_regclass('public.activity_value_transitions') IS NOT NULL`
	const indexSQL = `SELECT to_regclass('public.idx_activity_value_transitions_user') IS NOT NULL`
	const fnSQL = `SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'activity_value_transitions_user_match')`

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
	if !exists(`SELECT relrowsecurity FROM pg_class WHERE oid = 'public.activity_value_transitions'::regclass`) {
		t.Error("row level security not enabled after up")
	}
	if !exists(`SELECT has_table_privilege('skadia_readonly', 'public.activity_value_transitions', 'SELECT')`) {
		t.Error("skadia_readonly lacks SELECT after up")
	}
}
