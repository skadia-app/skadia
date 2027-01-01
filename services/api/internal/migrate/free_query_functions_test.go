package migrate

import (
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/queryrights"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const functionRightsTopic = "_free_query_function_rights.up.sql"

// functionRights lists the functions outside PostgreSQL itself that each role
// of the installation, and one an operator added, can call.
func functionRights(t *testing.T, pool *pgxpool.Pool, operator string) map[string]string {
	t.Helper()
	return textRows(t, pool, `
		SELECT concat_ws(' ', r.rolname, n.nspname, p.oid::regprocedure), 'EXECUTE'
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		CROSS JOIN (SELECT dbrole AS rolname FROM skadia_rules.identities
			UNION SELECT rolname FROM skadia_rules.legacy_roles UNION SELECT '`+operator+`') r
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'skadia_rules')
			AND has_function_privilege(r.rolname, p.oid, 'EXECUTE')`)
}

// keepFunctions leaves out the functions that later migrations have added, and
// the role of the ML service, which is newer as well.
func keepFunctions(rights, functions map[string]string) map[string]string {
	rights = maps.Clone(rights)
	maps.DeleteFunc(rights, func(key, _ string) bool {
		role, function, _ := strings.Cut(key, " ")
		_, known := functions[function]
		return !known || strings.HasPrefix(role, "sk_task_ml_")
	})
	return rights
}

func installedFunctions(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	return textRows(t, pool, `SELECT concat_ws(' ', n.nspname, p.oid::regprocedure), ''
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace`)
}

// otherRoles leaves out the role of the free queries.
func otherRoles(t *testing.T, pool *pgxpool.Pool, rights map[string]string) map[string]string {
	t.Helper()
	var agent string
	if err := pool.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_sql_agent')").Scan(&agent); err != nil {
		t.Fatal(err)
	}
	rights = maps.Clone(rights)
	maps.DeleteFunc(rights, func(key, _ string) bool { return strings.HasPrefix(key, agent+" ") })
	return rights
}

// installBeforeFunctionRights installs the schema that preceded the limit.
func installBeforeFunctionRights(t *testing.T, pool *pgxpool.Pool) (all []embeddedMigration, at int) {
	t.Helper()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at = slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, functionRightsTopic) })
	if at < 1 {
		t.Fatal("missing migration")
	}
	if _, err := CurrentVersion(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	for _, m := range all[:at] {
		if err := applyPendingMigration(t.Context(), pool, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := registerIntermediateTables(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return all, at
}

func checkFreeQueries(t *testing.T, pool *pgxpool.Pool) error {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var role string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_sql_agent')").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	return queryrights.Check(t.Context(), tx)
}

// The other roles keep their functions, also when several programs start
// together. Rolling back returns the earlier rights.
func TestFreeQueryFunctions_UpgradeAndRollback(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	all, at := installBeforeFunctionRights(t, pool)
	database := pool.Config().ConnConfig.Database
	operator := database + "_operator"
	execRuleSQL(t, pool, `CREATE ROLE `+operator+`; COMMENT ON ROLE `+operator+` IS 'Skadia database role for `+database+`';
		GRANT CONNECT ON DATABASE `+database+` TO `+operator)
	before, functions := functionRights(t, pool, operator), installedFunctions(t, pool)
	grants := startupGrants(t, pool)
	if err := checkFreeQueries(t, pool); !errors.Is(err, queryrights.ErrOpen) {
		t.Fatalf("check before the upgrade = %v, want ErrOpen", err)
	}

	runs := make(chan error)
	for range 4 {
		go func() { runs <- Run(t.Context(), pool) }()
	}
	for range 4 {
		if err := <-runs; err != nil {
			t.Error(err)
		}
	}
	if err := checkFreeQueries(t, pool); err != nil {
		t.Fatal(err)
	}
	after := keepFunctions(functionRights(t, pool, operator), functions)
	requireSame(t, "functions of the other roles", otherRoles(t, pool, after), otherRoles(t, pool, before))
	if len(after) == len(otherRoles(t, pool, after)) {
		t.Error("free queries have no functions")
	}

	for _, m := range slices.Backward(all[at:]) {
		down, err := os.ReadFile("migrations/" + strings.TrimSuffix(m.name, ".up.sql") + ".down.sql")
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
	}
	// The next start writes the rules again that a rollback has reset.
	if err := registerIntermediateTables(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "functions after rollback", functionRights(t, pool, operator), before)
	requireSame(t, "grants after rollback", startupGrants(t, pool), grants)
}

// Functions that appear after the start turn free queries off, and the next
// start limits them.
func TestFreeQueryFunctions_NewFunctions(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Run(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sql string }{
		{"new function", `CREATE FUNCTION synthetic_helper() RETURNS int LANGUAGE sql AS 'SELECT 1'`},
		{"new version of a function", `DROP FUNCTION IF EXISTS synthetic_helper(); CREATE FUNCTION synthetic_helper(int) RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT 1'`},
		{"recreated extension", `DROP EXTENSION IF EXISTS fuzzystrmatch; CREATE EXTENSION fuzzystrmatch`},
		{"function in the register", `INSERT INTO skadia_rules.routine(signature, callers) SELECT p.oid::regprocedure, '{account}' FROM pg_proc p WHERE proname = 'st_asmvtgeom'; UPDATE skadia_rules.installation SET auxiliary = NULL; CREATE FUNCTION synthetic_other() RETURNS int LANGUAGE sql AS 'SELECT 1'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execRuleSQL(t, pool, tc.sql)
			if err := checkFreeQueries(t, pool); !errors.Is(err, queryrights.ErrOpen) {
				t.Fatalf("check = %v, want ErrOpen", err)
			}
			if err := Run(t.Context(), pool); err != nil {
				t.Fatal(err)
			}
			if err := checkFreeQueries(t, pool); err != nil {
				t.Fatal(err)
			}
			var grouped int
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM skadia_rules.routine r
				JOIN pg_proc p ON p.oid = to_regprocedure(r.signature), aclexplode(p.proacl) a
				WHERE a.grantee = public.skadia_db_role('skadia_functions')::regrole`).Scan(&grouped); err != nil || grouped != 0 {
				t.Errorf("%d functions with named callers are open to the group: %v", grouped, err)
			}
		})
	}
}

// The group carries functions only. A role with more is refused at the start.
func TestFreeQueryFunctions_Group(t *testing.T) {
	pool := testdb.Open(t)
	for name, sql := range map[string]string{
		"table":      `GRANT SELECT ON public.tags TO %1$I`,
		"column":     `GRANT SELECT (id) ON public.tags TO %1$I`,
		"row rule":   `CREATE POLICY synthetic_rule ON public.tags TO %1$I USING (true)`,
		"object":     `ALTER FUNCTION public.health_sleep_seconds OWNER TO %1$I`,
		"schema":     `GRANT USAGE ON SCHEMA public TO %1$I`,
		"database":   `DO $$ BEGIN EXECUTE format('GRANT TEMPORARY ON DATABASE %%I TO %1$I', current_database()); END $$`,
		"membership": `CREATE ROLE synthetic_parent; GRANT synthetic_parent TO %1$I`,
		"login":      `ALTER ROLE %1$I LOGIN`,
		"free query": `GRANT %1$I TO %2$I`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			if _, err := tx.Exec(t.Context(), "SELECT skadia_rules.install_roles()"); err != nil {
				t.Fatalf("installed state: %v", err)
			}
			var statement string
			if err := tx.QueryRow(t.Context(), `SELECT format($1, public.skadia_db_role('skadia_functions'),
				public.skadia_db_role('skadia_sql_agent'))`, sql).Scan(&statement); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), "SELECT skadia_rules.install_roles()"); err == nil || !strings.Contains(err.Error(), "Restore the role") {
				t.Errorf("install_roles = %v, want a refusal", err)
			}
		})
	}
}

// A login that does not own the extensions cannot limit their functions. The
// program still starts, no other role loses a function, and free queries stay off.
func TestFreeQueryFunctions_LoginWithoutExtensions(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	installBeforeFunctionRights(t, pool)
	database := pool.Config().ConnConfig.Database
	owner := database + "_owner"
	// The login owns the whole installation except for the extensions.
	execRuleSQL(t, pool, `CREATE ROLE `+owner+` CREATEROLE;
		GRANT ALL ON DATABASE `+database+` TO `+owner+`;
		GRANT EXECUTE ON FUNCTION set_config TO `+owner+`;
		DO $$ DECLARE object text; BEGIN
			FOR object IN
				WITH own AS (SELECT oid FROM pg_namespace WHERE nspname IN ('public', 'dem', 'skadia_account', 'skadia_task', 'skadia_rules')),
				provided AS (SELECT objid FROM pg_depend WHERE deptype = 'e')
				SELECT 'SCHEMA ' || oid::regnamespace FROM own
				UNION ALL SELECT format('ROUTINE %s', oid::regprocedure) FROM pg_proc
					WHERE pronamespace IN (TABLE own) AND oid NOT IN (TABLE provided)
				UNION ALL SELECT format('%s %s', CASE relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END, oid::regclass)
					FROM pg_class WHERE relnamespace IN (TABLE own) AND relkind IN ('r', 'p', 'v', 'm', 'S') AND oid NOT IN (TABLE provided)
						AND NOT EXISTS (SELECT FROM pg_depend WHERE classid = 'pg_class'::regclass AND objid = pg_class.oid AND deptype IN ('a', 'i') AND relkind = 'S') LOOP
				EXECUTE format('ALTER %s OWNER TO `+owner+`', object);
			END LOOP;
		END $$`)
	defer execRuleSQL(t, pool, `REASSIGN OWNED BY `+owner+` TO CURRENT_USER; DROP OWNED BY `+owner+`; DROP ROLE `+owner)
	before, functions := functionRights(t, pool, owner), installedFunctions(t, pool)

	config := pool.Config().Copy()
	config.ConnConfig.RuntimeParams["role"] = owner
	login, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer login.Close()
	for range 2 {
		if err := Run(t.Context(), login); err != nil {
			t.Fatal(err)
		}
		if err := checkFreeQueries(t, pool); !errors.Is(err, queryrights.ErrOpen) {
			t.Fatalf("check = %v, want ErrOpen", err)
		}
	}
	requireSame(t, "functions of the other roles", otherRoles(t, pool, keepFunctions(functionRights(t, pool, owner), functions)), otherRoles(t, pool, before))
}

// The tile service keeps the functions its tiles need.
func TestFreeQueryFunctions_TileService(t *testing.T) {
	pool := testdb.Open(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	var role string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_tiles')").Scan(&role); err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, tx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize())
	var size int
	if err := tx.QueryRow(t.Context(), `WITH bounds AS (SELECT ST_TileEnvelope(0, 0, 0) AS area)
		SELECT length(ST_AsMVT(tile, 'synthetic')) FROM (SELECT ST_AsMVTGeom(ST_Transform(ST_CurveToLine(
			ST_GeomFromText('POINT(7 47)', 4326)), 3857), ST_TileEnvelope(0, 0, 0, margin => 0.015625), 4096, 64, true) AS geom
			FROM bounds WHERE ST_Transform(ST_GeomFromText('POINT(7 47)', 4326), 3857) && area) tile`).Scan(&size); err != nil || size == 0 {
		t.Fatalf("tile of %d bytes: %v", size, err)
	}
}

// revokedFunctions finds statements that take a function only from PUBLIC. The
// other roles have an existing function through the group, so a migration has
// to name the group too or enter the function in skadia_rules.routine.
func revokedFunctions(sql string) (names []string) {
	sql = regexp.MustCompile(`--[^\n]*`).ReplaceAllString(sql, "")
	if strings.Contains(sql, "skadia_functions") || strings.Contains(sql, "skadia_rules.routine") {
		return nil
	}
	created := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?i)\bCREATE\s+(?:FUNCTION|PROCEDURE)\s+(?:\w+\.)?(\w+)`).FindAllStringSubmatch(sql, -1) {
		created[strings.ToLower(m[1])] = true
	}
	for _, m := range regexp.MustCompile(`(?is)\bREVOKE\s[^;]*?\bON\s+(?:ALL\s+)?(?:FUNCTION|PROCEDURE|ROUTINE)S?\s+([^;]*?)\sFROM\s[^;]*\bPUBLIC\b`).FindAllStringSubmatch(sql, -1) {
		functions := regexp.MustCompile(`(?:\w+\.)?(\w+)\s*\(`).FindAllStringSubmatch(m[1], -1)
		if len(functions) == 0 {
			// A list built at run time, or a name without arguments.
			names = append(names, strings.TrimSpace(m[1]))
		}
		for _, f := range functions {
			if name := strings.ToLower(f[1]); !created[name] {
				names = append(names, name)
			}
		}
	}
	return names
}

func TestLaterMigrationsRevokeFunctionsFromTheGroup(t *testing.T) {
	for sql, want := range map[string][]string{
		"REVOKE EXECUTE ON FUNCTION public.synthetic(uuid), other() FROM PUBLIC;":                                            {"synthetic", "other"},
		"revoke all on routine synthetic(numeric(4,2)) from public, x;":                                                      {"synthetic", "numeric"},
		"CREATE FUNCTION synthetic() RETURNS int; REVOKE EXECUTE ON FUNCTION synthetic() FROM PUBLIC;":                       nil,
		"CREATE OR REPLACE FUNCTION synthetic() RETURNS int; REVOKE ALL ON FUNCTION synthetic() FROM PUBLIC;":                {"synthetic"},
		"REVOKE EXECUTE ON FUNCTION synthetic() FROM PUBLIC; INSERT INTO skadia_rules.routine VALUES ('synthetic()', '{}');": nil,
		"REVOKE SELECT ON tags FROM PUBLIC;":                                                                                 nil,
	} {
		if got := revokedFunctions(sql); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", sql, got, want)
		}
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, functionRightsTopic) })
	for _, m := range all[at+1:] {
		sql, err := migrationFS.ReadFile("migrations/" + m.name)
		if err != nil {
			t.Fatal(err)
		}
		if names := revokedFunctions(string(sql)); len(names) != 0 {
			t.Errorf("%s: also revoke %v from the group skadia_functions, or enter them in skadia_rules.routine", m.name, names)
		}
	}
}
