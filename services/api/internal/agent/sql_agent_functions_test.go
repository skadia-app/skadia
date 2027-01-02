package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/queryrights"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

const (
	sqlLine    = "ST_GeomFromText('LINESTRING(7 47, 7.1 47.1)', 4326)"
	sqlArea    = "ST_Envelope(ST_GeomFromText('LINESTRING(7 47, 7.1 47.1)', 4326))"
	sqlGeoLine = "ST_GeogFromText('LINESTRING(7 47, 7.1 47.1)')"
	sqlGeoArea = "ST_GeogFromText('POLYGON((7 47, 7.1 47, 7.1 47.1, 7 47))')"
)

// sqlFunctionCalls has example arguments for every function on the list that
// only an extension or a migration provides, geometry and geography included.
var sqlFunctionCalls = map[string][]string{
	"health_sleep_seconds": {"1, 1, 1, now(), now()"},
	"st_distance":          {sqlLine + ", " + sqlArea, sqlGeoLine + ", " + sqlGeoArea},
	"st_distancesphere":    {"ST_Point(7, 47), ST_Point(8, 47)"},
	"st_dwithin":           {sqlLine + ", " + sqlArea + ", 1", sqlGeoLine + ", " + sqlGeoArea + ", 1"},
	"st_length":            {sqlLine, sqlGeoLine},
	"st_length2d":          {sqlLine},
	"st_3dlength":          {sqlLine},
	"st_area":              {sqlArea, sqlGeoArea},
	"st_perimeter":         {sqlArea, sqlGeoArea},
	"st_x":                 {"ST_Point(7, 47)"},
	"st_y":                 {"ST_Point(7, 47)"},
	"st_z":                 {"ST_MakePoint(7, 47, 1)"},
	"st_xmin":              {sqlLine},
	"st_xmax":              {sqlLine},
	"st_ymin":              {sqlLine},
	"st_ymax":              {sqlLine},
	"st_astext":            {sqlLine, sqlGeoLine},
	"st_asgeojson":         {sqlLine, sqlGeoLine},
	"st_asbinary":          {sqlLine, sqlGeoLine},
	"st_makepoint":         {"7, 47", "7, 47, 1"},
	"st_point":             {"7, 47", "7, 47, 4326"},
	"st_setsrid":           {"ST_Point(7, 47), 4326"},
	"st_srid":              {sqlLine, sqlGeoLine},
	"st_transform": {sqlLine + ", 3857", sqlLine + ", 'EPSG:3857'", sqlLine + ", 'EPSG:4326', 'EPSG:3857'",
		sqlLine + ", 'EPSG:4326', 3857"},
	"st_centroid":                 {sqlLine, sqlGeoLine},
	"st_pointonsurface":           {sqlArea},
	"st_intersects":               {sqlLine + ", " + sqlArea, sqlGeoLine + ", " + sqlGeoArea},
	"st_contains":                 {sqlArea + ", " + sqlLine},
	"st_within":                   {sqlLine + ", " + sqlArea},
	"st_covers":                   {sqlArea + ", " + sqlLine, sqlGeoArea + ", " + sqlGeoLine},
	"st_coveredby":                {sqlLine + ", " + sqlArea, sqlGeoLine + ", " + sqlGeoArea},
	"st_crosses":                  {sqlLine + ", " + sqlArea},
	"st_touches":                  {sqlLine + ", " + sqlArea},
	"st_overlaps":                 {sqlLine + ", " + sqlArea},
	"st_disjoint":                 {sqlLine + ", " + sqlArea},
	"st_buffer":                   {sqlLine + ", 1", sqlLine + ", 1, 'quad_segs=4'", sqlGeoLine + ", 10", sqlGeoLine + ", 10, 4"},
	"st_simplify":                 {sqlLine + ", 0.1"},
	"st_simplifypreservetopology": {sqlLine + ", 0.1"},
	"st_startpoint":               {sqlLine},
	"st_endpoint":                 {sqlLine},
	"st_npoints":                  {sqlLine},
	"st_numgeometries":            {sqlLine},
	"st_geometryn":                {sqlLine + ", 1"},
	"st_geometrytype":             {sqlLine},
	"st_isempty":                  {sqlLine},
	"st_isvalid":                  {sqlLine, sqlLine + ", 0"},
	"st_envelope":                 {sqlLine},
	"st_extent":                   {sqlLine},
	"st_geomfromtext":             {"'POINT(7 47)'", "'POINT(7 47)', 4326"},
	"st_geogfromtext":             {"'POINT(7 47)'"},
	"st_geomfromgeojson":          {`'{"type":"Point","coordinates":[7,47]}'`},
	"st_makeline":                 {"ST_Point(7, 47), ST_Point(8, 47)", "ST_Point(7, 47)"},
	"st_pointn":                   {sqlLine + ", 1"},
	"st_lineinterpolatepoint":     {sqlLine + ", 0.5", sqlGeoLine + ", 0.5"},
	"st_linelocatepoint":          {sqlLine + ", ST_SetSRID(ST_Point(7, 47), 4326)", sqlGeoLine + ", ST_GeogFromText('POINT(7 47)')"},
	"st_linesubstring":            {sqlLine + ", 0.1, 0.5", sqlGeoLine + ", 0.1, 0.5"},
	"st_azimuth":                  {"ST_Point(7, 47), ST_Point(8, 47)", "ST_GeogFromText('POINT(7 47)'), ST_GeogFromText('POINT(8 47)')"},
}

// Every function of the list works for free queries.
func TestSQLAgentRunsListedFunctions(t *testing.T) {
	db := openSQLAgentTestDB(t)
	sqlAgent := NewSQLAgent(db)
	rows, err := db.Pool.Query(t.Context(), `SELECT DISTINCT p.proname::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			AND NOT EXISTS (SELECT FROM pg_proc WHERE proname = p.proname AND pronamespace = 'pg_catalog'::regnamespace)
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if queryrights.Callable[name] && len(sqlFunctionCalls[name]) == 0 {
			t.Errorf("%s has no example call", name)
		}
	}
	for name, calls := range sqlFunctionCalls {
		if !slices.Contains(names, name) {
			t.Errorf("%s is not in the database", name)
		}
		for _, args := range calls {
			query := fmt.Sprintf("SELECT %s(%s) AS result", name, args)
			if _, _, err := sqlAgent.ExecuteSQL(t.Context(), query, uuid.NewString(), everyArea, 1); err != nil {
				t.Errorf("%s: %v", query, err)
			}
		}
	}
}

// Of the functions from extensions and migrations, the role has the list and
// what stands behind operators, casts and indexes.
func TestSQLAgentFunctionRights(t *testing.T) {
	pool := testdb.Open(t)
	role := dbrole.ForDatabase(dbrole.SQLAgent, pool.Config().ConnConfig.Database)
	rows, err := pool.Query(t.Context(), `
		SELECT p.proname::text AS name, p.provolatile = 'v' AS volatile,
			EXISTS (SELECT FROM pg_operator WHERE oprcode = p.oid) OR EXISTS (SELECT FROM pg_cast WHERE castfunc = p.oid)
				OR EXISTS (SELECT FROM pg_amproc WHERE amproc = p.oid) AS indirect
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			AND has_schema_privilege($1, n.oid, 'USAGE') AND has_function_privilege($1, p.oid, 'EXECUTE')`, role)
	if err != nil {
		t.Fatal(err)
	}
	type function struct {
		Name               string
		Volatile, Indirect bool
	}
	functions, err := pgx.CollectRows(rows, pgx.RowToStructByName[function])
	if err != nil {
		t.Fatal(err)
	}
	rules := []string{"_st_bestsrid", "postgis_transform_geometry", "st_isvaliddetail", "st_expand", "_st_expand", "skadia_db_role", "skadia_current_user_can_view_access_scope", "skadia_accounts_with_visible_segments"}
	for _, f := range functions {
		if f.Volatile || !f.Indirect && !queryrights.Callable[f.Name] && !slices.Contains(rules, f.Name) {
			t.Errorf("free queries can run %+v", f)
		}
	}
	for _, name := range rules {
		if queryrights.Callable[name] {
			t.Errorf("%s must not be called by a query itself", name)
		}
	}
}

// The planner replaces some calls on an indexed column with other functions.
func TestSQLAgentRunsListedFunctionsOnIndexes(t *testing.T) {
	db := openSQLAgentTestDB(t)
	sqlAgent := NewSQLAgent(db)
	for _, name := range []string{"ST_Contains", "ST_CoveredBy", "ST_Covers", "ST_Crosses", "ST_DWithin", "ST_Intersects", "ST_Overlaps", "ST_Touches", "ST_Within"} {
		for table, shape := range map[string]string{"osm_pois": sqlArea, "osm_routes": sqlGeoArea} {
			column, distance := "geom", ""
			if table == "osm_routes" {
				if !slices.Contains([]string{"ST_CoveredBy", "ST_Covers", "ST_DWithin", "ST_Intersects"}, name) {
					continue
				}
				column = "geom::geography"
			}
			if name == "ST_DWithin" {
				distance = ", 0.01"
			}
			for _, args := range []string{column + ", " + shape, shape + ", " + column} {
				query := fmt.Sprintf("SELECT count(*) AS result FROM %s WHERE %s(%s%s)", table, name, args, distance)
				if _, _, err := sqlAgent.ExecuteSQL(t.Context(), query, uuid.NewString(), everyArea, 1); err != nil {
					t.Errorf("%s: %v", query, err)
				}
			}
		}
	}
}

// What the listed functions call in turn is available as well. Raster variants
// are left out, because free queries read no rasters.
func TestSQLAgentHasFunctionsBehindTheList(t *testing.T) {
	pool := testdb.Open(t)
	names := slices.Collect(maps.Keys(queryrights.Callable))
	rows, err := pool.Query(t.Context(), `
		SELECT DISTINCT p.oid::regprocedure || ' needs ' || q.proname
		FROM pg_proc p JOIN pg_language l ON l.oid = p.prolang
		CROSS JOIN LATERAL regexp_matches(coalesce(nullif(p.prosrc, ''), pg_get_functiondef(p.oid)), '([[:alpha:]_][[:alnum:]_]*)\s*\(', 'g') call
		JOIN pg_proc q ON q.proname = lower(call[1]) AND q.pronamespace <> 'pg_catalog'::regnamespace
		WHERE p.proname = ANY ($1) AND l.lanname IN ('sql', 'plpgsql') AND p.oid::regprocedure::text !~ 'raster'
			AND has_function_privilege($2, p.oid, 'EXECUTE') AND NOT has_function_privilege($2, q.oid, 'EXECUTE')`,
		names, dbrole.ForDatabase(dbrole.SQLAgent, pool.Config().ConnConfig.Database))
	if err != nil {
		t.Fatal(err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(missing) != 0 {
		t.Errorf("functions without what they need: %v, %v", missing, err)
	}
	// These are expressions of the SQL grammar and not functions.
	expressions := []string{"coalesce", "greatest", "least", "nullif"}
	rows, err = pool.Query(t.Context(), `SELECT name FROM unnest($1::text[]) name WHERE NOT EXISTS (SELECT FROM pg_proc WHERE proname = name) ORDER BY 1`, names)
	if err != nil {
		t.Fatal(err)
	}
	if unknown, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(unknown, expressions) {
		t.Errorf("names without a function: %v, %v, want %v", unknown, err, expressions)
	}
}

func TestSQLAgentStaysOffWithoutFunctionLimit(t *testing.T) {
	db := openSQLAgentTestDB(t)
	sqlAgent := NewSQLAgent(db)
	run := func() error {
		_, _, err := sqlAgent.ExecuteSQL(t.Context(), "SELECT 1 AS one", uuid.NewString(), everyArea, 1)
		return err
	}
	if _, err := db.Pool.Exec(t.Context(), `CREATE FUNCTION synthetic_open_function() RETURNS int LANGUAGE sql AS 'SELECT 1'`); err != nil {
		t.Fatal(err)
	}
	drop := func() {
		if _, err := db.Pool.Exec(t.Context(), `DROP FUNCTION IF EXISTS synthetic_open_function()`); err != nil {
			t.Error(err)
		}
	}
	defer drop()
	err := run()
	if _, ok := errors.AsType[FreeQueriesUnavailableError](err); !ok {
		t.Fatalf("ExecuteSQL = %v, want FreeQueriesUnavailableError", err)
	}
	result := FailedCall(Assistant(), runSQLTool, fmt.Errorf("run_sql: %w", err))
	if result.Summary != freeQueriesUnavailableModelMessage || !strings.Contains(result.Summary, "other tools") {
		t.Errorf("summary = %q", result.Summary)
	}
	if result.Outcome != OutcomeBlocked || result.ReasonCode != "unavailable" || result.Reason != ReasonNotInstalled {
		t.Errorf("result = %+v, want a blocked call", result)
	}
	drop()
	if err := run(); err != nil {
		t.Errorf("after the function is gone: %v", err)
	}
}

// PostgreSQL also runs a function that is written like a field of its argument.
// Free queries read fields that way and run the functions of the list.
func TestSQLAgentFieldNotation(t *testing.T) {
	program := &database.DB{}
	program.Pool, program.Accounts = strict.Open(t)
	if err := program.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.ReadonlyPool.Close)
	sqlAgent, userID := NewSQLAgent(program), uuid.NewString()
	ctx := dbaccount.As(t.Context(), userID)
	external := WithAccess(ctx, ExternalAccess(uuid.NewString()))

	for function, value := range map[string]string{
		"pg_try_advisory_xact_lock": "4242::bigint",
		"pg_sleep_for":              "interval '0 seconds'",
		"current_setting":           "'TimeZone'::text",
		"pg_relation_filepath":      "'tags'::regclass",
		"to_regproc":                "'now'::text",
		"ts_stat":                   "'SELECT to_tsvector(name) FROM tags'::text",
		"pg_typeof":                 "1",
	} {
		for _, query := range []string{
			"SELECT (%[2]s).%[1]s AS x",
			`SELECT (%[2]s) . /* field */ "%[1]s" AS x`,
			"SELECT (ARRAY[%[2]s])[1].%[1]s AS x",
			"SELECT (array_agg(%[2]s))[1].%[1]s AS x",
			"SELECT q.%[1]s AS x FROM unnest(ARRAY[%[2]s]) q",
			"SELECT 1 AS x FROM unnest(ARRAY[%[2]s]) q WHERE q.%[1]s IS NOT NULL",
			"SELECT TREAT(%[2]s AS %[1]s) AS x",
			"SELECT (%[2]s).%[3]s AS x",
		} {
			query = fmt.Sprintf(query, function, value, strings.ToUpper(function))
			for name, ctx := range map[string]context.Context{"assistant": ctx, "external access": external} {
				if rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 1); !errors.Is(err, sqlOperation) {
					t.Errorf("%s: %s: %v, %v; want a refused operation", name, query, rows, err)
				}
			}
		}
	}
	for _, query := range []string{"SELECT user AS x", "SELECT system_user AS x"} {
		if _, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 1); !errors.Is(err, sqlOperation) {
			t.Errorf("%s: %v; want a refused operation", query, err)
		}
	}
	for _, query := range []string{
		"SELECT a.timezone, a.title, t.name, r.version FROM activities a, tags t, automation_rules r",
		"SELECT p.date, (p).tss AS score FROM pmc_daily p",
		"SELECT q.name, q.time, q.year, q.text, q.total FROM (SELECT 'a' AS name, now() AS time, 2026 AS year, 'b' AS text, 3 AS total) q",
		"SELECT (q.title).length AS n FROM (SELECT 'abc'::text AS title) q",
	} {
		if _, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 1); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}

	// A column of a free-query table that shares its name with a function free
	// queries do not run would be refused, unless the function only converts.
	rows, err := program.Pool.Query(ctx, `SELECT DISTINCT column_name::text FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = ANY($1::text[])`, slices.Collect(maps.Keys(TableWhitelist)))
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	err = sqlAgent.withSQLReader(ctx, userID, everyArea, func(tx pgx.Tx) error {
		for _, column := range columns {
			if other, err := queryrights.NamesOther(ctx, tx, []string{column}); err != nil || other {
				t.Errorf("column %s is refused: %t, %v", column, other, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
