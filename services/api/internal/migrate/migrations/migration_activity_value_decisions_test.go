package migrations_test

// Integration tests for the activity_value_decisions migration
// (activity_value_decisions, device_value_rules, activity_value_check_cache,
// background_jobs lease columns).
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

func readMigrationActivityValueDecisionsSQL(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	ups, err := filepath.Glob("*_activity_value_decisions.up.sql")
	if err != nil || len(ups) != 1 {
		t.Fatalf("locate activity_value_decisions up.sql: %v (matches %v)", err, ups)
	}
	downs, err := filepath.Glob("*_activity_value_decisions.down.sql")
	if err != nil || len(downs) != 1 {
		t.Fatalf("locate activity_value_decisions down.sql: %v (matches %v)", err, downs)
	}
	upBytes, err := os.ReadFile(ups[0])
	if err != nil {
		t.Fatalf("read %s: %v", ups[0], err)
	}
	downBytes, err := os.ReadFile(downs[0])
	if err != nil {
		t.Fatalf("read %s: %v", downs[0], err)
	}
	return string(upBytes), string(downBytes)
}

// valueDecisionsFixture holds synthetic rows for two users.
type valueDecisionsFixture struct {
	userA, userB        string
	activityA, siblingA string
	activityB           string
	deviceA, deviceB    string
}

func beginValueDecisionsTx(t *testing.T) (context.Context, pgx.Tx) {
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

func seedValueDecisionsFixture(t *testing.T, ctx context.Context, tx pgx.Tx) valueDecisionsFixture {
	t.Helper()
	f := valueDecisionsFixture{
		userA:     uuid.NewString(),
		userB:     uuid.NewString(),
		activityA: uuid.NewString(),
		siblingA:  uuid.NewString(),
		activityB: uuid.NewString(),
		deviceA:   uuid.NewString(),
		deviceB:   uuid.NewString(),
	}
	for _, u := range []struct{ id, name string }{
		{f.userA, "vd_a_" + f.userA[:8]},
		{f.userB, "vd_b_" + f.userB[:8]},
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
		{f.siblingA, f.userA},
		{f.activityB, f.userB},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at)
			VALUES ($1, $2, 'cycling', now())
		`, a.id, a.user); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
	}
	for _, d := range []struct{ id, user string }{
		{f.deviceA, f.userA},
		{f.deviceB, f.userB},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO devices (id, user_id, type) VALUES ($1, $2, 'recorder')
		`, d.id, d.user); err != nil {
			t.Fatalf("insert device: %v", err)
		}
	}
	return f
}

// expectExecFails runs sql inside a savepoint and asserts it fails with an
// error containing want.
func expectExecFails(t *testing.T, ctx context.Context, tx pgx.Tx, name, want, sql string, args ...any) {
	t.Helper()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: savepoint: %v", name, err)
	}
	_, execErr := sp.Exec(ctx, sql, args...)
	if rbErr := sp.Rollback(ctx); rbErr != nil {
		t.Fatalf("%s: rollback savepoint: %v", name, rbErr)
	}
	if execErr == nil {
		t.Errorf("%s: expected error containing %q, got none", name, want)
		return
	}
	if !strings.Contains(execErr.Error(), want) {
		t.Errorf("%s: error = %v, want it to contain %q", name, execErr, want)
	}
}

func TestMigration_ActivityValueDecisions_Constraints(t *testing.T) {
	ctx, tx := beginValueDecisionsTx(t)
	f := seedValueDecisionsFixture(t, ctx, tx)

	insertDecision := `
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, verdict, file_origin, review_state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`

	// A row without a decision (both NULL) is valid.
	if _, err := tx.Exec(ctx, insertDecision,
		f.activityA, f.userA, "moving_time", nil, nil, "plausible", "device_session", nil,
	); err != nil {
		t.Fatalf("insert row without decision: %v", err)
	}

	// Source/origin pairing.
	expectExecFails(t, ctx, tx, "source without origin", "activity_value_decisions_source_origin_pair",
		insertDecision, f.activityA, f.userA, "distance", "gps", nil, nil, nil, nil)
	expectExecFails(t, ctx, tx, "origin without source", "activity_value_decisions_source_origin_pair",
		insertDecision, f.activityA, f.userA, "distance", nil, "auto", nil, nil, nil)

	// Enum CHECKs.
	expectExecFails(t, ctx, tx, "metric", "check constraint",
		insertDecision, f.activityA, f.userA, "heart_rate", nil, nil, nil, nil, nil)
	expectExecFails(t, ctx, tx, "source", "check constraint",
		insertDecision, f.activityA, f.userA, "distance", "manual", "user", nil, nil, nil)
	expectExecFails(t, ctx, tx, "origin", "check constraint",
		insertDecision, f.activityA, f.userA, "distance", "gps", "system", nil, nil, nil)
	expectExecFails(t, ctx, tx, "verdict", "check constraint",
		insertDecision, f.activityA, f.userA, "distance", nil, nil, "suspicious", nil, nil)
	expectExecFails(t, ctx, tx, "file_origin", "check constraint",
		insertDecision, f.activityA, f.userA, "distance", nil, nil, nil, "guess", nil)
	expectExecFails(t, ctx, tx, "review_state", "check constraint",
		insertDecision, f.activityA, f.userA, "distance", nil, nil, nil, nil, "closed")
	expectExecFails(t, ctx, tx, "rule policy", "check constraint", `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, 'distance', 'lenient')
	`, f.userA, f.deviceA)
	expectExecFails(t, ctx, tx, "rule metric", "check constraint", `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, 'power', 'strict')
	`, f.userA, f.deviceA)

	// User-match triggers raise on a foreign user_id.
	expectExecFails(t, ctx, tx, "decision foreign user", "activity_value_decisions_user_match user_id mismatch",
		insertDecision, f.activityA, f.userB, "distance", nil, nil, nil, nil, nil)
	expectExecFails(t, ctx, tx, "decision user update", "activity_value_decisions_user_match user_id mismatch", `
		UPDATE activity_value_decisions SET user_id = $1 WHERE activity_id = $2 AND metric = 'moving_time'
	`, f.userB, f.activityA)
	expectExecFails(t, ctx, tx, "rule foreign user", "device_value_rules_user_match user_id mismatch", `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, 'distance', 'strict')
	`, f.userB, f.deviceA)
	expectExecFails(t, ctx, tx, "cache foreign user", "activity_value_check_cache_user_match user_id mismatch", `
		INSERT INTO activity_value_check_cache (activity_id, user_id, input_hash, result) VALUES ($1, $2, 'h0', '{}'::jsonb)
	`, f.activityA, f.userB)

	// The group source activity and the rule device must belong to the
	// decision's user, on insert and on update.
	expectExecFails(t, ctx, tx, "decision foreign source activity",
		"activity_value_decisions_user_match source_activity_id belongs to another user", `
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, source_activity_id)
		VALUES ($1, $2, 'distance', 'group', 'user', $3)
	`, f.activityA, f.userA, f.activityB)
	expectExecFails(t, ctx, tx, "decision foreign rule device",
		"activity_value_decisions_user_match rule_device_id belongs to another user", `
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, rule_device_id)
		VALUES ($1, $2, 'distance', 'gps', 'device_rule', $3)
	`, f.activityA, f.userA, f.deviceB)
	expectExecFails(t, ctx, tx, "decision source activity update",
		"activity_value_decisions_user_match source_activity_id belongs to another user", `
		UPDATE activity_value_decisions SET source_activity_id = $1 WHERE activity_id = $2 AND metric = 'moving_time'
	`, f.activityB, f.activityA)
	expectExecFails(t, ctx, tx, "decision rule device update",
		"activity_value_decisions_user_match rule_device_id belongs to another user", `
		UPDATE activity_value_decisions SET rule_device_id = $1 WHERE activity_id = $2 AND metric = 'moving_time'
	`, f.deviceB, f.activityA)

	// A decision referencing a sibling activity and a device rule.
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions
			(activity_id, user_id, metric, source, origin, source_activity_id, rule_device_id,
			 file_value, applied_value, file_origin, review_state)
		VALUES ($1, $2, 'distance', 'group', 'device_rule', $3, $4, 42000, 40500, 'device_session', 'open')
	`, f.activityA, f.userA, f.siblingA, f.deviceA); err != nil {
		t.Fatalf("insert group decision: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy, firmware)
		VALUES ($1, $2, 'distance', 'strict', '1.0')
	`, f.userA, f.deviceA); err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_check_cache (activity_id, user_id, input_hash, result)
		VALUES ($1, $2, 'h1', '{}'::jsonb)
	`, f.activityA, f.userA); err != nil {
		t.Fatalf("insert cache: %v", err)
	}

	// updated_at trigger and version default.
	var version int
	var updatedAfterCreate bool
	if _, err := tx.Exec(ctx, `
		UPDATE activity_value_decisions SET created_at = created_at - interval '1 hour', updated_at = updated_at - interval '1 hour'
		WHERE activity_id = $1 AND metric = 'distance'
	`, f.activityA); err != nil {
		t.Fatalf("backdate decision: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT version, updated_at > created_at FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'
	`, f.activityA).Scan(&version, &updatedAfterCreate); err != nil {
		t.Fatalf("read decision: %v", err)
	}
	if version != 1 {
		t.Errorf("version default = %d, want 1", version)
	}
	if !updatedAfterCreate {
		t.Error("updated_at was not refreshed by the BEFORE UPDATE trigger")
	}

	// FK SET NULL when the sibling activity is deleted.
	if _, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1`, f.siblingA); err != nil {
		t.Fatalf("delete sibling: %v", err)
	}
	var sourceActivityNull bool
	if err := tx.QueryRow(ctx, `
		SELECT source_activity_id IS NULL FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'
	`, f.activityA).Scan(&sourceActivityNull); err != nil {
		t.Fatalf("read after sibling delete: %v", err)
	}
	if !sourceActivityNull {
		t.Error("source_activity_id was not set NULL on sibling delete")
	}

	// Device delete: rule cascades, decision reference is set NULL.
	if _, err := tx.Exec(ctx, `DELETE FROM devices WHERE id = $1`, f.deviceA); err != nil {
		t.Fatalf("delete device: %v", err)
	}
	var ruleDeviceNull bool
	if err := tx.QueryRow(ctx, `
		SELECT rule_device_id IS NULL FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'
	`, f.activityA).Scan(&ruleDeviceNull); err != nil {
		t.Fatalf("read after device delete: %v", err)
	}
	if !ruleDeviceNull {
		t.Error("rule_device_id was not set NULL on device delete")
	}
	var rules int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM device_value_rules WHERE device_id = $1`, f.deviceA).Scan(&rules); err != nil {
		t.Fatalf("count rules: %v", err)
	}
	if rules != 0 {
		t.Errorf("device_value_rules rows after device delete = %d, want 0", rules)
	}

	// CASCADE on activity delete.
	if _, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1`, f.activityA); err != nil {
		t.Fatalf("delete activity: %v", err)
	}
	var decisions, cache int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM activity_value_decisions WHERE activity_id = $1),
		       (SELECT count(*) FROM activity_value_check_cache WHERE activity_id = $1)
	`, f.activityA).Scan(&decisions, &cache); err != nil {
		t.Fatalf("count after activity delete: %v", err)
	}
	if decisions != 0 || cache != 0 {
		t.Errorf("rows after activity delete: decisions=%d cache=%d, want 0/0", decisions, cache)
	}
}

// Deleting a user whose decisions reference the user's own sibling activity
// and device must cascade cleanly: the ON DELETE SET NULL updates fire the
// user-match trigger while the user's rows are being removed.
func TestMigration_ActivityValueDecisions_UserDeleteCascades(t *testing.T) {
	ctx, tx := beginValueDecisionsTx(t)
	f := seedValueDecisionsFixture(t, ctx, tx)

	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions
			(activity_id, user_id, metric, source, origin, source_activity_id, rule_device_id)
		VALUES ($1, $2, 'distance', 'group', 'device_rule', $3, $4),
		       ($3, $2, 'distance', 'group', 'user', $1, NULL)
	`, f.activityA, f.userA, f.siblingA, f.deviceA); err != nil {
		t.Fatalf("insert cross-referencing decisions: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, 'distance', 'strict')
	`, f.userA, f.deviceA); err != nil {
		t.Fatalf("insert rule: %v", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, f.userA); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	var decisions, rules int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM activity_value_decisions WHERE user_id = $1),
		       (SELECT count(*) FROM device_value_rules WHERE user_id = $1)
	`, f.userA).Scan(&decisions, &rules); err != nil {
		t.Fatalf("count after user delete: %v", err)
	}
	if decisions != 0 || rules != 0 {
		t.Errorf("rows after user delete: decisions=%d rules=%d, want 0/0", decisions, rules)
	}
}

func TestMigration_ActivityValueDecisions_ReadonlyIsolation(t *testing.T) {
	ctx, tx := beginValueDecisionsTx(t)
	f := seedValueDecisionsFixture(t, ctx, tx)

	for _, r := range []struct{ activity, user, device string }{
		{f.activityA, f.userA, f.deviceA},
		{f.activityB, f.userB, f.deviceB},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_value_decisions (activity_id, user_id, metric, verdict)
			VALUES ($1, $2, 'distance', 'notable')
		`, r.activity, r.user); err != nil {
			t.Fatalf("insert decision: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO device_value_rules (user_id, device_id, metric, policy)
			VALUES ($1, $2, 'elevation', 'trust')
		`, r.user, r.device); err != nil {
			t.Fatalf("insert rule: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_value_check_cache (activity_id, user_id, input_hash, result)
			VALUES ($1, $2, 'h', '{}'::jsonb)
		`, r.activity, r.user); err != nil {
			t.Fatalf("insert cache: %v", err)
		}
	}

	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, f.userA); err != nil {
		t.Fatalf("set current_user_id: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_readonly'), true)`); err != nil {
		t.Fatalf("set role skadia_readonly: %v", err)
	}

	for _, q := range []struct {
		table, sql string
		a, b       string
	}{
		{"activity_value_decisions", `SELECT user_id::text FROM activity_value_decisions WHERE activity_id IN ($1, $2)`, f.activityA, f.activityB},
		{"device_value_rules", `SELECT user_id::text FROM device_value_rules WHERE device_id IN ($1, $2)`, f.deviceA, f.deviceB},
		{"activity_value_check_cache", `SELECT user_id::text FROM activity_value_check_cache WHERE activity_id IN ($1, $2)`, f.activityA, f.activityB},
	} {
		rows, err := tx.Query(ctx, q.sql, q.a, q.b)
		if err != nil {
			t.Fatalf("%s: query as readonly: %v", q.table, err)
		}
		users, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: collect: %v", q.table, err)
		}
		if len(users) != 1 || users[0] != f.userA {
			t.Errorf("%s: readonly as userA sees %v, want only [%s]", q.table, users, f.userA)
		}
	}
}

func TestMigration_ActivityValueDecisions_DownUp(t *testing.T) {
	upSQL, downSQL := readMigrationActivityValueDecisionsSQL(t)
	ctx, tx := beginValueDecisionsTx(t)

	tableExists := func(name string) bool {
		t.Helper()
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+name).Scan(&exists); err != nil {
			t.Fatalf("to_regclass %s: %v", name, err)
		}
		return exists
	}
	leaseColumns := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'background_jobs'
			  AND column_name IN ('cursor_activity_id', 'locked_by', 'lease_until', 'run_params')
		`).Scan(&n); err != nil {
			t.Fatalf("count lease columns: %v", err)
		}
		return n
	}
	tables := []string{"activity_value_decisions", "device_value_rules", "activity_value_check_cache"}

	for _, tbl := range tables {
		if !tableExists(tbl) {
			t.Fatalf("%s missing before down; is the test DB migrated?", tbl)
		}
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("apply down: %v", err)
	}
	for _, tbl := range tables {
		if tableExists(tbl) {
			t.Errorf("%s still exists after down", tbl)
		}
	}
	if n := leaseColumns(); n != 0 {
		t.Errorf("background_jobs lease columns after down = %d, want 0", n)
	}
	for _, fn := range []string{"activity_value_decisions_user_match", "device_value_rules_user_match", "activity_value_check_cache_user_match"} {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_proc WHERE proname = $1`, fn).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", fn, err)
		}
		if n != 0 {
			t.Errorf("function %s still exists after down", fn)
		}
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-apply up: %v", err)
	}
	for _, tbl := range tables {
		if !tableExists(tbl) {
			t.Errorf("%s missing after re-applied up", tbl)
		}
		var rls bool
		if err := tx.QueryRow(ctx, `SELECT relrowsecurity FROM pg_class WHERE oid = $1::regclass`, "public."+tbl).Scan(&rls); err != nil {
			t.Fatalf("relrowsecurity %s: %v", tbl, err)
		}
		if !rls {
			t.Errorf("%s: row level security not enabled after up", tbl)
		}
	}
	if n := leaseColumns(); n != 4 {
		t.Errorf("background_jobs lease columns after up = %d, want 4", n)
	}
	var leaseIndex bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.background_jobs_lease') IS NOT NULL`).Scan(&leaseIndex); err != nil {
		t.Fatalf("lease index: %v", err)
	}
	if !leaseIndex {
		t.Error("background_jobs_lease index missing after up")
	}
}
