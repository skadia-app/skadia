package osm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

var (
	requiredIndexIdentRe  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	requiredIndexCreateRe = regexp.MustCompile(`^CREATE (UNIQUE )?INDEX (CONCURRENTLY )?IF NOT EXISTS [a-z][a-z0-9_]* ON public\.osm_[a-z0-9_]+ USING (btree|gist|gin) \(.+\)( WHERE \(.+\))?$`)
)

func TestRequiredIndexes_Registry(t *testing.T) {
	names := map[string]bool{}
	bodies := map[string]bool{}
	for _, ix := range requiredIndexes {
		if names[ix.Name] {
			t.Errorf("duplicate index name %q", ix.Name)
		}
		names[ix.Name] = true
		key := fmt.Sprintf("%s|%t|%s", ix.Table, ix.Unique, ix.Body)
		if bodies[key] {
			t.Errorf("index %q duplicates the definition of another entry on %s", ix.Name, ix.Table)
		}
		bodies[key] = true
		if !requiredIndexIdentRe.MatchString(ix.Name) || len(ix.Name) > 63 {
			t.Errorf("index name %q is not a plain identifier of at most 63 bytes", ix.Name)
		}
		if !strings.HasPrefix(ix.Table, "osm_") || !requiredIndexIdentRe.MatchString(ix.Table) {
			t.Errorf("index %q names table %q, want a plain osm_* table", ix.Name, ix.Table)
		}
		for _, concurrently := range []bool{false, true} {
			if stmt := ix.CreateSQL("public", concurrently); !requiredIndexCreateRe.MatchString(stmt) {
				t.Errorf("index %q does not render as CREATE INDEX: %s", ix.Name, stmt)
			}
		}
		if strings.Contains(ix.Body, "forest_pct") || strings.Contains(ix.Body, "traffic_class") {
			t.Errorf("index %q covers a column deliberately left unindexed: %s", ix.Name, ix.Body)
		}
	}
}

func TestRequiredIndexes_CreateSQL(t *testing.T) {
	ix := RequiredIndex{Name: "idx_x", Table: "osm_x", Unique: true, Body: "USING btree (osm_id)"}
	if got, want := ix.CreateSQL("public", true), "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_x ON public.osm_x USING btree (osm_id)"; got != want {
		t.Errorf("CreateSQL = %q, want %q", got, want)
	}
	ix.Unique = false
	if got, want := ix.CreateSQL("s", false), "CREATE INDEX IF NOT EXISTS idx_x ON s.osm_x USING btree (osm_id)"; got != want {
		t.Errorf("CreateSQL = %q, want %q", got, want)
	}
}

// TestRequiredIndexes_SatisfiedByMigratedSchema checks every entry against
// a freshly migrated database: the registry and the migrations agree, and
// each Body is spelled the way pg_get_indexdef prints it (otherwise the
// equivalence test would never match and the maintenance would build
// duplicates). Read-only.
func TestRequiredIndexes_SatisfiedByMigratedSchema(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	for _, ix := range requiredIndexes {
		indexes, err := tableIndexes(ctx, pool, "public", ix.Table)
		if err != nil {
			t.Fatalf("list indexes of %s: %v", ix.Table, err)
		}
		if len(indexes) == 0 {
			t.Errorf("table %s of index %q has no indexes or does not exist", ix.Table, ix.Name)
			continue
		}
		found := false
		var bodies []string
		for _, ex := range indexes {
			bodies = append(bodies, ex.body)
			if ex.valid && ex.unique == ix.Unique && ex.body == ix.Body {
				found = true
			}
		}
		if !found {
			t.Errorf("no index on %s matches %q (%s); existing: %q", ix.Table, ix.Name, ix.Body, bodies)
		}
	}
}

// requiredIndexTestSchema creates a scratch schema with one OSM-like table
// and returns the context, pool and schema name.
func requiredIndexTestSchema(t *testing.T) (context.Context, *pgxpool.Pool, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	schema := fmt.Sprintf("osm_idx_test_%d", time.Now().UnixNano())
	for _, stmt := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".osm_things (osm_id bigint, name text, geom geometry(Point, 4326))",
		"INSERT INTO " + schema + ".osm_things VALUES (1, 'a', ST_SetSRID(ST_MakePoint(10, 47), 4326)), (2, 'b', NULL)",
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	})
	return ctx, pool, schema
}

func testEnsureConfig(schema string, entries ...RequiredIndex) ensureConfig {
	// A lock key of its own, so the test never meets a maintenance run of
	// another test or process.
	return ensureConfig{schema: schema, entries: entries, lockKey: 0x6669747069705f7f}
}

type testIndexState struct {
	exists, valid bool
	body          string
}

func testIndexByName(t *testing.T, ctx context.Context, pool *pgxpool.Pool, schema, name string) testIndexState {
	t.Helper()
	var st testIndexState
	err := pool.QueryRow(ctx, `
		SELECT true, i.indisvalid, `+indexBodySQL("i.indexrelid")+`
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_index i ON i.indexrelid = c.oid
		WHERE n.nspname = $1 AND c.relname = $2`, schema, name).Scan(&st.exists, &st.valid, &st.body)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		t.Fatalf("look up index %s: %v", name, err)
	}
	return st
}

func testIndexCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, schema, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_index WHERE indrelid = to_regclass($1)`,
		schema+"."+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var (
	testNameIdx = RequiredIndex{Name: "osm_things_name_idx", Table: "osm_things", Body: "USING btree (name)"}
	testGeomIdx = RequiredIndex{Name: "osm_things_geom_req", Table: "osm_things", Body: "USING gist (geom)"}
	testIDIdx   = RequiredIndex{Name: "osm_things_osm_id_key", Table: "osm_things", Unique: true, Body: "USING btree (osm_id)"}
)

func TestEnsureRequiredIndexes_CreatesMissingAndIsIdempotent(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	cfg := testEnsureConfig(schema, testNameIdx, testGeomIdx, testIDIdx)

	res, err := ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "" || res.Actions[IndexCreated] != 3 {
		t.Fatalf("first run = %+v, want 3 created", res)
	}
	for _, ix := range cfg.entries {
		st := testIndexByName(t, ctx, pool, schema, ix.Name)
		if !st.exists || !st.valid || st.body != ix.Body {
			t.Errorf("index %s = %+v, want valid with body %q", ix.Name, st, ix.Body)
		}
	}

	res, err = ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexPresent] != 3 || len(res.Actions) != 1 {
		t.Fatalf("second run = %+v, want 3 present and nothing else", res)
	}
	if n := testIndexCount(t, ctx, pool, schema, "osm_things"); n != 3 {
		t.Errorf("osm_things has %d indexes after two runs, want 3", n)
	}
}

func TestEnsureRequiredIndexes_EquivalentIndexUnderOtherNameSatisfies(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	// The name and storage parameters osm2pgsql uses for its geometry index.
	if _, err := pool.Exec(ctx, "CREATE INDEX osm_things_geom_idx ON "+schema+".osm_things USING gist (geom) WITH (fillfactor = 100)"); err != nil {
		t.Fatal(err)
	}
	res, err := ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, testGeomIdx))
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexPresent] != 1 {
		t.Fatalf("run = %+v, want present", res)
	}
	if st := testIndexByName(t, ctx, pool, schema, testGeomIdx.Name); st.exists {
		t.Errorf("a duplicate %s was built next to the equivalent index", testGeomIdx.Name)
	}
}

func TestEnsureRequiredIndexes_RebuildsInvalidIndex(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	// A concurrent unique build over duplicates fails and leaves an
	// invalid index behind, as an interrupted maintenance run would.
	if _, err := pool.Exec(ctx, "INSERT INTO "+schema+".osm_things VALUES (1, 'dup', NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "CREATE UNIQUE INDEX CONCURRENTLY osm_things_osm_id_key ON "+schema+".osm_things USING btree (osm_id)"); err == nil {
		t.Fatal("unique build over duplicates succeeded; cannot set up an invalid index")
	}
	if st := testIndexByName(t, ctx, pool, schema, testIDIdx.Name); !st.exists || st.valid {
		t.Fatalf("setup: index state %+v, want an invalid index", st)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM "+schema+".osm_things WHERE name = 'dup'"); err != nil {
		t.Fatal(err)
	}

	res, err := ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, testIDIdx))
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexRebuilt] != 1 {
		t.Fatalf("run = %+v, want rebuilt", res)
	}
	if st := testIndexByName(t, ctx, pool, schema, testIDIdx.Name); !st.exists || !st.valid {
		t.Errorf("index after rebuild = %+v, want valid", st)
	}
}

func TestEnsureRequiredIndexes_FailedBuildLeavesNoInvalidIndex(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	if _, err := pool.Exec(ctx, "INSERT INTO "+schema+".osm_things VALUES (1, 'dup', NULL)"); err != nil {
		t.Fatal(err)
	}
	res, err := ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, testIDIdx, testNameIdx))
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexUniqueViolation] != 1 || res.Actions[IndexCreated] != 1 {
		t.Fatalf("run = %+v, want one unique_violation and one created", res)
	}
	if st := testIndexByName(t, ctx, pool, schema, testIDIdx.Name); st.exists {
		t.Errorf("failed build left index %+v behind", st)
	}
}

func TestEnsureRequiredIndexes_SkipsMissingTableAndNameConflict(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	missing := RequiredIndex{Name: "osm_absent_name_idx", Table: "osm_absent", Body: "USING btree (name)"}
	// A valid index with another definition holds the entry's name.
	if _, err := pool.Exec(ctx, "CREATE INDEX osm_things_name_idx ON "+schema+".osm_things USING btree (osm_id)"); err != nil {
		t.Fatal(err)
	}
	res, err := ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, missing, testNameIdx))
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexTableMissing] != 1 || res.Actions[IndexNameConflict] != 1 {
		t.Fatalf("run = %+v, want one table_missing and one name_conflict", res)
	}
	if st := testIndexByName(t, ctx, pool, schema, testNameIdx.Name); st.body != "USING btree (osm_id)" {
		t.Errorf("conflicting index was changed: %+v", st)
	}
}

func TestEnsureRequiredIndexes_SkipsWhileLockHeld(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	cfg := testEnsureConfig(schema, testNameIdx)

	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	defer holder.Exec(context.Background(), "SELECT pg_advisory_unlock_all()") //nolint:errcheck
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", cfg.lockKey); err != nil {
		t.Fatal(err)
	}

	res, err := ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "locked" || len(res.Actions) != 0 {
		t.Fatalf("run while locked = %+v, want skipped", res)
	}
	if st := testIndexByName(t, ctx, pool, schema, testNameIdx.Name); st.exists {
		t.Error("index built although another process held the lock")
	}

	if _, err := holder.Exec(ctx, "SELECT pg_advisory_unlock($1)", cfg.lockKey); err != nil {
		t.Fatal(err)
	}
	res, err = ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexCreated] != 1 {
		t.Fatalf("run after unlock = %+v, want created", res)
	}
}

func TestEnsureTableIndexes_PlainBuildInParallel(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	entries := []RequiredIndex{testNameIdx, testGeomIdx, testIDIdx}
	res := ensureTableIndexes(ctx, pool, schema, entries, []string{"osm_things", "osm_absent"}, 3)
	if res.Actions[IndexCreated] != 3 {
		t.Fatalf("run = %+v, want 3 created", res)
	}
	res = ensureTableIndexes(ctx, pool, schema, entries, []string{"osm_things"}, 3)
	if res.Actions[IndexPresent] != 3 {
		t.Fatalf("second run = %+v, want 3 present", res)
	}
}

// TestRequiredIndexes_MigrationIndexesAreListed fails for every index the
// migrations create on an OSM table that is neither required nor listed
// with a reason in notRequiredMigrationIndexes, and for stale list entries.
func TestRequiredIndexes_MigrationIndexesAreListed(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	for _, ix := range requiredIndexes {
		if _, ok := notRequiredMigrationIndexes[ix.Name]; ok {
			t.Errorf("index %q is both required and listed as not required", ix.Name)
		}
	}
	rows, err := pool.Query(ctx, `
		SELECT t.relname::text, c.relname::text
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_class t ON t.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = 'public' AND t.relname LIKE 'osm\_%'`)
	if err != nil {
		t.Fatal(err)
	}
	type idx struct{ table, name string }
	var all []idx
	for rows.Next() {
		var x idx
		if err := rows.Scan(&x.table, &x.name); err != nil {
			t.Fatal(err)
		}
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, x := range all {
		seen[x.name] = true
		if _, ok := notRequiredMigrationIndexes[x.name]; ok {
			continue
		}
		indexes, err := tableIndexes(ctx, pool, "public", x.table)
		if err != nil {
			t.Fatal(err)
		}
		covered := false
		for _, ex := range indexes {
			if ex.name != x.name {
				continue
			}
			for _, ix := range requiredIndexesFor(requiredIndexes, x.table) {
				if ex.body == ix.Body && ex.unique == ix.Unique {
					covered = true
				}
			}
		}
		if !covered {
			t.Errorf("migration index %s on %s is neither in requiredIndexes nor in notRequiredMigrationIndexes", x.name, x.table)
		}
	}
	for name := range notRequiredMigrationIndexes {
		if !seen[name] {
			t.Errorf("notRequiredMigrationIndexes lists %q, which the migrations no longer create", name)
		}
	}
}

func TestAbortIndexRun(t *testing.T) {
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"connection error", ctx, errors.New("conn closed"), true},
		{"cancelled", cancelled, &pgconn.PgError{Code: "23505"}, true},
		{"admin shutdown", ctx, &pgconn.PgError{Code: "57P01"}, true},
		{"query canceled", ctx, &pgconn.PgError{Code: "57014"}, true},
		{"out of memory", ctx, &pgconn.PgError{Code: "53200"}, true},
		{"deadlock", ctx, &pgconn.PgError{Code: "40P01"}, true},
		{"lock timeout", ctx, &pgconn.PgError{Code: "55P03"}, true},
		{"unique violation", ctx, &pgconn.PgError{Code: "23505"}, false},
		{"undefined column", ctx, &pgconn.PgError{Code: "42703"}, false},
		{"program limit", ctx, &pgconn.PgError{Code: "54000"}, false},
	} {
		if got := abortIndexRun(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: abort %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestIndexEnsureResult_Failed(t *testing.T) {
	ok := IndexEnsureResult{Actions: map[IndexAction]int{IndexPresent: 1, IndexCreated: 1, IndexTableMissing: 1, IndexColumnMissing: 2}}
	if ok.Failed() {
		t.Error("missing tables and columns count as failure")
	}
	for _, a := range []IndexAction{IndexFailed, IndexNameConflict, IndexUniqueViolation} {
		if !(IndexEnsureResult{Actions: map[IndexAction]int{a: 1}}).Failed() {
			t.Errorf("%s does not count as failure", a)
		}
	}
}

func TestEnsureRequiredIndexes_UniqueIndexSatisfiesPlainEntry(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	if _, err := pool.Exec(ctx, "CREATE UNIQUE INDEX osm_things_osm_id_uq ON "+schema+".osm_things USING btree (osm_id)"); err != nil {
		t.Fatal(err)
	}
	plain := RequiredIndex{Name: "osm_things_osm_id_idx", Table: "osm_things", Body: "USING btree (osm_id)"}
	res, err := ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, plain))
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexPresent] != 1 {
		t.Fatalf("run = %+v, want present", res)
	}
}

// countBuilds counts the builds ensureIndex starts while the test runs.
func countBuilds(t *testing.T) *int {
	t.Helper()
	n := new(int)
	indexBuildHook = func(RequiredIndex) { *n++ }
	t.Cleanup(func() { indexBuildHook = nil })
	return n
}

func TestEnsureRequiredIndexes_ColumnMissingAndUniqueBackoff(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	builds := countBuilds(t)
	if _, err := pool.Exec(ctx, "INSERT INTO "+schema+".osm_things VALUES (1, 'dup', NULL)"); err != nil {
		t.Fatal(err)
	}
	noColumn := RequiredIndex{Name: "osm_things_nocol_idx", Table: "osm_things", Body: "USING btree (no_such_column)"}
	cfg := testEnsureConfig(schema, testIDIdx, noColumn)

	res, err := ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexUniqueViolation] != 1 || res.Actions[IndexColumnMissing] != 1 || res.Failed() != true {
		t.Fatalf("first run = %+v, want unique_violation and column_missing", res)
	}
	if *builds != 2 {
		t.Fatalf("first run started %d builds, want 2", *builds)
	}

	// Same table version: the unique build is not tried again.
	res, err = ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexUniqueViolation] != 1 || *builds != 3 {
		t.Fatalf("second run = %+v after %d builds, want unique_violation without a new unique build", res, *builds)
	}

	// TRUNCATE gives the table a new relfilenode: the build is tried again.
	for _, stmt := range []string{
		"TRUNCATE " + schema + ".osm_things",
		"INSERT INTO " + schema + ".osm_things VALUES (1, 'a', NULL), (2, 'b', NULL)",
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	res, err = ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, testIDIdx))
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexCreated] != 1 {
		t.Fatalf("run after TRUNCATE = %+v, want created", res)
	}
}

// startTestImport makes regionImportRunning report a running import until
// the returned function is called.
func startTestImport(t *testing.T, ctx context.Context, pool *pgxpool.Pool) func() {
	t.Helper()
	region := fmt.Sprintf("test-osm-index-%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.osm_import_regions (region_id, label, continent, categories, status)
		VALUES ($1, 'Test', 'Test', '{}', 'importing')`, region); err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", regionImportLockKey(region)); err != nil {
		t.Fatal(err)
	}
	done := false
	stop := func() {
		if done {
			return
		}
		done = true
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", regionImportLockKey(region))
		conn.Release()
		_, _ = pool.Exec(context.Background(), "DELETE FROM public.osm_import_regions WHERE region_id = $1", region)
	}
	t.Cleanup(stop)
	return stop
}

func TestEnsureRequiredIndexes_SkipsWhileImportRuns(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	stop := startTestImport(t, ctx, pool)
	cfg := testEnsureConfig(schema, testNameIdx)
	res, err := ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "import_running" || len(res.Actions) != 0 {
		t.Fatalf("run during import = %+v, want skipped", res)
	}
	stop()
	res, err = ensureRequiredIndexes(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Actions[IndexCreated] != 1 {
		t.Fatalf("run after import = %+v, want created", res)
	}
}

func TestEnsureRequiredIndexes_StopsWhenImportStarts(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	started := false
	indexBuildHook = func(RequiredIndex) {
		if !started {
			started = true
			startTestImport(t, ctx, pool)
		}
	}
	t.Cleanup(func() { indexBuildHook = nil })
	res, err := ensureRequiredIndexes(ctx, pool, testEnsureConfig(schema, testNameIdx, testGeomIdx, testIDIdx))
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "import_running" || res.Actions[IndexCreated] != 1 {
		t.Fatalf("run = %+v, want one index built, then stopped for the import", res)
	}
	if st := testIndexByName(t, ctx, pool, schema, testGeomIdx.Name); st.exists {
		t.Error("index built after the import started")
	}
}

// Index creation and comparison must resolve both extensions even when
// the session search path contains neither extension schema.
func TestEnsureRequiredIndexes_PinsSearchPath(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	pcfg := pool.Config()
	pcfg.ConnConfig.RuntimeParams["search_path"] = "pg_catalog"
	sw := dbaccount.NewSwitch(dbaccount.Strict)
	if err := sw.InstallMaps(pcfg); err != nil {
		t.Fatal(err)
	}
	narrow, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer narrow.Close()
	trgm := RequiredIndex{Name: "osm_things_name_trgm", Table: "osm_things", Body: "USING gin (name gin_trgm_ops) WHERE (name IS NOT NULL)"}
	geog := RequiredIndex{Name: "osm_things_geog_idx", Table: "osm_things", Body: "USING gist (((geom)::geography))"}
	cfg := testEnsureConfig(schema, trgm, geog)
	for i, want := range []IndexAction{IndexCreated, IndexPresent} {
		res, err := ensureRequiredIndexes(ctx, narrow, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if res.Actions[want] != 2 {
			t.Fatalf("run %d = %+v, want 2 %s", i+1, res, want)
		}
	}
	// The maintenance connection went back to the pool with its default path.
	var path string
	if err := narrow.QueryRow(dbaccount.MapStructure(ctx), "SHOW search_path").Scan(&path); err != nil {
		t.Fatal(err)
	}
	if path != "pg_catalog" {
		t.Errorf("pooled connection search_path = %q, want pg_catalog", path)
	}
}

func TestRequiredIndexesCoverImportTables(t *testing.T) {
	tables := map[string]bool{}
	for _, index := range requiredIndexes {
		switch index.Table {
		case "osm_country_boundary_edges", "osm_country_boundary_cells":
			// Derived country lookups, built after the merge.
		default:
			tables[index.Table] = true
		}
	}
	osmtest.CheckImportTables(t, slices.Collect(maps.Keys(tables)))
}

func TestRequiredIndexes_WithoutExtensionSearchPath(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SET LOCAL search_path=pg_catalog"); err != nil {
		t.Fatal(err)
	}
	for _, ix := range requiredIndexes {
		if _, err = tx.Exec(ctx, "CREATE TEMP TABLE IF NOT EXISTS "+ix.Table+" (LIKE public."+ix.Table+") ON COMMIT DROP"); err != nil {
			t.Fatal(err)
		}
		if err = tx.QueryRow(ctx, "SELECT "+resolvedIndexBody("$1::text"), ix.Body).Scan(&ix.Body); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, ix.CreateSQL("pg_temp", false)); err != nil {
			t.Fatal(ix.Name, err)
		}
	}
}
