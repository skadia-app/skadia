package migrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// routeRequestReadsOtherRoles describes what the roles this migration must not
// affect can do with the route tables, for account a of two seeded accounts.
const routeRequestReadsOtherRoles = `
	SELECT jsonb_build_object(
		'readonly_table', has_table_privilege(public.skadia_db_role('skadia_readonly'), 'public.planned_routes', 'SELECT'),
		'readonly_photos', has_any_column_privilege(public.skadia_db_role('skadia_readonly'), 'public.route_photos', 'SELECT'),
		'agent_table', has_table_privilege(public.skadia_db_role('skadia_sql_agent'), 'public.planned_routes', 'SELECT'),
		'agent_photos', has_any_column_privilege(public.skadia_db_role('skadia_sql_agent'), 'public.route_photos', 'SELECT'),
		'tiles_routes', has_any_column_privilege(public.skadia_db_role('skadia_tiles'), 'public.planned_routes', 'SELECT'),
		'tiles_photos', has_any_column_privilege(public.skadia_db_role('skadia_tiles'), 'public.route_photos', 'SELECT'),
		'policies', (SELECT jsonb_agg(jsonb_build_array(polname, polpermissive, polcmd::text,
				pg_get_expr(polqual, polrelid)) ORDER BY polname)
			FROM pg_policy WHERE polrelid = 'public.planned_routes'::regclass AND polname NOT LIKE 'request_route_%'),
		'forced', (SELECT jsonb_agg(relforcerowsecurity ORDER BY relname) FROM pg_class
			WHERE oid IN ('public.planned_routes'::regclass, 'public.route_photos'::regclass))
	)::text`

func TestMigration_RouteRequestReads_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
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
	text := func(sql string, args ...any) string {
		t.Helper()
		var value string
		if err := tx.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	denied := func(sql string) {
		t.Helper()
		_, err := tx.Exec(ctx, "SAVEPOINT denied; "+sql)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
			t.Fatalf("expected a permission error, not an empty result: %s (%v)", sql, err)
		}
		exec(`ROLLBACK TO SAVEPOINT denied`)
	}

	a, b := uuid.NewString(), uuid.NewString()
	routeA, routeB := uuid.NewString(), uuid.NewString()
	for _, row := range [][2]string{{a, routeA}, {b, routeB}} {
		exec(`INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')`, row[0])
		exec(`INSERT INTO planned_routes (id,user_id,name,geometry,waypoints,segments,source_id)
			VALUES ($1,$2,'Synthetic loop',ST_GeomFromText('LINESTRING(10.01 47.01,10.02 47.02)',4326),'[]','[]','synthetic-source')`, row[1], row[0])
		exec(`INSERT INTO route_photos (route_id,user_id,file_hash) VALUES ($1,$2,'synthetic-hash')`, row[1], row[0])
	}
	// What the reader and assistant roles see of the two accounts' routes.
	otherRows := func() string {
		t.Helper()
		var seen []string
		for _, role := range []string{"skadia_readonly", "skadia_sql_agent"} {
			exec(`SAVEPOINT other_role`)
			exec(`SELECT set_config('app.current_user_id', $1, true), set_config('app.sql_agent_areas', 'routes', true)`, a)
			exec(`SET LOCAL ROLE ` + pgx.Identifier{text(`SELECT public.skadia_db_role($1)::text`, role)}.Sanitize())
			seen = append(seen, text(`SELECT COALESCE(string_agg(id::text, ',' ORDER BY id), '') FROM public.planned_routes WHERE id IN ($1,$2)`, routeA, routeB))
			exec(`ROLLBACK TO SAVEPOINT other_role`)
		}
		return strings.Join(seen, "|")
	}

	exec(down)
	assert(`SELECT NOT has_any_column_privilege(r,'public.planned_routes','SELECT')
		AND NOT has_any_column_privilege(r,'public.route_photos','SELECT')
		AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.planned_routes'::regclass)
		AND NOT (SELECT relrowsecurity FROM pg_class WHERE oid='public.route_photos'::regclass)
		AND NOT EXISTS(SELECT FROM pg_policy WHERE polname LIKE 'request_route_%')
		AND NOT EXISTS(SELECT FROM pg_policy WHERE polrelid='public.route_photos'::regclass)
		AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name IN ('planned_routes','route_photos'))
		FROM public.skadia_db_role('skadia_request') AS role(r)`)
	before, beforeRows := text(routeRequestReadsOtherRoles), otherRows()
	if beforeRows != routeA+"|"+routeA {
		t.Fatalf("reader and assistant roles must see only the bound account's route: %s", beforeRows)
	}

	exec(up)
	assert(`SELECT NOT has_table_privilege(r,'public.planned_routes','SELECT')
		AND has_column_privilege(r,'public.planned_routes','id','SELECT')
		AND has_column_privilege(r,'public.planned_routes','geometry','SELECT')
		AND has_column_privilege(r,'public.planned_routes','version','SELECT')
		AND NOT has_column_privilege(r,'public.planned_routes','source_platform','SELECT')
		AND NOT has_column_privilege(r,'public.planned_routes','source_id','SELECT')
		AND NOT has_column_privilege(r,'public.planned_routes','source_url','SELECT')
		AND NOT has_column_privilege(r,'public.planned_routes','geometry_hash','SELECT')
		AND NOT has_any_column_privilege(r,'public.planned_routes','INSERT,UPDATE,REFERENCES')
		AND NOT has_table_privilege(r,'public.planned_routes','DELETE,TRUNCATE,TRIGGER')
		AND NOT has_table_privilege(r,'public.route_photos','SELECT')
		AND has_column_privilege(r,'public.route_photos','file_id','SELECT')
		AND has_column_privilege(r,'public.route_photos','created_at','SELECT')
		AND NOT has_any_column_privilege(r,'public.route_photos','INSERT,UPDATE,REFERENCES')
		AND NOT has_table_privilege(r,'public.route_photos','DELETE,TRUNCATE,TRIGGER')
		AND NOT has_any_column_privilege(r,'public.route_tags','SELECT')
		FROM public.skadia_db_role('skadia_request') AS role(r)`)
	assert(`SELECT (SELECT relrowsecurity AND NOT relforcerowsecurity FROM pg_class WHERE oid='public.route_photos'::regclass)
		AND (SELECT count(*)=4 FROM pg_policy WHERE polname IN ('request_route_account','request_route_read')
			AND polcmd='r' AND polroles=ARRAY[public.skadia_db_role('skadia_request')::regrole::oid])
		AND (SELECT NOT was_enabled FROM public.skadia_previous_request_rls WHERE relation_name='route_photos')
		AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name='planned_routes')`)
	if after, afterRows := text(routeRequestReadsOtherRoles), otherRows(); after != before || afterRows != beforeRows {
		t.Fatalf("other roles changed:\nbefore %s %s\nafter  %s %s", before, beforeRows, after, afterRows)
	}

	for _, row := range [][2]string{{a, routeA}, {b, routeB}, {a, routeA}} {
		exec(`SAVEPOINT request_account`)
		testdb.SetRequestAccount(t, tx, row[0])
		assert(`SELECT count(id)=1 AND bool_and(id=$1 AND user_id=$2) FROM public.planned_routes WHERE id IN ($3,$4)`, row[1], row[0], routeA, routeB)
		assert(`SELECT count(id)=1 AND bool_and(route_id=$1 AND user_id=$2) FROM public.route_photos WHERE route_id IN ($3,$4)`, row[1], row[0], routeA, routeB)
		denied(`SELECT source_id FROM public.planned_routes`)
		denied(`SELECT count(*) FROM public.route_tags`)
		denied(`UPDATE public.planned_routes SET name = 'changed'`)
		denied(`DELETE FROM public.route_photos`)
		exec(`ROLLBACK TO SAVEPOINT request_account`)
	}
	exec(`SAVEPOINT no_account`)
	testdb.SetRequestAccount(t, tx, "")
	assert(`SELECT NOT EXISTS(SELECT id FROM public.planned_routes) AND NOT EXISTS(SELECT id FROM public.route_photos)`)
	exec(`ROLLBACK TO SAVEPOINT no_account`)

	// A grant taken away by an operator is an error for the reader, never an
	// empty list.
	exec(`SAVEPOINT revoked`)
	exec(`REVOKE SELECT (name) ON public.planned_routes FROM ` + pgx.Identifier{text(`SELECT public.skadia_db_role('skadia_request')::text`)}.Sanitize())
	testdb.SetRequestAccount(t, tx, a)
	denied(`SELECT id, name FROM public.planned_routes`)
	exec(`ROLLBACK TO SAVEPOINT revoked`)

	// The owner still reads and writes both tables without a filter.
	assert(`SELECT (SELECT count(*)=2 FROM public.planned_routes WHERE id IN ($1,$2))
		AND (SELECT count(*)=2 FROM public.route_photos WHERE route_id IN ($1,$2))`, routeA, routeB)
	exec(`UPDATE public.route_photos SET sort_order = 1 WHERE route_id = $1`, routeB)

	exec(down)
	assert(`SELECT NOT has_any_column_privilege(r,'public.planned_routes','SELECT')
		AND NOT has_any_column_privilege(r,'public.route_photos','SELECT')
		AND (SELECT relrowsecurity FROM pg_class WHERE oid='public.planned_routes'::regclass)
		AND NOT (SELECT relrowsecurity FROM pg_class WHERE oid='public.route_photos'::regclass)
		AND NOT EXISTS(SELECT FROM pg_policy WHERE polname LIKE 'request_route_%')
		AND NOT EXISTS(SELECT FROM pg_policy WHERE polrelid='public.route_photos'::regclass)
		AND NOT EXISTS(SELECT FROM public.skadia_previous_request_rls WHERE relation_name IN ('planned_routes','route_photos'))
		FROM public.skadia_db_role('skadia_request') AS role(r)`)
	if after, afterRows := text(routeRequestReadsOtherRoles), otherRows(); after != before || afterRows != beforeRows {
		t.Fatalf("rollback changed other roles:\nbefore %s %s\nafter  %s %s", before, beforeRows, after, afterRows)
	}
	exec(up)
	assert(`SELECT count(*)=4 FROM pg_policy WHERE polname IN ('request_route_account','request_route_read')`)
}

// routeRequestReadsAttempt runs sql in a nested transaction that is always
// rolled back and returns its error.
func routeRequestReadsAttempt(t *testing.T, tx pgx.Tx, sql string) error {
	t.Helper()
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := attempt.Exec(t.Context(), sql)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return runErr
}

// requireRouteRefusal fails unless err is a refusal of the route migration that
// tells the operator what to do. A refusal caused through PUBLIC must say so.
func requireRouteRefusal(t *testing.T, err error, message, cause string) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "P0001" || !strings.HasPrefix(pgErr.Message, message) {
		t.Fatalf("expected a refusal starting with %q, got %v", message, err)
	}
	if !strings.HasSuffix(pgErr.Hint, "nothing was changed.") || len(pgErr.Hint) < 60 {
		t.Fatalf("refusal %q lacks a hint with a remedy: %q", pgErr.Message, pgErr.Hint)
	}
	if strings.Contains(cause, "PUBLIC") && !strings.Contains(pgErr.Hint, "PUBLIC") {
		t.Fatalf("refusal %q is caused through PUBLIC, but its hint does not name it: %q", pgErr.Message, pgErr.Hint)
	}
}

// Every refusal in both directions carries a hint, also the ones no test
// case here provokes.
func TestMigration_RouteRequestReads_EveryRefusalHasAHint(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	for name, sql := range map[string]string{"up": up, "down": down} {
		statements := strings.Split(sql, "RAISE EXCEPTION ")[1:]
		if len(statements) < 10 {
			t.Fatalf("%s: found only %d refusals", name, len(statements))
		}
		for _, rest := range statements {
			statement, _, _ := strings.Cut(rest, ";\n")
			if !strings.Contains(statement, "USING HINT = '") || !strings.HasSuffix(statement, "nothing was changed.'") {
				t.Errorf("%s: refusal without a hint that ends on \"nothing was changed.\": %s", name, statement)
			}
		}
	}
}

func TestMigration_RouteRequestReads_RefusesOtherStartingStates(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	fixture := testdb.OpenOwn(t)
	var request string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	request = pgx.Identifier{request}.Sanitize()
	member := pgx.Identifier{"synthetic_route_member_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]}.Sanitize()
	for name, setup := range map[string]string{
		"deny rule for everyone on routes":    `CREATE POLICY synthetic_deny ON public.planned_routes AS RESTRICTIVE FOR SELECT TO PUBLIC USING (false)`,
		"own rule for the request role":       `CREATE POLICY synthetic_allow ON public.planned_routes FOR SELECT TO ` + request + ` USING (name <> 'hidden')`,
		"write rule for everyone on routes":   `CREATE POLICY synthetic_write ON public.planned_routes FOR UPDATE TO PUBLIC USING (true)`,
		"column grant on routes":              `GRANT SELECT (name) ON public.planned_routes TO ` + request,
		"write grant on routes":               `GRANT UPDATE (name) ON public.planned_routes TO ` + request,
		"public read grant on routes":         `GRANT SELECT ON public.planned_routes TO PUBLIC`,
		"row security turned off on routes":   `ALTER TABLE public.planned_routes DISABLE ROW LEVEL SECURITY`,
		"photo row security already on":       `ALTER TABLE public.route_photos ENABLE ROW LEVEL SECURITY`,
		"photo row security forced":           `ALTER TABLE public.route_photos FORCE ROW LEVEL SECURITY`,
		"read rule for everyone on routes":    `CREATE POLICY synthetic_open ON public.planned_routes FOR SELECT TO PUBLIC USING (true)`,
		"dormant photo rule":                  `CREATE POLICY synthetic_dormant ON public.route_photos FOR SELECT TO PUBLIC USING (false)`,
		"plain role reads photos":             `CREATE ROLE ` + member + `; GRANT SELECT ON public.route_photos TO ` + member,
		"plain role reads a photo column":     `CREATE ROLE ` + member + `; GRANT SELECT (file_hash) ON public.route_photos TO ` + member,
		"plain role deletes photos":           `CREATE ROLE ` + member + `; GRANT DELETE ON public.route_photos TO ` + member,
		"other role reads photos":             `GRANT SELECT ON public.route_photos TO PUBLIC`,
		"other role reads a photo column":     `GRANT SELECT (file_hash) ON public.route_photos TO PUBLIC`,
		"request role may sign in":            `ALTER ROLE ` + request + ` LOGIN`,
		"request role bypasses row security":  `ALTER ROLE ` + request + ` BYPASSRLS`,
		"reader inherits the request role":    `CREATE ROLE ` + member + ` IN ROLE ` + request + `; CREATE POLICY synthetic_member ON public.planned_routes FOR SELECT TO ` + member + ` USING (true)`,
		"route column is missing":             `ALTER TABLE public.planned_routes RENAME COLUMN routing_engine TO synthetic_engine`,
		"managed rule name is taken":          `CREATE POLICY request_route_read ON public.route_photos FOR INSERT TO ` + request + ` WITH CHECK (false)`,
		"rollback note for photos is present": `INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled) VALUES ('route_photos', false)`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := fixture.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(t.Context(), down); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), setup); err != nil {
				t.Fatal(err)
			}
			requireRouteRefusal(t, routeRequestReadsAttempt(t, tx, up), "Cannot scope route reads: ", setup)
		})
	}
	// A rule for an unrelated role does not concern the request role.
	t.Run("unrelated role keeps its own rule", func(t *testing.T) {
		tx, err := fixture.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, sql := range []string{down, `CREATE ROLE ` + member,
			`CREATE POLICY synthetic_other ON public.planned_routes FOR SELECT TO ` + member + ` USING (false)`, up, down} {
			if _, err := tx.Exec(t.Context(), sql); err != nil {
				t.Fatal(err)
			}
		}
		var kept bool
		if err := tx.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_policy WHERE polname='synthetic_other')`).Scan(&kept); err != nil || !kept {
			t.Fatalf("unrelated rule lost: %v", err)
		}
	})
}

func TestMigration_RouteRequestReads_RollbackRefusesChanges(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "route_request_reads")
	fixture := testdb.OpenOwn(t)
	var request string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	request = pgx.Identifier{request}.Sanitize()
	for name, change := range map[string]string{
		"account rule changed":         `ALTER POLICY request_route_account ON public.route_photos USING (true)`,
		"read rule changed":            `ALTER POLICY request_route_read ON public.planned_routes USING (name <> 'hidden')`,
		"rule given to everyone":       `ALTER POLICY request_route_account ON public.planned_routes TO PUBLIC`,
		"read rule removed":            `DROP POLICY request_route_read ON public.planned_routes`,
		"grant taken away":             `REVOKE SELECT (name) ON public.planned_routes FROM ` + request,
		"grant may be passed on":       `GRANT SELECT (file_hash) ON public.route_photos TO ` + request + ` WITH GRANT OPTION`,
		"later photo rule":             `CREATE POLICY synthetic_later ON public.route_photos FOR SELECT TO PUBLIC USING (true)`,
		"later photo grant":            `GRANT SELECT ON public.route_photos TO PUBLIC`,
		"later photo column grant":     `GRANT SELECT (width) ON public.route_photos TO PUBLIC`,
		"photo row security forced":    `ALTER TABLE public.route_photos FORCE ROW LEVEL SECURITY`,
		"photo row security off":       `ALTER TABLE public.route_photos DISABLE ROW LEVEL SECURITY`,
		"route row security off":       `ALTER TABLE public.planned_routes DISABLE ROW LEVEL SECURITY`,
		"receipt removed":              `COMMENT ON POLICY request_route_account ON public.planned_routes IS NULL`,
		"rollback note removed":        `DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'route_photos'`,
		"rollback note says protected": `UPDATE public.skadia_previous_request_rls SET was_enabled = true WHERE relation_name = 'route_photos'`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := fixture.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			requireRouteRefusal(t, routeRequestReadsAttempt(t, tx, down), "Cannot roll back route reads: ", change)
		})
	}
}

// Turning row security on for the photos must stop only for roles that would
// lose rows: a role that bypasses row security keeps them, and a privilege
// that reaches no rows is not affected.
func TestMigration_RouteRequestReads_KeepsHarmlessPhotoGrants(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	fixture := testdb.OpenOwn(t)
	other := pgx.Identifier{"synthetic_route_other_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]}.Sanitize()
	for name, c := range map[string]struct{ setup, kept string }{
		"reader that bypasses row security": {
			`CREATE ROLE ` + other + ` BYPASSRLS; GRANT SELECT ON public.route_photos TO ` + other,
			`SELECT has_table_privilege(` + "$1" + `, 'public.route_photos', 'SELECT')`,
		},
		"superuser with a column grant": {
			`CREATE ROLE ` + other + ` SUPERUSER; GRANT UPDATE (sort_order) ON public.route_photos TO ` + other,
			`SELECT EXISTS(SELECT FROM pg_attribute AS att CROSS JOIN LATERAL aclexplode(att.attacl) AS a
				WHERE att.attrelid = 'public.route_photos'::regclass AND a.grantee = ` + "$1" + `::regrole AND a.privilege_type = 'UPDATE')`,
		},
		"references only": {
			`CREATE ROLE ` + other + `; GRANT REFERENCES ON public.route_photos TO ` + other,
			`SELECT has_table_privilege(` + "$1" + `, 'public.route_photos', 'REFERENCES')
				AND NOT has_any_column_privilege(` + "$1" + `, 'public.route_photos', 'SELECT')`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := fixture.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			for _, sql := range []string{down, c.setup, up, down, up} {
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			var kept bool
			if err := tx.QueryRow(t.Context(), c.kept, strings.Trim(other, `"`)).Scan(&kept); err != nil || !kept {
				t.Fatalf("grant of the other role lost: %v", err)
			}
		})
	}
}

// A reader with its own grant and rule on the routes does not concern the
// request role: it keeps reading, and the account still sees only its rows.
func TestMigration_RouteRequestReads_KeepsOtherReaderOfRoutes(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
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
	a, b := uuid.NewString(), uuid.NewString()
	routeA, routeB := uuid.NewString(), uuid.NewString()
	for _, row := range [][2]string{{a, routeA}, {b, routeB}} {
		exec(`INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')`, row[0])
		exec(`INSERT INTO planned_routes (id,user_id,name,geometry,waypoints,segments)
			VALUES ($1,$2,'Synthetic loop',ST_GeomFromText('LINESTRING(10.01 47.01,10.02 47.02)',4326),'[]','[]')`, row[1], row[0])
	}
	reader := pgx.Identifier{"synthetic_route_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]}.Sanitize()
	exec(down)
	exec(`CREATE ROLE ` + reader)
	exec(`GRANT SELECT ON public.planned_routes TO ` + reader)
	exec(`CREATE POLICY synthetic_reader ON public.planned_routes FOR SELECT TO ` + reader + ` USING (true)`)
	readerSeesBoth := func() {
		t.Helper()
		exec(`SAVEPOINT other_reader`)
		exec(`SET LOCAL ROLE ` + reader)
		assert(`SELECT count(*)=2 FROM public.planned_routes WHERE id IN ($1,$2)`, routeA, routeB)
		exec(`ROLLBACK TO SAVEPOINT other_reader`)
	}
	readerSeesBoth()

	exec(up)
	readerSeesBoth()
	exec(`SAVEPOINT request_account`)
	testdb.SetRequestAccount(t, tx, a)
	assert(`SELECT count(id)=1 AND bool_and(id=$1) FROM public.planned_routes WHERE id IN ($1,$2)`, routeA, routeB)
	exec(`ROLLBACK TO SAVEPOINT request_account`)

	exec(down)
	readerSeesBoth()
	assert(`SELECT EXISTS(SELECT FROM pg_policy WHERE polname='synthetic_reader')`)
	exec(up)
}

// An installation whose tables belong to an ordinary role instead of a
// superuser, with capitals and a dot in its name: that role applies and rolls
// back the migration itself and keeps reading and writing every row.
func TestMigration_RouteRequestReads_OrdinaryOwner(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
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
	var request string
	if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	a, b := uuid.NewString(), uuid.NewString()
	routeA, routeB := uuid.NewString(), uuid.NewString()
	for _, row := range [][2]string{{a, routeA}, {b, routeB}} {
		exec(`INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')`, row[0])
		exec(`INSERT INTO planned_routes (id,user_id,name,geometry,waypoints,segments)
			VALUES ($1,$2,'Synthetic loop',ST_GeomFromText('LINESTRING(10.01 47.01,10.02 47.02)',4326),'[]','[]')`, row[1], row[0])
		exec(`INSERT INTO route_photos (route_id,user_id,file_hash) VALUES ($1,$2,'synthetic-hash')`, row[1], row[0])
	}
	ownerName := "Synthetic.Route.Owner_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	owner := pgx.Identifier{ownerName}.Sanitize()
	exec(down)
	exec(`CREATE ROLE ` + owner + ` NOLOGIN NOSUPERUSER NOBYPASSRLS INHERIT`)
	exec(`GRANT USAGE ON SCHEMA public TO ` + owner)
	exec(`GRANT SELECT, INSERT, DELETE ON public.skadia_previous_request_rls TO ` + owner)
	exec(`GRANT ` + pgx.Identifier{request}.Sanitize() + ` TO ` + owner + ` WITH INHERIT TRUE`)
	exec(`ALTER TABLE public.planned_routes OWNER TO ` + owner)
	exec(`ALTER TABLE public.route_photos OWNER TO ` + owner)
	assert(`SELECT bool_and(r.rolname = $1 AND NOT (r.rolsuper OR r.rolbypassrls))
		FROM pg_class AS c JOIN pg_roles AS r ON r.oid = c.relowner
		WHERE c.oid IN ('public.planned_routes'::regclass, 'public.route_photos'::regclass)`, ownerName)
	ownerSeesAndWritesAll := func() {
		t.Helper()
		exec(`SAVEPOINT as_owner`)
		exec(`SET LOCAL ROLE ` + owner)
		assert(`SELECT (SELECT count(*)=2 FROM public.planned_routes WHERE id IN ($1,$2))
			AND (SELECT count(*)=2 FROM public.route_photos WHERE route_id IN ($1,$2))`, routeA, routeB)
		for _, sql := range []string{
			`UPDATE public.route_photos SET sort_order = 1 WHERE route_id IN ($1,$2)`,
			`UPDATE public.planned_routes SET name = 'Synthetic loop, renamed' WHERE id IN ($1,$2)`,
			`DELETE FROM public.route_photos WHERE route_id IN ($1,$2)`,
		} {
			tag, err := tx.Exec(ctx, sql, routeA, routeB)
			if err != nil || tag.RowsAffected() != 2 {
				t.Fatalf("owner must reach both accounts' rows: %s: %v (%v)", sql, tag, err)
			}
		}
		exec(`ROLLBACK TO SAVEPOINT as_owner`)
	}
	ownerSeesAndWritesAll()
	asOwner := func(sql string) {
		t.Helper()
		exec(`SET LOCAL ROLE ` + owner)
		assert(`SELECT current_user = $1`, ownerName)
		exec(sql)
		exec(`RESET ROLE`)
	}

	asOwner(up)
	assert(`SELECT relrowsecurity AND NOT relforcerowsecurity FROM pg_class WHERE oid='public.route_photos'::regclass`)
	ownerSeesAndWritesAll()
	exec(`SAVEPOINT request_account`)
	testdb.SetRequestAccount(t, tx, a)
	assert(`SELECT count(id)=1 AND bool_and(route_id=$1) FROM public.route_photos WHERE route_id IN ($1,$2)`, routeA, routeB)
	exec(`ROLLBACK TO SAVEPOINT request_account`)

	asOwner(down)
	assert(`SELECT NOT relrowsecurity FROM pg_class WHERE oid='public.route_photos'::regclass`)
	ownerSeesAndWritesAll()
	asOwner(up)
	assert(`SELECT count(*)=4 FROM pg_policy WHERE polname IN ('request_route_account','request_route_read')`)
}

// A rollback that cannot trust its receipt names a second way out: undoing the
// migration by hand. Whoever follows that hint to the letter must be able to
// upgrade and roll back again afterwards.
func TestMigration_RouteRequestReads_UndoByHandAsHinted(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	fixture := testdb.OpenOwn(t)
	var request string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	request = pgx.Identifier{request}.Sanitize()
	// The steps of the hint, in its order and wording.
	steps := []struct{ hinted, sql string }{
		{"drop the policies request_route_account and request_route_read on planned_routes and route_photos",
			`DROP POLICY IF EXISTS request_route_account ON public.planned_routes;
			 DROP POLICY IF EXISTS request_route_read ON public.planned_routes;
			 DROP POLICY IF EXISTS request_route_account ON public.route_photos;
			 DROP POLICY IF EXISTS request_route_read ON public.route_photos`},
		{"revoke all grants of the request role on both tables",
			`REVOKE ALL ON public.planned_routes, public.route_photos FROM ` + request},
		{"disable row security on route_photos", `ALTER TABLE public.route_photos DISABLE ROW LEVEL SECURITY`},
		{"delete the entry for route_photos from skadia_previous_request_rls",
			`DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'route_photos'`},
	}
	for name, damage := range map[string]string{
		"missing policy receipt":           `COMMENT ON POLICY request_route_account ON public.planned_routes IS NULL`,
		"malformed policy receipt":         `COMMENT ON POLICY request_route_account ON public.route_photos IS 'Skadia route request reads v1: {'`,
		"owner, role or receipt changed":   `COMMENT ON POLICY request_route_account ON public.route_photos IS 'Skadia route request reads v1: {"version": 2}'`,
		"receipt lost with a renamed rule": `ALTER POLICY request_route_account ON public.planned_routes RENAME TO synthetic_renamed`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := fixture.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(t.Context(), damage); err != nil {
				t.Fatal(err)
			}
			refusal := routeRequestReadsAttempt(t, tx, down)
			requireRouteRefusal(t, refusal, "Cannot roll back route reads: ", damage)
			hint := refusal.(*pgconn.PgError).Hint
			for _, step := range steps {
				if !strings.Contains(hint, step.hinted) {
					t.Fatalf("hint does not name the step %q: %s", step.hinted, hint)
				}
			}
			if name == "receipt lost with a renamed rule" {
				// The hint cannot know the new name; the operator drops the rule they renamed.
				if _, err := tx.Exec(t.Context(), `DROP POLICY synthetic_renamed ON public.planned_routes`); err != nil {
					t.Fatal(err)
				}
			}
			for _, step := range steps {
				if _, err := tx.Exec(t.Context(), step.sql); err != nil {
					t.Fatalf("%s: %v", step.hinted, err)
				}
			}
			for _, sql := range []string{up, down, up} {
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					t.Fatalf("after undoing the migration by hand: %v", err)
				}
			}
		})
	}
}

// The rollback compares the grants of other roles on the photos with the
// state at the upgrade in both directions: a grant taken away since then
// stops it like an added one, and the hint covers both.
func TestMigration_RouteRequestReads_RollbackRefusesRemovedPhotoGrant(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "route_request_reads")
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	other := pgx.Identifier{"synthetic_route_other_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]}.Sanitize()
	for _, sql := range []string{down, `CREATE ROLE ` + other, `GRANT REFERENCES ON public.route_photos TO ` + other, up,
		`REVOKE REFERENCES ON public.route_photos FROM ` + other} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	refusal := routeRequestReadsAttempt(t, tx, down)
	requireRouteRefusal(t, refusal, "Cannot roll back route reads: independent policies or grants changed on route_photos", "")
	if hint := refusal.(*pgconn.PgError).Hint; !strings.Contains(hint, "restore the grants of other roles") {
		t.Fatalf("hint does not cover a grant that was taken away: %s", hint)
	}
	for _, sql := range []string{`GRANT REFERENCES ON public.route_photos TO ` + other, down} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatalf("after restoring the grant: %v", err)
		}
	}
}
