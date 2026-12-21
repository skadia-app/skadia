package migrations_test

// Integration test for the activity_value_decisions_sql_agent_access
// migration: the SQL agent role reads only the requesting user's value
// decisions. Requires TEST_DATABASE_URL pointing at a fully migrated test
// database; everything runs in transactions that are rolled back.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestMigration_ActivityValueDecisionsSQLAgentAccess_GrantPolicyAndRoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	var hasSelect bool
	if err := pool.QueryRow(ctx,
		`SELECT has_table_privilege(public.skadia_db_role('skadia_sql_agent'), 'public.activity_value_decisions', 'SELECT')`,
	).Scan(&hasSelect); err != nil {
		t.Fatalf("check SELECT privilege: %v", err)
	}
	if !hasSelect {
		t.Fatal("skadia_sql_agent lacks SELECT on activity_value_decisions")
	}
	var rls bool
	if err := pool.QueryRow(ctx,
		`SELECT relrowsecurity FROM pg_class WHERE oid = 'public.activity_value_decisions'::regclass`,
	).Scan(&rls); err != nil || !rls {
		t.Fatalf("RLS on activity_value_decisions: enabled=%v err=%v", rls, err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	userA, userB := uuid.NewString(), uuid.NewString()
	actA, actB := uuid.NewString(), uuid.NewString()
	for _, u := range []struct{ user, act string }{{userA, actA}, {userB, actB}} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			u.user, "vd_agent_"+u.user[:8], "vd_agent_"+u.user[:8]+"@example.test"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO activities (id, user_id, title, sport_type, started_at) VALUES ($1, $2, 'Synthetic', 'running', NOW())`,
			u.act, u.user); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin) VALUES ($1, $2, 'distance', 'file', 'auto')`,
			u.act, u.user); err != nil {
			t.Fatalf("insert value decision: %v", err)
		}
	}

	// Mirror ExecuteSQL: set the user before switching to the agent role.
	countAsAgent := func(q pgx.Tx, uid string) int {
		t.Helper()
		if _, err := q.Exec(ctx, `RESET ROLE`); err != nil {
			t.Fatalf("RESET ROLE: %v", err)
		}
		if _, err := q.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, uid); err != nil {
			t.Fatalf("set app.current_user_id: %v", err)
		}
		if _, err := q.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_sql_agent'), true)`); err != nil {
			t.Fatalf("SET LOCAL ROLE skadia_sql_agent: %v", err)
		}
		var n int
		if err := q.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_value_decisions WHERE activity_id IN ($1, $2)`, actA, actB,
		).Scan(&n); err != nil {
			t.Fatalf("count decisions as %s: %v", uid, err)
		}
		return n
	}
	if n := countAsAgent(tx, userA); n != 1 {
		t.Fatalf("user A sees %d decisions, want only its own", n)
	}
	var owner string
	if err := tx.QueryRow(ctx, `SELECT user_id::text FROM activity_value_decisions WHERE activity_id IN ($1, $2)`,
		actA, actB).Scan(&owner); err != nil || owner != userA {
		t.Fatalf("user A sees the decision of %q (err %v), want its own", owner, err)
	}
	if n := countAsAgent(tx, uuid.NewString()); n != 0 {
		t.Fatalf("an unrelated user sees %d decisions, want none", n)
	}
	// Without a user the policy matches no row instead of failing.
	if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
		t.Fatalf("RESET ROLE: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear app.current_user_id: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('role', public.skadia_db_role('skadia_sql_agent'), true)`); err != nil {
		t.Fatalf("SET LOCAL ROLE skadia_sql_agent: %v", err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM activity_value_decisions WHERE activity_id IN ($1, $2)`, actA, actB).Scan(&n); err != nil || n != 0 {
		t.Fatalf("without a user: %d rows (err %v), want none", n, err)
	}
	_ = tx.Rollback(ctx)

	// Down removes the grant and the policy, up restores both.
	downSQL := readMigrationFileBySuffix(t, "_activity_value_decisions_sql_agent_access.down.sql")
	upSQL := readMigrationFileBySuffix(t, "_activity_value_decisions_sql_agent_access.up.sql")
	rt, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin round-trip tx: %v", err)
	}
	defer rt.Rollback(ctx)
	// Remove later views that use the installation role helper.
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := rt.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	// Replay this historical migration against its original role grants.
	if _, err := rt.Exec(ctx, readMigrationFileBySuffix(t, "_installation_roles.down.sql")); err != nil {
		t.Fatalf("restore historical role grants: %v", err)
	}
	state := func() (bool, int) {
		t.Helper()
		var sel bool
		var pol int
		if err := rt.QueryRow(ctx,
			`SELECT has_table_privilege('skadia_sql_agent', 'public.activity_value_decisions', 'SELECT')`).Scan(&sel); err != nil {
			t.Fatalf("check privilege: %v", err)
		}
		if err := rt.QueryRow(ctx, `
			SELECT COUNT(*) FROM pg_policies
			WHERE schemaname = 'public' AND tablename = 'activity_value_decisions'
			  AND policyname = 'sql_agent_isolation'`).Scan(&pol); err != nil {
			t.Fatalf("count policies: %v", err)
		}
		return sel, pol
	}
	if _, err := rt.Exec(ctx, downSQL); err != nil {
		t.Fatalf("exec down migration: %v", err)
	}
	if sel, pol := state(); sel || pol != 0 {
		t.Fatalf("after down: select=%v policies=%d, want no grant and no policy", sel, pol)
	}
	var roSelect bool
	if err := rt.QueryRow(ctx,
		`SELECT has_table_privilege('skadia_readonly', 'public.activity_value_decisions', 'SELECT')`).Scan(&roSelect); err != nil || !roSelect {
		t.Fatalf("down must keep skadia_readonly's SELECT (select=%v err=%v)", roSelect, err)
	}
	if _, err := rt.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-exec up migration: %v", err)
	}
	if sel, pol := state(); !sel || pol != 1 {
		t.Fatalf("after up: select=%v policies=%d, want grant and one policy", sel, pol)
	}
}
