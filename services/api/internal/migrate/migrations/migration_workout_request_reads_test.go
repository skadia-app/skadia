package migrations_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_WorkoutRequestReads_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("expected true: %s (%v)", sql, err)
		}
	}
	exec(down)
	var earlier string
	if err := tx.QueryRow(ctx, `SELECT row_to_json(s)::text FROM public.skadia_previous_request_rls s WHERE relation_name='workouts'`).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	exec(`CREATE POLICY synthetic_workout_filter ON public.workouts AS RESTRICTIVE FOR SELECT TO PUBLIC USING (name IS DISTINCT FROM 'hidden')`)
	exec(`CREATE POLICY synthetic_step_filter ON public.workout_steps FOR SELECT TO PUBLIC USING (message_index = 0)`)
	a, b := uuid.NewString(), uuid.NewString()
	own, foreign, hidden := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, user := range []string{a, b} {
		exec(`INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')`, user)
	}
	for _, row := range [][3]string{{own, a, "visible"}, {foreign, b, "visible"}, {hidden, a, "hidden"}} {
		exec(`INSERT INTO workouts(id,user_id,name) VALUES($1,$2,$3)`, row[0], row[1], row[2])
		exec(`INSERT INTO workout_steps(workout_id,message_index) VALUES($1,0),($1,1)`, row[0])
	}
	activity := uuid.NewString()
	exec(`INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'running',now())`, activity, a)
	exec(up)
	assert(`SELECT NOT has_table_privilege(r,'public.workouts','SELECT')
   AND has_column_privilege(r,'public.workouts','id','SELECT')
   AND has_column_privilege(r,'public.workouts','created_at','SELECT')
   AND has_column_privilege(r,'public.workouts','user_id','SELECT')
   AND NOT has_table_privilege(r,'public.workout_steps','SELECT')
   AND NOT has_column_privilege(r,'public.workout_steps','id','SELECT')
   AND has_column_privilege(r,'public.workout_steps','workout_id','SELECT')
   AND has_column_privilege(r,'public.workout_steps','secondary_custom_target_high','SELECT')
   AND NOT has_table_privilege(r,'public.workout_steps','INSERT,UPDATE,DELETE')
   AND NOT has_any_column_privilege(r,'public.users','SELECT')
   FROM public.skadia_db_role('skadia_request') AS role(r)`)
	assert(`SELECT NOT EXISTS(SELECT FROM pg_policy WHERE polrelid='public.workout_steps'::regclass AND polname='request_workout_read')`)
	for _, row := range [][2]string{{a, own}, {b, foreign}, {a, own}} {
		testdb.SetRequestAccount(t, tx, row[0])
		assert(`SELECT count(id)=1 AND bool_and(id=$1) FROM public.workouts`, row[1])
		assert(`SELECT count(workout_id)=1 AND bool_and(workout_id=$1) FROM public.workout_steps`, row[1])
		exec(`RESET ROLE`)
	}
	testdb.SetRequestAccount(t, tx, "")
	assert(`SELECT NOT EXISTS(SELECT id FROM public.workouts) AND NOT EXISTS(SELECT workout_id FROM public.workout_steps)`)
	exec(`RESET ROLE`)
	exec(down)
	assert(`SELECT has_column_privilege(public.skadia_db_role('skadia_request'),'public.workouts','id','SELECT')
   AND NOT has_column_privilege(public.skadia_db_role('skadia_request'),'public.workouts','name','SELECT')
   AND NOT has_column_privilege(public.skadia_db_role('skadia_request'),'public.workout_steps','workout_id','SELECT')
   AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.workouts'::regclass)
   AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.workout_steps'::regclass)
   AND EXISTS(SELECT FROM pg_policy WHERE polrelid='public.workout_steps'::regclass AND polname='synthetic_step_filter')
   AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name='workout_steps')
   AND (SELECT row_to_json(s)::text=$1 FROM public.skadia_previous_request_rls s WHERE relation_name='workouts')`, earlier)
	testdb.SetRequestAccount(t, tx, a)
	// The older activity reference check still reads only workouts.id.
	exec(`UPDATE public.activities SET workout_id=$2 WHERE id=$1`, activity, own)
	assert(`SELECT workout_id=$2 FROM public.activities WHERE id=$1`, activity, own)
	exec(`RESET ROLE`)
	exec(up)
	assert(`SELECT count(*)=6 FROM public.workout_steps WHERE workout_id IN ($1,$2,$3)`, own, foreign, hidden)
}

func TestMigration_WorkoutRequestReads_PreservesExistingGrant(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err = tx.Exec(t.Context(), down); err != nil {
		t.Fatal(err)
	}
	var role string
	if err = tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), `GRANT SELECT(name) ON public.workouts TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, upErr := attempt.Exec(t.Context(), up)
	if err = attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if upErr == nil || !strings.Contains(upErr.Error(), "overlapping direct request grant") {
		t.Fatalf("existing grant must not be adopted: %v", upErr)
	}
	var ok bool
	if err = tx.QueryRow(t.Context(), `SELECT has_column_privilege($1::name,'public.workouts','name','SELECT') AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name='workout_steps')`, role).Scan(&ok); err != nil || !ok {
		t.Fatalf("grant/prestate lost: %v %v", ok, err)
	}
}

func TestMigration_WorkoutRequestReads_PreservesChangedPolicy(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err = tx.Exec(t.Context(), `ALTER POLICY request_workout_read_account ON public.workout_steps USING(false)`); err != nil {
		t.Fatal(err)
	}
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, downErr := attempt.Exec(t.Context(), down)
	if err = attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if downErr == nil || !strings.Contains(downErr.Error(), "policy definitions changed") {
		t.Fatalf("modified policy must survive rollback: %v", downErr)
	}
}

func TestMigration_WorkoutRequestReads_RequiresLegacyReads(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	for _, tc := range []struct {
		name, change, reason string
	}{
		{name: "identifier grant", change: `REVOKE SELECT(id) ON public.workouts FROM `, reason: "identifier grant is required"},
		{name: "read policy", change: `DROP POLICY request_account ON public.workouts`, reason: "read policy is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			change := tc.change
			if tc.name == "identifier grant" {
				change += pgx.Identifier{role}.Sanitize()
			}
			if _, err := tx.Exec(ctx, change); err != nil {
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
			if upErr == nil || !strings.Contains(upErr.Error(), tc.reason) {
				t.Fatalf("missing legacy contract must stop the upgrade: %v", upErr)
			}
			var unchanged bool
			if err := tx.QueryRow(ctx, `SELECT
				NOT has_column_privilege($1::name,'public.workouts','name','SELECT')
				AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name='workout_steps')
				AND NOT EXISTS(SELECT FROM pg_policy WHERE polname='request_workout_read')`, role).Scan(&unchanged); err != nil || !unchanged {
				t.Fatalf("failed upgrade changed grants or policies: %v (%v)", unchanged, err)
			}
		})
	}
}

func TestMigration_WorkoutRequestReads_PreservesLegacyDeny(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(down)
	exec(`ALTER POLICY request_account ON public.workouts USING(false)`)
	user, workout := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO public.users(id,username,registration_source) VALUES($1,$1::uuid::text,'test')`, user)
	exec(`INSERT INTO public.workouts(id,user_id,name) VALUES($1,$2,'denied template')`, workout, user)
	exec(`INSERT INTO public.workout_steps(workout_id,message_index) VALUES($1,0)`, workout)
	exec(up)
	var fallback bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_policy WHERE polrelid='public.workouts'::regclass AND polname='request_workout_read')`).Scan(&fallback); err != nil || fallback {
		t.Fatalf("workouts must not gain a permissive fallback: %v (%v)", fallback, err)
	}
	testdb.SetRequestAccount(t, tx, user)
	var invisible bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT id FROM public.workouts) AND NOT EXISTS(SELECT workout_id FROM public.workout_steps)`).Scan(&invisible); err != nil || !invisible {
		t.Fatalf("existing deny must continue to apply: %v (%v)", invisible, err)
	}
}

func TestMigration_WorkoutRequestReads_RejectsStepRollbackDrift(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	for _, change := range []string{
		"unchanged",
		`CREATE POLICY synthetic_step_policy ON public.workout_steps FOR SELECT TO PUBLIC USING(false)`,
		`GRANT SELECT ON public.workout_steps TO PUBLIC`,
		`GRANT SELECT(id) ON public.workout_steps TO PUBLIC`,
		`ALTER TABLE public.workout_steps FORCE ROW LEVEL SECURITY`,
		`ALTER TABLE public.workout_steps DISABLE ROW LEVEL SECURITY`,
	} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			tx, err := testdb.OpenOwn(t).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			exec := func(sql string) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			exec(down)
			// Simulate an installation with no pre-existing step access. All
			// setup and subsequent drift remain inside this disposable transaction.
			exec(`DO $fixture$
			DECLARE item record;
			BEGIN
				FOR item IN SELECT polname FROM pg_policy WHERE polrelid='public.workout_steps'::regclass LOOP
					EXECUTE format('DROP POLICY %I ON public.workout_steps', item.polname);
				END LOOP;
				FOR item IN SELECT DISTINCT g.grantee FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) g
				    WHERE c.oid='public.workout_steps'::regclass AND g.grantee<>c.relowner LOOP
					EXECUTE format('REVOKE ALL ON public.workout_steps FROM %s',
					    CASE WHEN item.grantee=0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(item.grantee)) END);
				END LOOP;
				ALTER TABLE public.workout_steps NO FORCE ROW LEVEL SECURITY;
				ALTER TABLE public.workout_steps DISABLE ROW LEVEL SECURITY;
			END $fixture$`)
			exec(up)
			if change == "unchanged" {
				exec(down)
				var restored bool
				if err := tx.QueryRow(ctx, `SELECT NOT relrowsecurity
					AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name='workout_steps')
					FROM pg_class WHERE oid='public.workout_steps'::regclass`).Scan(&restored); err != nil || !restored {
					t.Fatalf("unchanged step configuration must be restored: %v (%v)", restored, err)
				}
				return
			}
			exec(change)
			const stateSQL = `SELECT jsonb_build_object(
				'rls', c.relrowsecurity, 'force', c.relforcerowsecurity, 'acl', c.relacl::text,
				'policies', (SELECT jsonb_agg(row_to_json(p) ORDER BY p.oid) FROM pg_policy p WHERE p.polrelid=c.oid),
				'columns', (SELECT jsonb_agg(jsonb_build_array(a.attname,a.attacl::text) ORDER BY a.attnum) FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0),
				'prestate', (SELECT was_enabled FROM public.skadia_previous_request_rls WHERE relation_name='workout_steps'))::text
				FROM pg_class c WHERE c.oid='public.workout_steps'::regclass`
			var before, after string
			if err := tx.QueryRow(ctx, stateSQL).Scan(&before); err != nil {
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
			if downErr == nil || !strings.Contains(downErr.Error(), "row security configuration changed") {
				t.Fatalf("independent configuration must stop downgrade: %v", downErr)
			}
			if err := tx.QueryRow(ctx, stateSQL).Scan(&after); err != nil || before != after {
				t.Fatalf("downgrade changed protected configuration: %v", err)
			}
		})
	}
}

func TestMigration_WorkoutRequestReads_PreservesChangedColumnGrant(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "workout_request_reads")
	for _, tc := range []struct {
		table, column string
	}{
		{table: "workouts", column: "name"},
		{table: "workout_steps", column: "step_name"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			ctx := t.Context()
			tx, err := testdb.OpenOwn(t).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			// The standard installation already protects both tables. This is
			// not the unprotected-step fixture covered by the drift tests.
			var protected bool
			if err := tx.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(relrowsecurity)
				FROM pg_class WHERE oid IN ('public.workouts'::regclass,'public.workout_steps'::regclass)`).Scan(&protected); err != nil || !protected {
				t.Fatalf("expected standard workout row security: %v (%v)", protected, err)
			}
			var role string
			if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "GRANT SELECT ("+pgx.Identifier{tc.column}.Sanitize()+
				") ON TABLE "+pgx.Identifier{"public", tc.table}.Sanitize()+" TO "+
				pgx.Identifier{role}.Sanitize()+" WITH GRANT OPTION"); err != nil {
				t.Fatal(err)
			}
			const stateSQL = `SELECT jsonb_agg(jsonb_build_object(
				'relation', c.relname, 'rls', c.relrowsecurity, 'force', c.relforcerowsecurity, 'acl', c.relacl::text,
				'policies', (SELECT jsonb_agg(row_to_json(p) ORDER BY p.oid) FROM pg_policy p WHERE p.polrelid=c.oid),
				'columns', (SELECT jsonb_agg(jsonb_build_array(a.attname,a.attacl::text) ORDER BY a.attnum) FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0),
				'prestate', (SELECT row_to_json(s) FROM public.skadia_previous_request_rls s WHERE s.relation_name=c.relname)
				) ORDER BY c.oid)::text
				FROM pg_class c WHERE c.oid IN ('public.workouts'::regclass,'public.workout_steps'::regclass)`
			var before, after string
			if err := tx.QueryRow(ctx, stateSQL).Scan(&before); err != nil {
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
			if downErr == nil || !strings.Contains(downErr.Error(), "installed column grant changed") {
				t.Fatalf("operator grant option must stop downgrade: %v", downErr)
			}
			if err := tx.QueryRow(ctx, stateSQL).Scan(&after); err != nil || before != after {
				t.Fatalf("failed downgrade changed grants, policies or prior state: %v", err)
			}
			var preserved bool
			if err := tx.QueryRow(ctx, `SELECT has_column_privilege($1::name,$2,$3,'SELECT WITH GRANT OPTION')`,
				role, "public."+tc.table, tc.column).Scan(&preserved); err != nil || !preserved {
				t.Fatalf("operator grant option was lost: %v (%v)", preserved, err)
			}
		})
	}
}
