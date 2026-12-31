package migrate

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// mapTables are the tables that imports and repairs replace.
var mapTables = strings.Fields(`dem.raster_tiles osm_boundaries osm_country_boundary_cells osm_country_boundary_edges
	osm_forests osm_glaciers osm_landuse osm_lifts osm_piste_areas osm_pistes osm_pois osm_railways osm_route_members
	osm_route_regions osm_routes osm_waters osm_waterways osm_way_regions osm_ways osm_wetlands`)

// asLogin gives a login a password, as the setup does, and returns its
// address.
func asLogin(t *testing.T, pool *pgxpool.Pool, base string) string {
	t.Helper()
	u, err := url.Parse(pool.Config().ConnString())
	if err != nil {
		t.Fatal("invalid test URL")
	}
	role, password := dbrole.ForDatabase(base, pool.Config().ConnConfig.Database), uuid.NewString()
	execRuleSQL(t, pool, "ALTER ROLE "+pgx.Identifier{role}.Sanitize()+" PASSWORD '"+password+"'")
	u.User = url.UserPassword(role, password)
	return u.String()
}

func serverLoginPool(t *testing.T, address string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), address)
	if err != nil {
		t.Fatal("open the pool of a login")
	}
	t.Cleanup(pool.Close)
	return pool
}

// owners returns the owner of every map table and of every schema and copy
// that an interrupted import can leave.
func owners(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	return textRows(t, pool, `SELECT c.oid::regclass::text,pg_get_userbyid(relowner)::text FROM pg_class c
        WHERE c.oid=ANY($1::text[]::regclass[]) OR relkind='r' AND (relname LIKE '%\_repair' OR starts_with(relnamespace::regnamespace::text,'staging_'))
        UNION ALL SELECT 'schema '||nspname,pg_get_userbyid(nspowner)::text FROM pg_namespace WHERE starts_with(nspname,'staging_')`, mapTables)
}

func TestServerLogins(t *testing.T) {
	pool := installedPool(t)
	ctx := t.Context()
	setup := func(t *testing.T) {
		t.Helper()
		if err := RunWithServerLogins(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var owner string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	mapLogin := dbrole.ForDatabase(dbrole.MapWork, pool.Config().ConnConfig.Database)
	handedOver := map[string]string{}
	for _, name := range mapTables {
		handedOver[name] = mapLogin
	}
	startCheck := func(t *testing.T, login *pgxpool.Pool) {
		t.Helper()
		if err := CheckServerLogin(ctx, login, true); err != nil {
			t.Error(err)
		}
	}

	// An installation without the logins stays as it was, whatever its map
	// tables are called.
	if created := textRows(t, pool, "SELECT dbrole::text,'' FROM skadia_rules.logins JOIN pg_roles ON rolname=dbrole"); len(created) != 0 {
		t.Fatalf("the migration created %v", created)
	}
	grants, rules := startupGrants(t, pool), ruleSnapshot(t, pool)
	execRuleSQL(t, pool, `CREATE SCHEMA staging_sample; CREATE TABLE staging_sample.osm_ways(id int); CREATE TABLE osm_ways_repair(id int); CREATE TABLE gear_repair(id int, source_region text);
        CREATE SCHEMA staging_operator; CREATE TABLE staging_operator.notes(id int)`)
	setup(t)
	server := serverLoginPool(t, asLogin(t, pool, dbrole.API))
	mapPool := serverLoginPool(t, asLogin(t, pool, dbrole.MapWork))
	startCheck(t, server)

	t.Run("owned tables", func(t *testing.T) {
		if len(mapTables) != 20 {
			t.Fatal("expected 20 tables")
		}
		want := map[string]string{"schema staging_sample": mapLogin, "staging_sample.osm_ways": mapLogin, "osm_ways_repair": mapLogin, "gear_repair": owner,
			"schema staging_operator": owner, "staging_operator.notes": owner}
		maps.Copy(want, handedOver)
		requireSame(t, "owners", owners(t, pool), want)
	})
	execRuleSQL(t, pool, "DROP SCHEMA staging_sample, staging_operator CASCADE; DROP TABLE osm_ways_repair, gear_repair")

	t.Run("start", func(t *testing.T) { checkServerLoginProblems(t, pool) })

	t.Run("repeated and concurrent setup", func(t *testing.T) {
		state := func() []string {
			return append(ruleSnapshot(t, pool), slices.Sorted(maps.Values(textRows(t, pool, "SELECT rolname::text,rolname||xmin::text||coalesce(rolpassword,'') FROM pg_authid WHERE shobj_description(oid,'pg_authid')='Skadia database role for '||current_database()")))...)
		}
		before := state()
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if err := RunWithServerLogins(ctx, pool); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for _, line := range state() {
			if !slices.Contains(before, line) {
				t.Errorf("a further setup changed the installation: %s", line)
			}
		}
	})

	t.Run("objects", func(t *testing.T) { checkServerLoginObjects(t, pool, server, mapPool) })

	t.Run("table in use", func(t *testing.T) {
		execRuleSQL(t, pool, "ALTER TABLE osm_ways OWNER TO "+owner)
		if err := CheckServerLogin(ctx, server, true); err == nil || !strings.Contains(err.Error(), "do not belong to the login for map data: osm_ways.") {
			t.Fatalf("start with a table of another owner: %v", err)
		}
		reader, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reader.Exec(ctx, "SELECT FROM osm_ways"); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(700*time.Millisecond, func() { _ = reader.Rollback(context.Background()) })
		setup(t)
		requireSame(t, "owners", owners(t, pool), handedOver)
		startCheck(t, server)
	})

	// The setup of an earlier version does not know what a newer one wants.
	t.Run("older setup", func(t *testing.T) {
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=version+1; ALTER TABLE osm_ways OWNER TO "+owner)
		before := owners(t, pool)
		setup(t)
		requireSame(t, "owners", owners(t, pool), before)
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=version-1")
		setup(t)
		requireSame(t, "owners", owners(t, pool), handedOver)
		startCheck(t, server)
	})

	t.Run("sessions", func(t *testing.T) { checkServerLoginSessions(t, pool, server, mapPool) })

	// The way back returns the tables and removes the logins.
	t.Run("back and forward", func(t *testing.T) {
		server.Close()
		mapPool.Close()
		at := slices.IndexFunc(all, func(m embeddedMigration) bool { return strings.HasSuffix(m.name, "_server_logins.up.sql") })
		if at < 1 {
			t.Fatal("no migration")
		}
		down, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(all[at].name, ".up.sql")+".down.sql"))
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, pool, string(down))
		execRuleSQL(t, pool, "UPDATE schema_migrations SET version=$1", all[at-1].version)
		if err := Run(ctx, pool); err != nil {
			t.Fatal(err)
		}
		requireSame(t, "rights without the logins", startupGrants(t, pool), grants)
		if !slices.Equal(ruleSnapshot(t, pool), rules) {
			t.Error("the rules differ after the way back and forward")
		}
		setup(t)
		startCheck(t, serverLoginPool(t, asLogin(t, pool, dbrole.API)))
	})
}

// Every condition that keeps a server without the login of the owner from
// starting, on top of the ones TestStartCheck covers.
func checkServerLoginProblems(t *testing.T, pool *pgxpool.Pool) {
	program, err := LatestEmbeddedVersion()
	if err != nil {
		t.Fatal(err)
	}
	login := func(command, base string) string {
		return `DO $$ BEGIN EXECUTE format('` + command + `',skadia_db_role('` + base + `')); END $$`
	}
	const maintenance = "INSERT INTO system_flags(key,value,expires_at) VALUES ('maintenance_mode','synthetic',now()+interval '1 hour')"
	for _, tc := range []struct {
		name, change string
		dev          bool
		// want lists parts of the error. Without any the server starts.
		want []string
	}{
		{"development account", "SELECT", true, nil},
		{"unwanted development account", "SELECT", false, []string{"development account is active", "api setup"}},
		{"no development account", "UPDATE users SET is_active=false", false, nil},
		{"missing development account", "UPDATE users SET is_active=false", true, []string{"development account is missing"}},
		{"used account", "UPDATE users SET username='synthetic'", false, nil},
		{"maintenance", maintenance, true, []string{"maintenance mode", "synthetic"}},
		{"past maintenance", maintenance + "; UPDATE system_flags SET expires_at=now()-interval '1 minute'", true, nil},
		{"removed right", login("REVOKE SELECT ON osm_ways FROM %I", "sk_task_maps"), true, []string{"differ from the installed ones: osm_ways"}},
		{"released table", "INSERT INTO skadia_rules.released VALUES ('gear')", true, []string{"released for a schema change: gear"}},
		{"unregistered table", "CREATE TABLE synthetic_extra(id int)", true, []string{"synthetic_extra is not registered"}},
		{"older schema", "UPDATE schema_migrations SET version=version-1", true, []string{"The schema is at version"}},
		{"newer schema", "UPDATE schema_migrations SET version=version+1; UPDATE skadia_rules.installation SET target=target+1,defined=skadia_rules.defined_for()", true, nil},
		{"owner of a table", "ALTER TABLE osm_ways OWNER TO CURRENT_USER; UPDATE skadia_rules.applied a SET actual=skadia_rules.actual(c) FROM skadia_rules.class c WHERE c.rel=a.rel", true,
			[]string{"do not belong to the login for map data: osm_ways.", "api setup"}},
		{"leftover of an import", "CREATE SCHEMA staging_sample; CREATE TABLE staging_sample.osm_ways(id int)", true, nil},
		{"role of the API", login("REVOKE skadia_account_%s FROM %%I", "skadia_api"), true, []string{"A right is missing: GRANT skadia_account_", "WITH INHERIT FALSE, SET TRUE"}},
		{"additional role", login("GRANT pg_read_all_data TO %I", "skadia_api"), true, []string{"has additional rights", "remove additional memberships"}},
		{"additional role of the map login", login("GRANT skadia_account_%s TO %%I", "skadia_mapwork"), true, []string{"Login skadia_mapwork_", "has additional rights"}},
		{"no functions for the map login", login("REVOKE skadia_functions_%s FROM %%I", "skadia_mapwork"), true, []string{"do not belong to the role skadia_functions_", ": skadia_mapwork_", "api setup"}},
		{"functions for the API", login("GRANT skadia_functions_%s TO %%I WITH INHERIT TRUE, SET FALSE", "skadia_api"), true, []string{"Login skadia_api_", "has additional rights"}},
		{"map login as the role for functions", login("GRANT skadia_functions_%s TO %%I WITH INHERIT TRUE, SET TRUE", "skadia_mapwork"), true, []string{"Login skadia_mapwork_", "has additional rights"}},
		{"inherited role", login("GRANT skadia_account_%s TO %%I WITH INHERIT TRUE", "skadia_api"), true, []string{"has additional rights"}},
		{"additional right", login("GRANT SELECT (id) ON users TO %I", "skadia_mapwork"), true, []string{"has additional rights"}},
		{"right to create in a schema", login("GRANT CREATE ON SCHEMA public TO %I", "skadia_api"), true, []string{"Login skadia_api_", "has additional rights"}},
		{"right to create a schema", login("GRANT CREATE ON DATABASE "+pool.Config().ConnConfig.Database+" TO %I", "skadia_api"), true, []string{"Login skadia_api_", "has additional rights"}},
		{"right to pass on", login("GRANT USAGE ON SCHEMA dem TO %I WITH GRANT OPTION", "skadia_mapwork"), true, []string{"Login skadia_mapwork_", "has additional rights"}},
		{"missing rule for objects", "DROP EVENT TRIGGER skadia_map_ddl", true, []string{"skadia_map_ddl differs"}},
		{"inactive rule for objects", "ALTER EVENT TRIGGER skadia_map_ddl DISABLE", true, []string{"skadia_map_ddl differs"}},
		{"changed rule for objects", "ALTER FUNCTION skadia_rules.map_ddl() SECURITY INVOKER", true, []string{"skadia_map_ddl differs"}},
		{"object of the API", login("CREATE SCHEMA synthetic AUTHORIZATION %I", "skadia_api"), true, []string{"has additional rights"}},
		{"foreign table of the map login", login("ALTER TABLE geo_areas OWNER TO %I", "skadia_mapwork"), true, []string{"has additional rights"}},
		{"attribute", login("ALTER ROLE %I BYPASSRLS", "skadia_api"), true, []string{"has additional rights"}},
		{"missing login", login("ALTER ROLE %I RENAME TO synthetic_renamed", "skadia_mapwork"), true, []string{"Login skadia_mapwork_", "is missing"}},
		{"work schema", login("REVOKE CREATE ON SCHEMA dem FROM %I", "skadia_mapwork"), true, []string{"A right is missing: GRANT CREATE ON SCHEMA dem TO skadia_mapwork_"}},
		{"damaged pages", login("REVOKE SET ON PARAMETER zero_damaged_pages FROM %I", "skadia_mapwork"), true, nil},
		{"function of another login", "CREATE ROLE synthetic_owner SUPERUSER; ALTER FUNCTION skadia_server_logins() OWNER TO synthetic_owner", true, []string{"do not belong to the owner of the installation: skadia_server_logins()"}},
		{"own function of another login", "CREATE ROLE synthetic_owner SUPERUSER; CREATE SCHEMA synthetic_other; CREATE FUNCTION synthetic_other.own() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; ALTER FUNCTION synthetic_other.own() OWNER TO synthetic_owner", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // The change is only for this case.
			change := strings.ReplaceAll(strings.ReplaceAll(tc.change, "_%s", "_"+pool.Config().ConnConfig.Database), "%%I", "%I")
			if _, err := tx.Exec(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			err = readProblems(t.Context(), tx, serverLoginProblemsSQL, program, tc.dev)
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
}

// checkServerLoginObjects checks what the logins may create, also after they
// have assumed a role: tables and their parts, and no temporary one with the
// name of a relation or type of the application.
func checkServerLoginObjects(t *testing.T, pool, server, mapPool *pgxpool.Pool) {
	ctx := t.Context()
	account, activity := uuid.NewString(), uuid.NewString()
	execRuleSQL(t, pool, `INSERT INTO users(id,username) VALUES ($1::uuid,$1::text)`, account)
	defer execRuleSQL(t, pool, "DELETE FROM users WHERE id=$1", account)
	execRuleSQL(t, pool, `WITH a AS (INSERT INTO activities(id,user_id,sport_type,started_at) VALUES ($1,$2,'cycling',now()) RETURNING id),
        g AS (INSERT INTO tags(user_id,name) VALUES ($2,'synthetic') RETURNING id) INSERT INTO activity_tags(activity_id,tag_id) SELECT a.id,g.id FROM a,g`, activity, account)

	database := pool.Config().ConnConfig.Database
	refused := map[string]string{
		"function":            "CREATE FUNCTION pg_temp.synthetic() RETURNS int LANGUAGE sql AS 'SELECT 1'",
		"procedure":           "CREATE PROCEDURE pg_temp.synthetic() LANGUAGE sql AS 'SELECT 1'",
		"aggregate":           "CREATE AGGREGATE pg_temp.synthetic(int) (sfunc=int4pl, stype=int)",
		"operator":            "CREATE OPERATOR pg_temp.@@@ (leftarg=int, rightarg=int, function=int4pl)",
		"type":                "CREATE TYPE pg_temp.synthetic AS (id int)",
		"domain":              "CREATE DOMAIN pg_temp.synthetic AS text CHECK (value<>'')",
		"view":                "CREATE TEMP VIEW synthetic AS SELECT 1 AS id",
		"rule":                "CREATE TEMP TABLE synthetic(id int); CREATE RULE synthetic AS ON INSERT TO synthetic DO INSTEAD NOTHING",
		"trigger":             "CREATE TEMP TABLE synthetic(id int); CREATE TRIGGER synthetic BEFORE UPDATE ON synthetic FOR EACH ROW EXECUTE FUNCTION suppress_redundant_updates_trigger()",
		"cast":                "CREATE TEMP TABLE synthetic(id int); CREATE CAST (synthetic AS text) WITH INOUT",
		"name of a table":     "CREATE TEMP TABLE tags(id int)",
		"name from a query":   "CREATE TEMP TABLE tags AS SELECT 1 AS id",
		"name selected into":  "SELECT 1 AS id INTO TEMP tags",
		"name after a change": "CREATE TEMP TABLE synthetic(id int); ALTER TABLE synthetic RENAME TO tags",
		"name of a view":      "CREATE TEMP TABLE gear_cost_summary(id int)",
		"name of a type":      "CREATE TEMP TABLE geometry(id int)",
		"name for the rules":  "CREATE TEMP TABLE released(rel text)",
		"sequence":            "CREATE TEMP SEQUENCE users",
	}
	for _, session := range []struct {
		name, role string
		pool       *pgxpool.Pool
	}{
		{"API login", "", server}, {"account", "skadia_account", server}, {"jobs", "sk_task_jobs", server},
		{"map login", "", mapPool}, {"maps", "sk_task_maps", mapPool},
	} {
		run := func(statement string) error {
			tx, err := session.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // Nothing of this stays.
			if session.role != "" {
				if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+dbrole.ForDatabase(session.role, database)+"; SET LOCAL app.current_user_id='"+account+"'"); err != nil {
					t.Fatal(err)
				}
			}
			_, err = tx.Exec(ctx, statement)
			return err
		}
		for name, statement := range refused {
			if pg, ok := errors.AsType[*pgconn.PgError](run(statement)); !ok || pg.Code != "42501" || !strings.Contains(pg.Where, "map_ddl()") {
				t.Errorf("%s: %s: %v", session.name, name, pg)
			}
		}
		if err := run("CREATE TEMP TABLE synthetic(id serial PRIMARY KEY, name text UNIQUE CHECK (name<>'')); ALTER TABLE synthetic RENAME TO synthetic_other"); err != nil {
			t.Errorf("%s: a temporary table: %v", session.name, err)
		}
		if session.role == "skadia_account" {
			if err := run("DELETE FROM activities WHERE id='" + activity + "'"); err != nil {
				t.Errorf("%s: delete an activity with a tag: %v", session.name, err)
			}
		}
	}

	// The map login also creates permanent tables. One with a name of the
	// rules does not take the place of theirs.
	if _, err := mapPool.Exec(ctx, "CREATE SCHEMA synthetic; CREATE FUNCTION synthetic.synthetic() RETURNS int LANGUAGE sql AS 'SELECT 1'"); err == nil {
		t.Error("map login: a function in its own schema")
	}
	if _, err := mapPool.Exec(ctx, "CREATE TABLE public.released(rel text); INSERT INTO public.released VALUES ('synthetic')"); err != nil {
		t.Fatal(err)
	}
	program, err := LatestEmbeddedVersion()
	if err != nil {
		t.Fatal(err)
	}
	for problem := range textRows(t, server, "SELECT problem,advice FROM skadia_start_problems($1,true)", program) {
		if strings.Contains(problem, "synthetic") {
			t.Errorf("the start check reads another table: %s", problem)
		}
	}
	if _, err := mapPool.Exec(ctx, "DROP TABLE public.released"); err != nil {
		t.Fatal(err)
	}
}

// checkServerLoginSessions lets the API login look after the work of every
// login of the server: whether a writer has left, and ending its statements.
func checkServerLoginSessions(t *testing.T, owner, server, mapPool *pgxpool.Pool) {
	ctx := t.Context()
	jobs, err := server.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = jobs.Exec(context.Background(), "RESET ROLE")
		jobs.Release()
	}()
	if _, err := jobs.Exec(ctx, "SET ROLE "+pgx.Identifier{dbrole.ForDatabase("sk_task_jobs", owner.Config().ConnConfig.Database)}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	gone := func(login, address string) (gone bool) {
		t.Helper()
		if err := jobs.QueryRow(ctx, "SELECT skadia_writer_gone($1,"+address+")", login).Scan(&gone); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	for _, pool := range []*pgxpool.Pool{owner, server, mapPool} {
		login := pool.Config().ConnConfig.User
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if gone(login, "inet_client_addr()") || !gone(login, "'192.0.2.1'") {
			t.Errorf("%s: its session is not recognised", login)
		}
	}
	if gone("synthetic_other", "inet_client_addr()") {
		t.Error("a login that is not of the server counts as its writer")
	}

	const worker = "skadia-api:synthetic"
	done := make(chan error, 1)
	conn, err := mapPool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET application_name='"+worker+"'"); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := conn.Exec(ctx, "SELECT pg_sleep(60)")
		done <- err
	}()
	for {
		if _, err := jobs.Exec(ctx, "SELECT skadia_cancel_worker_queries($1,'0'::interval)", worker); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "57014" {
				t.Fatalf("statement of the map login: %v", err)
			}
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// The owner of a managed database is no superuser. It needs its logins as
// roles of its own to see their sessions and to change their tables.
func TestServerLoginsWithoutSuperuser(t *testing.T) {
	ctx := t.Context()
	server := testdb.Open(t)
	owner, password := "synthetic_owner_"+strings.ReplaceAll(uuid.NewString(), "-", ""), uuid.NewString()
	t.Cleanup(func() {
		if _, err := server.Exec(context.Background(), "DROP ROLE IF EXISTS "+owner); err != nil {
			t.Error(err)
		}
	})
	dsn := testdb.EmptyDSN(t)
	admin := serverLoginPool(t, dsn)
	database := admin.Config().ConnConfig.Database
	execRuleSQL(t, admin, "CREATE ROLE "+owner+" LOGIN SUPERUSER PASSWORD '"+password+"'")
	execRuleSQL(t, admin, "ALTER DATABASE "+database+" OWNER TO "+owner)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	u.User = url.UserPassword(owner, password)
	pool := serverLoginPool(t, u.String())
	if err := Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// As if this login had created the roles, and nobody had closed set_config.
	execRuleSQL(t, admin, `DO $$ DECLARE r record; BEGIN
        FOR r IN SELECT dbrole FROM skadia_rules.identities UNION SELECT skadia_db_role('skadia_functions') LOOP
            EXECUTE format('GRANT %I TO `+owner+` WITH ADMIN TRUE, INHERIT FALSE, SET FALSE',r.dbrole);
        END LOOP; END $$;
        GRANT EXECUTE ON FUNCTION set_config(text,text,boolean) TO PUBLIC;
        ALTER ROLE `+owner+` NOSUPERUSER CREATEROLE`)
	if err := RunWithServerLogins(ctx, admin); err == nil || !strings.Contains(err.Error(), "Set up the logins of the server as "+owner) {
		t.Fatalf("setup with another login: %v", err)
	}
	for range 2 {
		if err := RunWithServerLogins(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	api := serverLoginPool(t, asLogin(t, pool, dbrole.API))
	maps := serverLoginPool(t, asLogin(t, pool, dbrole.MapWork))
	program, err := LatestEmbeddedVersion()
	if err != nil {
		t.Fatal(err)
	}
	if problems := textRows(t, api, "SELECT problem,advice FROM skadia_start_problems($1,true)", program); len(problems) != 0 {
		t.Fatalf("problems after the setup: %v", problems)
	}
	checkServerLoginSessions(t, pool, api, maps)

	execRuleSQL(t, admin, "REVOKE "+dbrole.ForDatabase(dbrole.API, database)+" FROM "+owner+" GRANTED BY "+owner)
	var warned bool
	if err := api.QueryRow(ctx, "SELECT bool_or(problem LIKE 'The sessions of these logins cannot be read%') AND NOT bool_or(stops) FROM skadia_start_problems($1,true)", program).Scan(&warned); err != nil || !warned {
		t.Fatalf("no warning about unreadable sessions: %v", err)
	}
}
