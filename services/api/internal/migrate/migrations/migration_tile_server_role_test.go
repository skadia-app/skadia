package migrations_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const (
	tileServerRole = "skadia_tiles"
	// tileFunctionSearchPath is the proconfig entry every function source and
	// every skadia_* helper it calls must carry (pg_temp last).
	tileFunctionSearchPath = "search_path=pg_catalog, public, pg_temp"
)

func findTileServerRoleMigrationFiles(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	read := func(pattern string) string {
		t.Helper()
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		if len(matches) != 1 {
			t.Fatalf("expected 1 %s file, got %v", pattern, matches)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("*_tile_server_role.up.sql"), read("*_tile_server_role.down.sql")
}

func readMartinTableSources(t *testing.T) map[string]martinTableSource {
	t.Helper()
	raw, err := os.ReadFile(martinConfigPath)
	if err != nil {
		t.Fatalf("read %s: %v", martinConfigPath, err)
	}
	var cfg struct {
		Postgres struct {
			Tables map[string]martinTableSource `yaml:"tables"`
		} `yaml:"postgres"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse %s: %v", martinConfigPath, err)
	}
	return cfg.Postgres.Tables
}

// tileFunctionOID resolves a tile function source by the signature the tile
// server calls: (z integer, x integer, y integer, query_params json).
func tileFunctionOID(ctx context.Context, t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, schema, name string) uint32 {
	t.Helper()
	var oid uint32
	if err := q.QueryRow(ctx,
		`SELECT to_regprocedure(format('%I.%I(integer, integer, integer, json)', $1::text, $2::text))::oid`,
		schema, name,
	).Scan(&oid); err != nil || oid == 0 {
		t.Fatalf("function source %s.%s(integer, integer, integer, json) not found (err=%v)", schema, name, err)
	}
	return oid
}

func scopedTileRole(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	var tileServerRole string
	if err := pool.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_tiles')`).Scan(&tileServerRole); err != nil {
		t.Fatal(err)
	}
	return tileServerRole
}

func TestMigration_TileServerRole_RoleAttributes(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tileServerRole := scopedTileRole(t, ctx, pool)

	var canLogin, super, createRole, createDB, bypassRLS, replication bool
	if err := pool.QueryRow(ctx,
		`SELECT rolcanlogin, rolsuper, rolcreaterole, rolcreatedb, rolbypassrls, rolreplication
		 FROM pg_roles WHERE rolname = $1`, tileServerRole,
	).Scan(&canLogin, &super, &createRole, &createDB, &bypassRLS, &replication); err != nil {
		t.Fatalf("read %s attributes: %v", tileServerRole, err)
	}
	if !canLogin {
		t.Errorf("%s cannot log in", tileServerRole)
	}
	if super || createRole || createDB || bypassRLS || replication {
		t.Errorf("%s has elevated attributes: super=%v createrole=%v createdb=%v bypassrls=%v replication=%v",
			tileServerRole, super, createRole, createDB, bypassRLS, replication)
	}

	var memberOf int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.member WHERE r.rolname = $1`,
		tileServerRole,
	).Scan(&memberOf); err != nil {
		t.Fatalf("read %s memberships: %v", tileServerRole, err)
	}
	if memberOf != 0 {
		t.Errorf("%s is a member of %d roles, want none", tileServerRole, memberOf)
	}

	var canCreate bool
	if err := pool.QueryRow(ctx, `SELECT has_schema_privilege($1::name, 'public', 'CREATE')`, tileServerRole).Scan(&canCreate); err != nil {
		t.Fatalf("check CREATE on public: %v", err)
	}
	if canCreate {
		t.Errorf("%s can create objects in schema public", tileServerRole)
	}
}

// TestMigration_TileServerRole_FunctionSourcesAreDefiner guards every
// function source in the tile server config at the head of the migration
// chain: a later CREATE OR REPLACE that drops SECURITY DEFINER or the pinned
// search_path, or a new source without grants, fails here.
func TestMigration_TileServerRole_FunctionSourcesAreDefiner(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tileServerRole := scopedTileRole(t, ctx, pool)

	sources := readMartinFunctionSources(t)
	if len(sources) == 0 {
		t.Fatal("tile server config lists no function sources")
	}

	var dataOwner string
	if err := pool.QueryRow(ctx, `SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.activities'::regclass`).Scan(&dataOwner); err != nil {
		t.Fatalf("read activities owner: %v", err)
	}

	for name, src := range sources {
		oid := tileFunctionOID(ctx, t, pool, src.Schema, src.Function)

		var secDef bool
		var config []string
		var owner string
		var publicExec, tilesExec, readonlyExec bool
		if err := pool.QueryRow(ctx, `
			SELECT p.prosecdef,
			       coalesce(p.proconfig, '{}'),
			       pg_get_userbyid(p.proowner),
			       EXISTS (
			           SELECT 1 FROM aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
			           WHERE a.grantee = 0 AND a.privilege_type = 'EXECUTE'
			       ),
			       has_function_privilege($2::name, p.oid, 'EXECUTE'),
			       has_function_privilege(public.skadia_db_role('skadia_readonly')::name, p.oid, 'EXECUTE')
			FROM pg_proc p WHERE p.oid = $1`, oid, tileServerRole,
		).Scan(&secDef, &config, &owner, &publicExec, &tilesExec, &readonlyExec); err != nil {
			t.Fatalf("source %q: read %s: %v", name, src.Function, err)
		}
		if !secDef {
			t.Errorf("source %q: %s is not SECURITY DEFINER", name, src.Function)
		}
		if !slices.Contains(config, tileFunctionSearchPath) {
			t.Errorf("source %q: %s proconfig = %v, want %q", name, src.Function, config, tileFunctionSearchPath)
		}
		if owner != dataOwner || owner == tileServerRole {
			t.Errorf("source %q: %s owned by %q, want the data owner %q", name, src.Function, owner, dataOwner)
		}
		if publicExec {
			t.Errorf("source %q: PUBLIC can execute %s", name, src.Function)
		}
		if !tilesExec {
			t.Errorf("source %q: %s cannot execute %s", name, tileServerRole, src.Function)
		}
		if readonlyExec {
			t.Errorf("source %q: skadia_readonly can execute %s", name, src.Function)
		}

		assertCalledHelpersPinned(ctx, t, pool, src.Function, oid)
	}
}

var skadiaHelperCall = regexp.MustCompile(`\b(skadia_[a-z0-9_]+)\s*\(`)

// assertCalledHelpersPinned follows skadia_* calls in a definer function
// (recursively) and checks that no called helper overrides search_path with a
// value that would put pg_temp first while running with definer privileges.
func assertCalledHelpersPinned(ctx context.Context, t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, root string, rootOID uint32) {
	t.Helper()
	seen := map[uint32]bool{rootOID: true}
	queue := []uint32{rootOID}
	for len(queue) > 0 {
		oid := queue[0]
		queue = queue[1:]
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_functiondef($1)`, oid).Scan(&def); err != nil {
			t.Fatalf("%s: read definition of %d: %v", root, oid, err)
		}
		names := map[string]bool{}
		for _, m := range skadiaHelperCall.FindAllStringSubmatch(def, -1) {
			names[m[1]] = true
		}
		for helper := range names {
			rows, err := pool.Query(ctx,
				`SELECT p.oid, p.oid::regprocedure::text, coalesce(p.proconfig, '{}')
				 FROM pg_proc p WHERE p.pronamespace = 'public'::regnamespace AND p.proname = $1`, helper)
			if err != nil {
				t.Fatalf("%s: look up helper %s: %v", root, helper, err)
			}
			for rows.Next() {
				var helperOID uint32
				var signature string
				var config []string
				if err := rows.Scan(&helperOID, &signature, &config); err != nil {
					t.Fatalf("%s: scan helper %s: %v", root, helper, err)
				}
				if seen[helperOID] {
					continue // already checked, or the function's own header
				}
				seen[helperOID] = true
				queue = append(queue, helperOID)
				for _, c := range config {
					if strings.HasPrefix(c, "search_path=") && c != tileFunctionSearchPath {
						t.Errorf("%s calls %s with proconfig %q; want %q or no search_path override", root, signature, c, tileFunctionSearchPath)
					}
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("%s: helper rows %s: %v", root, helper, err)
			}
		}
	}
}

func TestMigration_TileServerRole_TableSourcesReadable(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tileServerRole := scopedTileRole(t, ctx, pool)

	tables := readMartinTableSources(t)
	if len(tables) == 0 {
		t.Fatal("tile server config lists no table sources")
	}
	for name, src := range tables {
		var ok bool
		if err := pool.QueryRow(ctx,
			`SELECT has_table_privilege($1::name, format('%I.%I', $2::text, $3::text), 'SELECT')`,
			tileServerRole, src.Schema, src.Table,
		).Scan(&ok); err != nil {
			t.Fatalf("source %q: check SELECT on %s.%s: %v", name, src.Schema, src.Table, err)
		}
		if !ok {
			t.Errorf("source %q: %s cannot read %s.%s", name, tileServerRole, src.Schema, src.Table)
		}
	}
}

// asTileServerRole switches the transaction to the tile server role. The test
// connection is the migration owner, which may SET ROLE to any role it
// created.
func asTileServerRole(ctx context.Context, t *testing.T, tx pgx.Tx, tileServerRole string) {
	t.Helper()
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{tileServerRole}.Sanitize()); err != nil {
		t.Fatalf("SET LOCAL ROLE %s: %v", tileServerRole, err)
	}
}

func TestMigration_TileServerRole_DirectTableAccessDenied(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tileServerRole := scopedTileRole(t, ctx, pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	asTileServerRole(ctx, t, tx, tileServerRole)

	for _, table := range []string{
		"activities", "activity_tracks", "activity_geo_tags", "activity_tags",
		"activity_gear_assignments", "heatmap_lines", "heatmap_points", "users",
		"osm_forests", "osm_waters", "osm_waterways",
	} {
		if _, err := tx.Exec(ctx, "SAVEPOINT direct_read"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, err := tx.Exec(ctx, "SELECT 1 FROM public."+table+" LIMIT 1")
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || pgErr.Code != "42501" {
			t.Errorf("SELECT on %s as %s: err = %v, want permission denied (42501)", table, tileServerRole, err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT direct_read"); err != nil {
			t.Fatalf("rollback to savepoint: %v", err)
		}
	}

	// Helpers are not function sources; the tile server role reaches them
	// only through the definer functions.
	if _, err := tx.Exec(ctx, "SAVEPOINT helper_call"); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err = tx.Exec(ctx, `SELECT public.skadia_heatmap_country_filter_matches('{"country_codes":"DE"}'::json, gen_random_uuid())`)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
		t.Errorf("direct helper call as %s: err = %v, want permission denied on activities (42501)", tileServerRole, err)
	}
	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT helper_call"); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}
}

// TestMigration_TileServerRole_PerUserTilesThroughDefiner checks, as the tile
// server role, that per-user tiles still return the requested user's data,
// that the tile server's function discovery sees every source, and that
// temporary objects of the calling session cannot shadow the tables the
// definer functions read.
func TestMigration_TileServerRole_PerUserTilesThroughDefiner(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tileServerRole := scopedTileRole(t, ctx, pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ownerID := uuid.NewString()
	otherID := uuid.NewString()
	activityID := uuid.NewString()
	for _, id := range []string{ownerID, otherID} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			id, "tiles-"+id[:8], "tiles-"+id[:8]+"@example.com",
		); err != nil {
			t.Fatalf("insert synthetic user: %v", err)
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', NOW())`,
		activityID, ownerID,
	); err != nil {
		t.Fatalf("insert synthetic activity: %v", err)
	}
	const summitOsmID = int64(990000000101)
	if _, err := tx.Exec(ctx,
		`INSERT INTO osm_pois (id, osm_type, osm_id, name, category, type, subtype, ele, geom)
		 VALUES (990000000101, 'N', $1, 'Synthetic Tiles Summit', 'summit', 'peak', 'peak', 2101,
		         ST_SetSRID(ST_MakePoint(10.0105, 47.0105), 4326))`,
		summitOsmID,
	); err != nil {
		t.Fatalf("insert synthetic osm_pois: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id) VALUES ($1, 'summit', 'Synthetic Tiles Summit', 'N', $2)`,
		activityID, summitOsmID,
	); err != nil {
		t.Fatalf("insert synthetic geo tag: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
		 VALUES ($1, $2, 'hiking',
		         ST_GeomFromText('LINESTRING(10.000 47.000, 10.002 47.002, 10.004 47.004)', 4326),
		         ST_Transform(ST_GeomFromText('LINESTRING(10.000 47.000, 10.002 47.002, 10.004 47.004)', 4326), 3857),
		         CURRENT_DATE)`,
		ownerID, activityID,
	); err != nil {
		t.Fatalf("insert synthetic heatmap_lines: %v", err)
	}

	asTileServerRole(ctx, t, tx, tileServerRole)

	// The tile server lists function sources from information_schema.routines,
	// which shows only functions the current role may execute.
	sources := readMartinFunctionSources(t)
	rows, err := tx.Query(ctx, `SELECT routine_schema, routine_name FROM information_schema.routines`)
	if err != nil {
		t.Fatalf("list routines as %s: %v", tileServerRole, err)
	}
	visible := map[string]bool{}
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			t.Fatalf("scan routine: %v", err)
		}
		visible[schema+"."+name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("routines rows: %v", err)
	}
	for name, src := range sources {
		if !visible[src.Schema+"."+src.Function] {
			t.Errorf("source %q: %s.%s is not visible to %s in information_schema.routines", name, src.Schema, src.Function, tileServerRole)
		}
	}

	summitVisited := func(userID string) bool {
		t.Helper()
		z := 14
		x, y := lonLatToTile(10.0105, 47.0105, z)
		var mvt []byte
		if err := tx.QueryRow(ctx, `SELECT summits_mvt($1, $2, $3, $4::json)`,
			z, x, y, `{"user_id":"`+userID+`"}`).Scan(&mvt); err != nil {
			t.Fatalf("summits_mvt as %s: %v", tileServerRole, err)
		}
		for _, props := range mvtFeatureProps(t, mvt, "summits") {
			if props["name"] == "Synthetic Tiles Summit" {
				visited, _ := props["visited"].(bool)
				return visited
			}
		}
		t.Fatalf("summits_mvt as %s: synthetic summit missing from the tile", tileServerRole)
		return false
	}
	heatmapFeatures := func(params string) int {
		t.Helper()
		z := 12
		x, y := lonLatToTile(10.002, 47.002, z)
		var mvt []byte
		if err := tx.QueryRow(ctx, `SELECT heatmap_lines_mvt($1, $2, $3, $4::json)`, z, x, y, params).Scan(&mvt); err != nil {
			t.Fatalf("heatmap_lines_mvt(%s) as %s: %v", params, tileServerRole, err)
		}
		return len(mvtFeatureProps(t, mvt, "heatmap_lines"))
	}

	if !summitVisited(ownerID) {
		t.Error("summits_mvt: owner's summit not marked visited")
	}
	if summitVisited(otherID) {
		t.Error("summits_mvt: other user sees the owner's visit")
	}
	if n := heatmapFeatures(`{"user_id":"` + ownerID + `"}`); n != 1 {
		t.Errorf("heatmap_lines_mvt: owner gets %d features, want 1", n)
	}
	if n := heatmapFeatures(`{"user_id":"` + otherID + `"}`); n != 0 {
		t.Errorf("heatmap_lines_mvt: other user gets %d features, want 0", n)
	}
	// is_electric defaults to false, so the modifier helper filters the line out.
	if n := heatmapFeatures(`{"user_id":"` + ownerID + `","is_electric":"true"}`); n != 0 {
		t.Errorf("heatmap_lines_mvt is_electric=true: owner gets %d features, want 0", n)
	}

	// Temporary tables of the calling session must not shadow the real ones,
	// neither in the definer functions nor in the helpers they call.
	otherActivityID := uuid.NewString()
	for _, stmt := range []string{
		`CREATE TEMP TABLE activities (id uuid, user_id uuid, is_electric boolean, is_commute boolean, visited_country_codes text[])`,
		`CREATE TEMP TABLE activity_geo_tags (activity_id uuid, category text, osm_id bigint)`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("create temp table as %s: %v", tileServerRole, err)
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO pg_temp.activities VALUES ($1, $2, true, false, '{}'), ($3, $4, true, false, '{}')`,
		otherActivityID, otherID, activityID, ownerID,
	); err != nil {
		t.Fatalf("fill temp activities: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO pg_temp.activity_geo_tags VALUES ($1, 'summit', $2)`, otherActivityID, summitOsmID,
	); err != nil {
		t.Fatalf("fill temp activity_geo_tags: %v", err)
	}
	if summitVisited(otherID) {
		t.Error("summits_mvt read a temporary activity_geo_tags table of the calling session")
	}
	if n := heatmapFeatures(`{"user_id":"` + ownerID + `","is_electric":"true"}`); n != 0 {
		t.Errorf("heatmap modifier helper read a temporary activities table (%d features)", n)
	}
}

type tileFunctionState struct {
	secDef     bool
	config     []string
	publicExec bool
}

func readTileFunctionState(ctx context.Context, t *testing.T, tx pgx.Tx, oid uint32) tileFunctionState {
	t.Helper()
	var s tileFunctionState
	if err := tx.QueryRow(ctx, `
		SELECT p.prosecdef, coalesce(p.proconfig, '{}'),
		       EXISTS (
		           SELECT 1 FROM aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
		           WHERE a.grantee = 0 AND a.privilege_type = 'EXECUTE'
		       )
		FROM pg_proc p WHERE p.oid = $1`, oid,
	).Scan(&s.secDef, &s.config, &s.publicExec); err != nil {
		t.Fatalf("read function %d: %v", oid, err)
	}
	return s
}

func TestMigration_TileServerRole_DownRestoresAndUpReapplies(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	upSQL, downSQL := findTileServerRoleMigrationFiles(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Remove later views that use the installation role helper.
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := tx.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	// Replay this historical migration against its original role grants.
	if _, err := tx.Exec(ctx, readMigrationFileBySuffix(t, "_installation_roles.down.sql")); err != nil {
		t.Fatalf("restore historical role grants: %v", err)
	}

	sources := readMartinFunctionSources(t)
	oids := map[string]uint32{}
	for _, src := range sources {
		oids[src.Function] = tileFunctionOID(ctx, t, tx, src.Schema, src.Function)
	}
	helperConfig := func(signature string) []string {
		t.Helper()
		var config []string
		if err := tx.QueryRow(ctx, `SELECT coalesce(proconfig, '{}') FROM pg_proc WHERE oid = $1::text::regprocedure`, signature).Scan(&config); err != nil {
			t.Fatalf("read %s: %v", signature, err)
		}
		return config
	}
	helpers := []string{
		"public.skadia_sport_tuple_filter_matches(text, text, text)",
		"public.skadia_heatmap_modifier_filter_matches(json, uuid)",
		"public.skadia_heatmap_country_filter_matches(json, uuid)",
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down: %v", err)
	}
	for fn, oid := range oids {
		s := readTileFunctionState(ctx, t, tx, oid)
		if s.secDef || len(s.config) != 0 || !s.publicExec {
			t.Errorf("after down %s = %+v, want SECURITY INVOKER, no proconfig, PUBLIC EXECUTE", fn, s)
		}
	}
	for _, h := range helpers {
		if got := helperConfig(h); !slices.Equal(got, []string{"search_path=public"}) {
			t.Errorf("after down %s proconfig = %v, want [search_path=public]", h, got)
		}
	}
	// The role is dropped, or kept only because another database of the
	// cluster still references it; either way this database grants it nothing.
	var grants int
	if err := tx.QueryRow(ctx, `
		WITH r AS (SELECT oid FROM pg_roles WHERE rolname = $1)
		SELECT
		  (SELECT count(*) FROM pg_proc p, aclexplode(p.proacl) a, r WHERE a.grantee = r.oid)
		+ (SELECT count(*) FROM pg_class c, aclexplode(c.relacl) a, r WHERE a.grantee = r.oid)
		+ (SELECT count(*) FROM pg_namespace n, aclexplode(n.nspacl) a, r WHERE a.grantee = r.oid)
		+ (SELECT count(*) FROM pg_database d, aclexplode(d.datacl) a, r
		   WHERE d.datname = current_database() AND a.grantee = r.oid)`, tileServerRole,
	).Scan(&grants); err != nil {
		t.Fatalf("count remaining grants: %v", err)
	}
	if grants != 0 {
		t.Errorf("after down %s still holds %d grants in this database", tileServerRole, grants)
	}

	// Up must apply on top of the down state and stay idempotent.
	for i := range 2 {
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("up run %d: %v", i+1, err)
		}
	}
	for fn, oid := range oids {
		s := readTileFunctionState(ctx, t, tx, oid)
		if !s.secDef || !slices.Contains(s.config, tileFunctionSearchPath) || s.publicExec {
			t.Errorf("after up %s = %+v, want SECURITY DEFINER, %q, no PUBLIC EXECUTE", fn, s, tileFunctionSearchPath)
		}
	}
	for _, h := range helpers {
		if got := helperConfig(h); !slices.Equal(got, []string{tileFunctionSearchPath}) {
			t.Errorf("after up %s proconfig = %v, want [%s]", h, got, tileFunctionSearchPath)
		}
	}
	var tilesExec bool
	if err := tx.QueryRow(ctx, `SELECT has_function_privilege($1::name, 'public.summits_mvt(integer, integer, integer, json)', 'EXECUTE')`, tileServerRole).Scan(&tilesExec); err != nil {
		t.Fatalf("check EXECUTE after up: %v", err)
	}
	if !tilesExec {
		t.Errorf("after up %s cannot execute summits_mvt", tileServerRole)
	}
}

// tileServerHelpers are the skadia_* helpers the definer function sources
// call; the tile-server-role migration pins their search_path.
var tileServerHelpers = []string{
	"skadia_sport_tuple_filter_matches",
	"skadia_heatmap_modifier_filter_matches",
	"skadia_heatmap_country_filter_matches",
}

var (
	pinnedSearchPathSQL = regexp.MustCompile(`(?i)search_path\s*(=|TO)\s*'?pg_catalog'?\s*,\s*'?public'?\s*,\s*'?pg_temp'?`)
	securityDefinerSQL  = regexp.MustCompile(`(?i)\bSECURITY\s+DEFINER\b`)
)

// tileFunctionRedefinitionProblems lists what a migration file that runs
// after the tile-server-role migration breaks when it redefines a function
// source or helper with CREATE [OR REPLACE] FUNCTION: CREATE OR REPLACE resets
// SECURITY DEFINER and SET search_path, and DROP + CREATE also drops the
// EXECUTE grant. Patches through pg_get_functiondef keep both and are not
// matched.
func tileFunctionRedefinitionProblems(sql string, sources, helpers []string) []string {
	var problems []string
	creates := func(name string) bool {
		return regexp.MustCompile(`(?is)CREATE\s+(OR\s+REPLACE\s+)?FUNCTION\s+(public\.)?` + regexp.QuoteMeta(name) + `\s*\(`).MatchString(sql)
	}
	drops := func(name string) bool {
		return regexp.MustCompile(`(?is)DROP\s+FUNCTION\s+(IF\s+EXISTS\s+)?(public\.)?` + regexp.QuoteMeta(name) + `\b`).MatchString(sql)
	}
	for _, name := range sources {
		if !creates(name) {
			continue
		}
		if !securityDefinerSQL.MatchString(sql) {
			problems = append(problems, name+": redefined without SECURITY DEFINER")
		}
		if !pinnedSearchPathSQL.MatchString(sql) {
			problems = append(problems, name+": redefined without SET search_path = pg_catalog, public, pg_temp")
		}
		if drops(name) && !strings.Contains(sql, tileServerRole) {
			problems = append(problems, name+": dropped and recreated without granting EXECUTE to "+tileServerRole)
		}
	}
	for _, name := range helpers {
		if creates(name) && !pinnedSearchPathSQL.MatchString(sql) {
			problems = append(problems, name+": redefined without SET search_path = pg_catalog, public, pg_temp")
		}
	}
	return problems
}

func TestMigration_TileServerRole_RedefinitionCheckDetectsProblems(t *testing.T) {
	sources := []string{"summits_mvt"}
	bad := "CREATE OR REPLACE FUNCTION summits_mvt(z integer, x integer, y integer, query_params json)\nRETURNS bytea LANGUAGE plpgsql STABLE AS $$ BEGIN RETURN NULL; END $$;"
	if got := tileFunctionRedefinitionProblems(bad, sources, tileServerHelpers); len(got) != 2 {
		t.Fatalf("plain CREATE OR REPLACE: problems = %v, want missing definer and search_path", got)
	}
	good := "CREATE OR REPLACE FUNCTION public.summits_mvt(z integer, x integer, y integer, query_params json)\nRETURNS bytea LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$ BEGIN RETURN NULL; END $$;"
	if got := tileFunctionRedefinitionProblems(good, sources, tileServerHelpers); len(got) != 0 {
		t.Fatalf("definer redefinition: problems = %v, want none", got)
	}
	dropped := "DROP FUNCTION IF EXISTS summits_mvt(integer, integer, integer, json);\n" + good
	if got := tileFunctionRedefinitionProblems(dropped, sources, tileServerHelpers); len(got) != 1 {
		t.Fatalf("drop + create without grant: problems = %v, want the missing grant", got)
	}
	helper := "CREATE OR REPLACE FUNCTION skadia_heatmap_country_filter_matches(query_params json, activity_id uuid) RETURNS boolean LANGUAGE sql SET search_path = public AS $$ SELECT true $$;"
	if got := tileFunctionRedefinitionProblems(helper, sources, tileServerHelpers); len(got) != 1 {
		t.Fatalf("helper with search_path = public: problems = %v, want one", got)
	}
}

// TestMigration_TileServerRole_LaterMigrationsKeepDefiner covers the up and
// the down files of every migration after the tile-server-role migration. The
// head-of-chain test only sees the result of the up path; a down migration
// that restores an older function body would otherwise drop SECURITY DEFINER
// unnoticed.
func TestMigration_TileServerRole_LaterMigrationsKeepDefiner(t *testing.T) {
	own, err := filepath.Glob("*_tile_server_role.up.sql")
	if err != nil || len(own) != 1 {
		t.Fatalf("find tile-server-role migration: %v %v", own, err)
	}
	ownNumber, err := strconv.Atoi(strings.SplitN(own[0], "_", 2)[0])
	if err != nil {
		t.Fatalf("parse migration number of %s: %v", own[0], err)
	}

	var sources []string
	for _, src := range readMartinFunctionSources(t) {
		sources = append(sources, src.Function)
	}

	files, err := filepath.Glob("*.sql")
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	for _, f := range files {
		n, err := strconv.Atoi(strings.SplitN(f, "_", 2)[0])
		if err != nil || n <= ownNumber {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for _, p := range tileFunctionRedefinitionProblems(string(b), sources, tileServerHelpers) {
			t.Errorf("%s: %s", f, p)
		}
	}
}
