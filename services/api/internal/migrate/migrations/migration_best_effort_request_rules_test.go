package migrations_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_BestEffortRequestRules_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "best_effort_request_rules")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(statement string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, statement, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("expected true, got %v (%v): %s", ok, err, statement)
		}
	}

	exec(down)
	exec(`ALTER TABLE public.best_efforts ENABLE ROW LEVEL SECURITY`)
	exec(`CREATE POLICY synthetic_operator_policy ON public.best_efforts FOR SELECT TO PUBLIC USING (category = 'dist_5km')`)
	// A separate legitimate parent rule can narrow what the account can see.
	exec(`CREATE POLICY synthetic_parent_filter ON public.activities AS RESTRICTIVE FOR SELECT TO PUBLIC USING (sport_type = 'running')`)
	first, second := uuid.New(), uuid.New()
	a, b := uuid.New(), uuid.New()
	for _, fixture := range [][2]uuid.UUID{{first, a}, {second, b}} {
		exec(`INSERT INTO public.users (id, username, registration_source) VALUES ($1, $1::uuid::text, 'test')`, fixture[0])
		exec(`INSERT INTO public.activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'running', now())`, fixture[1], fixture[0])
		exec(`INSERT INTO public.best_efforts (user_id, activity_id, category, sport_group, achieved_at, elapsed_time_s)
		      VALUES ($1, $2, 'dist_5km', 'running', now(), 1000)`, fixture[0], fixture[1])
		exec(`INSERT INTO public.best_effort_exclusions (user_id, activity_id, category) VALUES ($1, $2, 'dist_10km')`, fixture[0], fixture[1])
	}
	// Both rows reference activities belonging to the account, but only the
	// allowed category and a visible parent should be available on requests.
	exec(`INSERT INTO public.best_efforts (user_id, activity_id, category, sport_group, achieved_at, elapsed_time_s)
	      VALUES ($1, $2, 'dist_10km', 'running', now(), 2000)`, first, a)
	hidden := uuid.New()
	exec(`INSERT INTO public.activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'walking', now())`, hidden, first)
	exec(`INSERT INTO public.best_efforts (user_id, activity_id, category, sport_group, achieved_at, elapsed_time_s)
	      VALUES ($1, $2, 'dist_5km', 'running', now(), 1000)`, first, hidden)
	exec(`INSERT INTO public.best_effort_exclusions (user_id, activity_id, category) VALUES ($1, $2, 'dist_10km')`, first, hidden)

	exec(up)
	assert(`SELECT has_table_privilege(role_name, 'public.best_efforts', 'SELECT')
	               AND NOT has_table_privilege(role_name, 'public.best_efforts', 'INSERT,UPDATE,DELETE')
	               AND has_table_privilege(role_name, 'public.best_effort_exclusions', 'SELECT')
	               AND has_table_privilege(role_name, 'public.best_effort_exclusions', 'INSERT')
	               AND has_table_privilege(role_name, 'public.best_effort_exclusions', 'DELETE')
	               AND NOT has_table_privilege(role_name, 'public.best_effort_exclusions', 'UPDATE')
	               AND NOT has_any_column_privilege(role_name, 'public.users', 'SELECT')
	        FROM public.skadia_db_role('skadia_request') AS grant_role(role_name)`)
	for _, fixture := range [][2]uuid.UUID{{first, a}, {second, b}} {
		testdb.SetRequestAccount(t, tx, fixture[0].String())
		assert(`SELECT count(*) = 1 AND bool_and(activity_id = $1) FROM public.best_efforts`, fixture[1])
		assert(`SELECT count(*) = 1 AND bool_and(activity_id = $1) FROM public.best_effort_exclusions`, fixture[1])
		exec(`RESET ROLE`)
	}
	testdb.SetRequestAccount(t, tx, "")
	assert(`SELECT NOT EXISTS (SELECT FROM public.best_efforts) AND NOT EXISTS (SELECT FROM public.best_effort_exclusions)`)
	exec(`RESET ROLE`)
	exec(down)
	assert(`SELECT (SELECT relrowsecurity FROM pg_catalog.pg_class WHERE oid = 'public.best_efforts'::regclass)
	               AND NOT (SELECT relrowsecurity FROM pg_catalog.pg_class WHERE oid = 'public.best_effort_exclusions'::regclass)
	               AND EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = 'public.best_efforts'::regclass AND polname = 'synthetic_operator_policy')
	               AND NOT EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name IN ('best_efforts', 'best_effort_exclusions'))
	               AND NOT has_table_privilege(public.skadia_db_role('skadia_request'), 'public.best_efforts', 'SELECT')
	               AND NOT has_table_privilege(public.skadia_db_role('skadia_request'), 'public.best_effort_exclusions', 'SELECT,INSERT,DELETE')
	               AND (SELECT count(*) = 4 FROM public.best_efforts WHERE user_id IN ($1, $2))
	               AND (SELECT count(*) = 3 FROM public.best_effort_exclusions WHERE user_id IN ($1, $2))`, first, second)
	exec(up)
}

func TestMigration_BestEffortRequestRules_PreservesExistingDirectGrant(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "best_effort_request_rules")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `GRANT INSERT ON TABLE public.best_effort_exclusions TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	attempt, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, upErr := attempt.Exec(ctx, up)
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if upErr == nil || !strings.Contains(upErr.Error(), "overlapping direct request grant") {
		t.Fatalf("expected the upgrade to leave the existing direct grant alone: %v", upErr)
	}
	var intact bool
	if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1::name, 'public.best_effort_exclusions', 'INSERT')
		AND NOT has_table_privilege($1::name, 'public.best_effort_exclusions', 'SELECT,DELETE')
		AND NOT has_table_privilege($1::name, 'public.best_efforts', 'SELECT')
		AND NOT EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name IN ('best_efforts', 'best_effort_exclusions'))`, role).Scan(&intact); err != nil || !intact {
		t.Fatalf("existing table grant and pre-upgrade state must be intact: %v (%v)", intact, err)
	}
}

func TestMigration_BestEffortRequestRules_PreservesChangedPolicyOnRollback(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "best_effort_request_rules")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `ALTER POLICY request_best_effort_read ON public.best_efforts USING (false)`); err != nil {
		t.Fatal(err)
	}
	attempt, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, downErr := attempt.Exec(ctx, down)
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if downErr == nil || !strings.Contains(downErr.Error(), "policy definitions changed") {
		t.Fatalf("expected rollback to preserve the changed policy: %v", downErr)
	}
	var intact bool
	if err := tx.QueryRow(ctx, `SELECT has_table_privilege(public.skadia_db_role('skadia_request'), 'public.best_efforts', 'SELECT')
		AND EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = 'public.best_efforts'::regclass
		            AND polname = 'request_best_effort_read' AND pg_get_expr(polqual, polrelid) = 'false')`).Scan(&intact); err != nil || !intact {
		t.Fatalf("operator policy and existing grant must be intact: %v (%v)", intact, err)
	}
}
