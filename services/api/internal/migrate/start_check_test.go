package migrate

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

func TestStartCheck(t *testing.T) {
	pool := installedPool(t)
	program, err := LatestEmbeddedVersion()
	if err != nil {
		t.Fatal(err)
	}
	role := func(command, role string) string {
		return `DO $$ BEGIN EXECUTE format('` + command + `',skadia_db_role('` + role + `')); END $$`
	}
	group := func(command string) string {
		return `DO $$ BEGIN EXECUTE format('` + command + `',skadia_db_role('skadia_functions'),skadia_db_role('skadia_account')); END $$`
	}
	const newer = "UPDATE schema_migrations SET version=version+1;"
	for _, tc := range []struct {
		name, change string
		// want lists parts of the error. Without any the server starts.
		want []string
	}{
		{"installed", "SELECT", nil},
		{"no superuser", "CREATE ROLE synthetic_start_check NOLOGIN; GRANT pg_read_all_data TO synthetic_start_check; SET LOCAL ROLE synthetic_start_check", nil},
		{"older schema", "UPDATE schema_migrations SET version=version-1", []string{"The schema is at version", "api setup"}},
		{"failed migration", "UPDATE schema_migrations SET dirty=true", []string{"with a failed migration", "api setup"}},
		{"newer schema", newer + "UPDATE skadia_rules.installation SET target=target+1,defined=skadia_rules.defined_for()", nil},
		{"newer schema without its rules", newer, []string{"not completely installed", "newest version"}},
		{"interrupted installation", "UPDATE skadia_rules.installation SET ready=false", []string{"not completely installed"}},
		{"released table", "INSERT INTO skadia_rules.released VALUES ('gear')", []string{"released for a schema change: gear", "api setup"}},
		{"policy", "DROP POLICY sk_rule_account ON gear", []string{"differ from the installed ones: gear"}},
		{"row security", "ALTER TABLE gear DISABLE ROW LEVEL SECURITY", []string{"differ from the installed ones: gear"}},
		{"removed right", role("REVOKE SELECT ON osm_ways FROM %I", "skadia_account"), []string{"differ from the installed ones: osm_ways"}},
		{"additional right", role("GRANT SELECT ON users TO %I", "skadia_account"), []string{"differ from the installed ones: users"}},
		{"right on a function", "GRANT EXECUTE ON FUNCTION skadia_register_push_device(text,text,text) TO PUBLIC", []string{"rights of views or functions"}},
		{"right of everyone", "GRANT SELECT ON gear TO PUBLIC; UPDATE skadia_rules.applied a SET actual=skadia_rules.actual(c) FROM skadia_rules.class c WHERE a.rel='gear' AND c.rel='gear'",
			[]string{"Everyone has rights on gear", "Revoke"}},
		{"column for everyone", "GRANT SELECT (name) ON gear TO PUBLIC", []string{"Everyone has rights on gear"}},
		{"membership", role("GRANT pg_read_all_data TO %I", "skadia_account"), []string{"additional rights", "remove memberships"}},
		{"no function group", group("REVOKE %I FROM %I"), []string{"do not belong to the role", "skadia_account", "api setup"}},
		{"function group with admin", group("GRANT %I TO %I WITH ADMIN TRUE"), []string{"additional rights"}},
		{"function group with set", group("GRANT %I TO %I WITH SET TRUE"), []string{"additional rights"}},
		{"attribute", role("ALTER ROLE %I LOGIN", "skadia_tool_ro"), []string{"additional rights"}},
		{"schema", role("REVOKE USAGE ON SCHEMA dem FROM %I", "skadia_account"), []string{"cannot use the schema dem"}},
		{"function", "CREATE OR REPLACE FUNCTION skadia_account_active(p_user_id uuid) RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER AS 'SELECT true'",
			[]string{"skadia_account_active(uuid) differs from its installed definition", "Restore it from the migrations"}},
		{"function in the policies", "CREATE OR REPLACE FUNCTION skadia_account.visible_row(parent regclass, col name, key anyelement) RETURNS boolean LANGUAGE sql STABLE AS 'SELECT true'",
			[]string{"visible_row(regclass,name,anyelement) differs from its installed definition"}},
		{"own function", `CREATE FUNCTION public.synthetic_own() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
			UPDATE skadia_rules.installation SET defined=NULL; SELECT skadia_rules.record_definitions(); DROP FUNCTION public.synthetic_own()`, nil},
		{"own schema", "CREATE SCHEMA synthetic_other; CREATE TABLE synthetic_other.notes(id int); GRANT SELECT ON synthetic_other.notes TO PUBLIC", nil},
		{"view", "ALTER VIEW gear_cost_summary SET (security_invoker=false)", []string{"gear_cost_summary differs from its installed definition"}},
		{"map trigger", "ALTER EVENT TRIGGER skadia_map_ddl DISABLE", []string{"skadia_map_ddl differs"}},
		{"unregistered table", "CREATE TABLE synthetic_extra(id int)", []string{"synthetic_extra is not registered", "Register a class", "move or remove the table"}},
		{"unregistered map data", "CREATE TABLE synthetic_region(source_region text); CREATE TABLE osm_ways_repair(id int)", nil},
		{"missing table", "INSERT INTO skadia_rules.class(rel,kind) VALUES ('synthetic_gone','system')", []string{"synthetic_gone is not registered as expected"}},
		{"missing function", "INSERT INTO skadia_rules.routine VALUES ('synthetic_gone(uuid)','{}')", []string{"Missing function synthetic_gone(uuid)", "Restore it from a backup"}},
		{"closed table", "UPDATE skadia_rules.class SET blocked=true WHERE rel='gear'", []string{"gear was closed"}},
		{"two problems", "DROP POLICY sk_rule_account ON gear; CREATE TABLE synthetic_extra(id int)", []string{"installed ones: gear", "synthetic_extra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // The change is only for this case.
			if _, err := tx.Exec(t.Context(), tc.change); err != nil {
				t.Fatal(err)
			}
			err = startProblems(t.Context(), tx, program)
			if (err == nil) != (len(tc.want) == 0) {
				t.Fatalf("start: %v, want %q", err, tc.want)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("%q is missing in: %v", part, err)
				}
			}
		})
	}

	t.Run("setup repairs the rights", func(t *testing.T) {
		execRuleSQL(t, pool, "DROP POLICY sk_rule_account ON gear")
		if err := CheckStart(t.Context(), pool); err == nil {
			t.Fatal("started without a policy")
		}
		if err := Run(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		if err := CheckStart(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("two servers at once", func(t *testing.T) {
		execRuleSQL(t, pool, "DROP POLICY sk_rule_account ON gear")
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				if errs[i] = Run(t.Context(), pool); errs[i] == nil {
					errs[i] = CheckStart(t.Context(), pool)
				}
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
	})
	// The limit of the free queries takes a function that is new in the register
	// from the group, after the rules have recorded its rights.
	t.Run("newly registered function", func(t *testing.T) {
		execRuleSQL(t, pool, `INSERT INTO skadia_rules.routine SELECT oid::regprocedure,'{account}' FROM pg_proc WHERE proname='st_asmvtgeom'`)
		if err := Run(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		if err := CheckStart(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another version migrates", func(t *testing.T) { checkStartWaits(t, pool) })
}

// A server that starts while another version migrates waits for the end of
// the migration and judges only its result.
func checkStartWaits(t *testing.T, pool *pgxpool.Pool) {
	lock, err := dbutil.TrySessionLock(t.Context(), pool, dbutil.SchemaMigrationsLockKey, "schema migrations")
	if err != nil || lock == nil {
		t.Fatalf("lock: %v", err)
	}
	defer lock.Unlock()
	execRuleSQL(t, pool, "UPDATE schema_migrations SET version=version+1,dirty=true")
	wait := dbutil.SessionLockWait{Poll: 10 * time.Millisecond, LogEvery: time.Minute, Limit: 50 * time.Millisecond}
	if err := checkStart(t.Context(), pool, wait, startProblems); err == nil || !strings.Contains(err.Error(), "schema migrations lock not acquired") {
		t.Fatalf("check during a migration: %v", err)
	}
	wait.Limit = time.Minute
	result := make(chan error, 1)
	go func() { result <- checkStart(t.Context(), pool, wait, startProblems) }()
	select {
	case err := <-result:
		t.Fatalf("the check did not wait: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	execRuleSQL(t, pool, `UPDATE schema_migrations SET dirty=false;
        UPDATE skadia_rules.installation SET target=target+1,defined=skadia_rules.defined_for()`)
	if !lock.Unlock() {
		t.Fatal("unlock failed")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
