package osm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestComputeOSMImportPGTuning(t *testing.T) {
	tests := []struct {
		name        string
		in          pgTuningInput
		wantMaintMB int64
		wantWorkers int
	}{
		{
			name: "small 1g container keeps maintenance_work_mem at 128MB",
			in: pgTuningInput{
				AvailRAMMB: 32768, HasSharedBuffers: true, PGSharedBuffersMB: 256,
				HasMaintWorkMem: true, PGMaintWorkMemMB: 128,
				HasMaxParallelMaint: true, PGMaxParallelMaint: 2,
			},
			wantMaintMB: 128,
			wantWorkers: 2,
		},
		{
			name: "2g container with 512MB shared_buffers keeps 256MB",
			in: pgTuningInput{
				AvailRAMMB: 16384, HasSharedBuffers: true, PGSharedBuffersMB: 512,
				HasMaintWorkMem: true, PGMaintWorkMemMB: 256,
				HasMaxParallelMaint: true, PGMaxParallelMaint: 2,
			},
			wantMaintMB: 256,
			wantWorkers: 2,
		},
		{
			name: "default 8g Compose with 4GB shared_buffers stays OOM-safe across 4 sessions",
			in: pgTuningInput{
				AvailRAMMB: 32768, HasSharedBuffers: true, PGSharedBuffersMB: 4096,
				HasMaintWorkMem: true, PGMaintWorkMemMB: 512,
				HasMaxParallelMaint: true, PGMaxParallelMaint: 2,
			},
			wantMaintMB: 682,
			wantWorkers: 4,
		},
		{
			name: "explicit 0 parallel workers is preserved",
			in: pgTuningInput{
				AvailRAMMB: 32768, HasSharedBuffers: true, PGSharedBuffersMB: 4096,
				HasMaintWorkMem: true, PGMaintWorkMemMB: 512,
				HasMaxParallelMaint: true, PGMaxParallelMaint: 0,
			},
			wantMaintMB: 682,
			wantWorkers: 0,
		},
		{
			name: "tiny shared_buffers (<1MB) does not fall back to large values",
			in: pgTuningInput{
				AvailRAMMB: 32768, HasSharedBuffers: true, PGSharedBuffersMB: 0,
				HasMaintWorkMem: true, PGMaintWorkMemMB: 32,
				HasMaxParallelMaint: true, PGMaxParallelMaint: 1,
			},
			wantMaintMB: 64,
			wantWorkers: 1,
		},
		{
			name: "never drops below operator-configured maintenance_work_mem",
			in: pgTuningInput{
				AvailRAMMB: 1024, HasSharedBuffers: true, PGSharedBuffersMB: 2048,
				HasMaintWorkMem: true, PGMaintWorkMemMB: 512,
				HasMaxParallelMaint: true, PGMaxParallelMaint: 4,
			},
			wantMaintMB: 512,
			wantWorkers: 4,
		},
		{
			name: "conservative fallback when pg_settings unavailable",
			in: pgTuningInput{
				AvailRAMMB: 16384,
			},
			wantMaintMB: 512,
			wantWorkers: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotMaint, gotWorkers := computeOSMImportPGTuning(tt.in)
			if gotMaint != tt.wantMaintMB || gotWorkers != tt.wantWorkers {
				t.Errorf("computeOSMImportPGTuning() = (%d, %d), want (%d, %d)",
					gotMaint, gotWorkers, tt.wantMaintMB, tt.wantWorkers)
			}
		})
	}
}

func TestPGSettingToMB(t *testing.T) {
	cases := []struct {
		val    int64
		unit   string
		wantMB int64
		wantOK bool
	}{
		{524288, "8kB", 4096, true},
		{262144, "16kB", 4096, true},
		{131072, "32kB", 4096, true},
		{524288, "kB", 512, true},
		{10485760, "B", 10, true},
		{256, "MB", 256, true},
		{2, "GB", 2048, true},
		{1, "TB", 1048576, true},
		{999, "ms", 0, false},
		{999, "", 0, false},
	}
	for _, tc := range cases {
		got, ok := pgSettingToMB(tc.val, tc.unit)
		if got != tc.wantMB || ok != tc.wantOK {
			t.Errorf("pgSettingToMB(%d, %q) = (%d, %v), want (%d, %v)",
				tc.val, tc.unit, got, ok, tc.wantMB, tc.wantOK)
		}
	}
}

func TestBuildOSM2PGSQLPGOptionsAndEnvHelpers(t *testing.T) {
	if got := buildOSM2PGSQLPGOptions("", 512, 4); got != "-c maintenance_work_mem=512MB -c max_parallel_maintenance_workers=4" {
		t.Errorf("buildOSM2PGSQLPGOptions empty = %q", got)
	}
	// Operator-supplied PGOPTIONS must appear AFTER computed defaults so operator wins
	// and a trailing backslash cannot corrupt Skadia's flags.
	if got := buildOSM2PGSQLPGOptions(`-c maintenance_work_mem=128MB -c work_mem=32MB\`, 256, 2); got != `-c maintenance_work_mem=256MB -c max_parallel_maintenance_workers=2 -c maintenance_work_mem=128MB -c work_mem=32MB\` {
		t.Errorf("buildOSM2PGSQLPGOptions precedence = %q", got)
	}

	if !shouldInjectPGOptions("postgres://user:pass@localhost:5432/skadia") {
		t.Error("expected shouldInjectPGOptions=true for standard DB URL")
	}
	if shouldInjectPGOptions("postgres://user:pass@localhost:5432/skadia?options=-c%20work_mem%3D32MB") {
		t.Error("expected shouldInjectPGOptions=false when URL contains options=")
	}
	t.Setenv("SKADIA_OSM_DISABLE_PGOPTIONS", "1")
	if shouldInjectPGOptions("postgres://user:pass@localhost:5432/skadia") {
		t.Error("expected shouldInjectPGOptions=false when SKADIA_OSM_DISABLE_PGOPTIONS=1")
	}

	env := []string{"PATH=/usr/bin", "PGOPTIONS=-c work_mem=16MB", "HOME=/root"}
	if got := getEnvVar(env, "PGOPTIONS"); got != "-c work_mem=16MB" {
		t.Errorf("getEnvVar = %q", got)
	}
	updated := setEnvVar(env, "PGOPTIONS", "-c maintenance_work_mem=256MB -c work_mem=16MB")
	if got := getEnvVar(updated, "PGOPTIONS"); got != "-c maintenance_work_mem=256MB -c work_mem=16MB" {
		t.Errorf("setEnvVar replace = %q", got)
	}
	count := 0
	for _, e := range updated {
		if strings.HasPrefix(e, "PGOPTIONS=") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 PGOPTIONS entry, got %d in %v", count, updated)
	}
}

func TestExtractCorruptedRelation_StagingErrorPrefixes(t *testing.T) {
	if schema, table, _ := extractCorruptedRelation(errors.New("clear osm_way_regions: page corrupted")); schema != "public" || table != "osm_way_regions" {
		t.Errorf("got %q.%q, want public.osm_way_regions", schema, table)
	}
	// The merge's import steps read staging and write public tables.
	if _, table, _ := extractCorruptedRelation(errors.New("import osm_route_regions: page corrupted")); table != "" {
		t.Errorf("import step identified table %q, want none", table)
	}
	if _, table, _ := extractCorruptedRelation(errors.New("drop temp _clear_way_ids: error")); table != "" {
		t.Errorf("drop temp error should not match table, got %q", table)
	}
}

func TestImportRegionFromStaging_HandlesDuplicateStagingIDsAndMultiRegionMerge(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	const schemaA = "staging_test_reg_a"
	const schemaB = "staging_test_reg_b"

	createStagingSchema := func(schema string) {
		t.Helper()
		stmts := []string{
			"CREATE SCHEMA " + schema,
			`CREATE TABLE ` + schema + `.osm_pois (
				id BIGINT NOT NULL,
				osm_id BIGINT NOT NULL,
				osm_type TEXT NOT NULL,
				name TEXT,
				category TEXT NOT NULL,
				type TEXT NOT NULL,
				subtype TEXT,
				ele REAL,
				tags JSONB,
				geom GEOMETRY(Geometry, 4326) NOT NULL
			)`,
			`CREATE TABLE ` + schema + `.osm_ways (
				way_id BIGINT NOT NULL,
				osm_id BIGINT NOT NULL,
				name TEXT,
				highway TEXT NOT NULL,
				geom GEOMETRY(LineString, 4326) NOT NULL
			)`,
			`CREATE TABLE ` + schema + `.osm_routes (
				relation_id BIGINT NOT NULL,
				osm_id BIGINT NOT NULL,
				name TEXT,
				route TEXT NOT NULL,
				geom GEOMETRY(MultiLineString, 4326) NOT NULL
			)`,
			`CREATE TABLE ` + schema + `.osm_route_way_members (
				route_osm_id BIGINT NOT NULL,
				way_osm_id BIGINT NOT NULL,
				role TEXT,
				source TEXT NOT NULL
			)`,
			`CREATE TABLE ` + schema + `.osm_forests (
				area_id BIGINT NOT NULL,
				osm_id BIGINT NOT NULL,
				name TEXT,
				landuse TEXT,
				geom GEOMETRY(Geometry, 4326) NOT NULL
			)`,
			`CREATE TABLE ` + schema + `.osm_waters (
				area_id BIGINT NOT NULL,
				osm_id BIGINT NOT NULL,
				name TEXT,
				water TEXT,
				geom GEOMETRY(Geometry, 4326) NOT NULL
			)`,
			`CREATE TABLE ` + schema + `.osm_lifts (
				way_id BIGINT NOT NULL,
				osm_id BIGINT NOT NULL,
				name TEXT,
				aerialway TEXT,
				geom GEOMETRY(LineString, 4326) NOT NULL
			)`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				t.Fatalf("setup %s (%s): %v", schema, stmt, err)
			}
		}
	}

	createStagingSchema(schemaA)
	createStagingSchema(schemaB)

	// Region A:
	// - Two osm_pois rows with the SAME staging.id (node/way ID collision or multi-category POI).
	// - Two osm_ways rows with the SAME osm_id (highway + ferry overlap).
	// - Route + route_way_members including role column and duplicate member tuples.
	// - Polygon geometries in osm_forests and osm_waters, plus a border osm_lift.
	for _, stmt := range []string{
		`INSERT INTO ` + schemaA + `.osm_pois (id, osm_id, osm_type, name, category, type, geom) VALUES
			(424242, 424242, 'N', 'Summit A', 'summit', 'peak', ST_SetSRID(ST_MakePoint(7.5, 46.5), 4326)),
			(424242, 424242, 'N', 'Viewpoint A', 'viewpoint', 'viewpoint', ST_SetSRID(ST_MakePoint(7.5, 46.5), 4326))`,
		`INSERT INTO ` + schemaA + `.osm_ways (way_id, osm_id, name, highway, geom) VALUES
			(555001, 555001, 'Border Path Old', 'path', ST_GeomFromText('LINESTRING(7.5 46.5, 7.6 46.6)', 4326)),
			(555001, 555001, 'Border Path Latest', 'ferry', ST_GeomFromText('LINESTRING(7.5 46.5, 7.6 46.6)', 4326)),
			(555002, 555002, 'Exclusive A', 'track', ST_GeomFromText('LINESTRING(7.4 46.4, 7.5 46.5)', 4326))`,
		`INSERT INTO ` + schemaA + `.osm_routes (relation_id, osm_id, name, route, geom) VALUES
			(999001, 999001, 'Border Trail', 'hiking', ST_GeomFromText('MULTILINESTRING((7.5 46.5, 7.6 46.6))', 4326))`,
		`INSERT INTO ` + schemaA + `.osm_route_way_members (route_osm_id, way_osm_id, role, source) VALUES
			(999001, 555001, 'forward', 'relation'),
			(999001, 555001, 'forward', 'relation'),
			(999001, 555001, 'backward', 'relation')`,
		`INSERT INTO ` + schemaA + `.osm_forests (area_id, osm_id, name, landuse, geom) VALUES
			(666001, 666001, 'Border Forest', 'forest', ST_GeomFromText('POLYGON((7.5 46.5, 7.6 46.5, 7.6 46.6, 7.5 46.6, 7.5 46.5))', 4326))`,
		`INSERT INTO ` + schemaA + `.osm_waters (area_id, osm_id, name, water, geom) VALUES
			(777001, 777001, 'Border Lake', 'lake', ST_GeomFromText('POLYGON((7.5 46.5, 7.55 46.5, 7.55 46.55, 7.5 46.55, 7.5 46.5))', 4326))`,
		`INSERT INTO ` + schemaA + `.osm_lifts (way_id, osm_id, name, aerialway, geom) VALUES
			(888001, 888001, 'Border Lift', 'gondola', ST_GeomFromText('LINESTRING(7.5 46.5, 7.52 46.52)', 4326))`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed region A: %v", err)
		}
	}

	// Region B shares the same staging.id and osm_id border features.
	for _, stmt := range []string{
		`INSERT INTO ` + schemaB + `.osm_pois (id, osm_id, osm_type, name, category, type, geom) VALUES
			(424242, 424242, 'N', 'Summit A Border', 'summit', 'peak', ST_SetSRID(ST_MakePoint(7.5, 46.5), 4326))`,
		`INSERT INTO ` + schemaB + `.osm_ways (way_id, osm_id, name, highway, geom) VALUES
			(555001, 555001, 'Border Path From B', 'path', ST_GeomFromText('LINESTRING(7.5 46.5, 7.6 46.6)', 4326))`,
		`INSERT INTO ` + schemaB + `.osm_routes (relation_id, osm_id, name, route, geom) VALUES
			(999001, 999001, 'Border Trail', 'hiking', ST_GeomFromText('MULTILINESTRING((7.5 46.5, 7.6 46.6))', 4326))`,
		`INSERT INTO ` + schemaB + `.osm_route_way_members (route_osm_id, way_osm_id, role, source) VALUES
			(999001, 555001, 'forward', 'relation')`,
		`INSERT INTO ` + schemaB + `.osm_forests (area_id, osm_id, name, landuse, geom) VALUES
			(666001, 666001, 'Border Forest', 'forest', ST_GeomFromText('POLYGON((7.5 46.5, 7.6 46.5, 7.6 46.6, 7.5 46.6, 7.5 46.5))', 4326))`,
		`INSERT INTO ` + schemaB + `.osm_waters (area_id, osm_id, name, water, geom) VALUES
			(777001, 777001, 'Border Lake', 'lake', ST_GeomFromText('POLYGON((7.5 46.5, 7.55 46.5, 7.55 46.55, 7.5 46.55, 7.5 46.5))', 4326))`,
		`INSERT INTO ` + schemaB + `.osm_lifts (way_id, osm_id, name, aerialway, geom) VALUES
			(888001, 888001, 'Border Lift', 'gondola', ST_GeomFromText('LINESTRING(7.5 46.5, 7.52 46.52)', 4326))`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed region B: %v", err)
		}
	}

	if err := importRegionFromStaging(ctx, tx, schemaA, "test_reg_a"); err != nil {
		t.Fatalf("importRegionFromStaging(reg_a) failed: %v", err)
	}

	// Verify last intra-staging duplicate row won for osm_ways 555001.
	var wayNameA string
	if err := tx.QueryRow(ctx, `SELECT name FROM public.osm_ways WHERE osm_id = 555001`).Scan(&wayNameA); err != nil {
		t.Fatalf("query way 555001 after A: %v", err)
	}
	if wayNameA != "Border Path Latest" {
		t.Errorf("way 555001 name after A = %q, want %q", wayNameA, "Border Path Latest")
	}

	// Verify osm_route_way_members preserved distinct roles from region A (2 rows: forward & backward).
	var rwmCountA int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.osm_route_way_members WHERE route_osm_id = 999001`).Scan(&rwmCountA); err != nil {
		t.Fatalf("count route_way_members after A: %v", err)
	}
	if rwmCountA != 2 {
		t.Fatalf("osm_route_way_members count after A = %d, want 2", rwmCountA)
	}

	if err := importRegionFromStaging(ctx, tx, schemaB, "test_reg_b"); err != nil {
		t.Fatalf("importRegionFromStaging(reg_b) failed: %v", err)
	}

	// Verify region B updated shared border way 555001 cleanly.
	var wayNameB string
	if err := tx.QueryRow(ctx, `SELECT name FROM public.osm_ways WHERE osm_id = 555001`).Scan(&wayNameB); err != nil {
		t.Fatalf("query way 555001 after B: %v", err)
	}
	if wayNameB != "Border Path From B" {
		t.Errorf("way 555001 name after B = %q, want %q", wayNameB, "Border Path From B")
	}

	// Verify C2-DELETE replaced region A's memberships for route 999001 with B's single forward row.
	var rwmRoleB string
	if err := tx.QueryRow(ctx, `SELECT role FROM public.osm_route_way_members WHERE route_osm_id = 999001`).Scan(&rwmRoleB); err != nil {
		t.Fatalf("query route_way_members role after B: %v", err)
	}
	if rwmRoleB != "forward" {
		t.Errorf("route_way_members role after B = %q, want forward", rwmRoleB)
	}

	var poiCount int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.osm_pois WHERE source_region IN ('test_reg_a', 'test_reg_b')`).Scan(&poiCount); err != nil {
		t.Fatalf("count osm_pois: %v", err)
	}
	if poiCount != 3 {
		t.Fatalf("osm_pois count = %d, want 3", poiCount)
	}

	// Clearing reg_a removes exclusive way 555002 and reg_a source_region rows,
	// while keeping shared border way 555001 owned by reg_b.
	if err := clearRegionData(ctx, tx, "test_reg_a"); err != nil {
		t.Fatalf("clearRegionData(reg_a) failed: %v", err)
	}

	var remainingWays int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.osm_ways WHERE osm_id IN (555001, 555002)`).Scan(&remainingWays); err != nil {
		t.Fatalf("count remaining ways: %v", err)
	}
	if remainingWays != 1 {
		t.Fatalf("remaining osm_ways = %d, want 1 (shared border way 555001)", remainingWays)
	}
}

// TestImportRegionFromStaging_StoresWaysInSpatialOrder imports ways whose
// osm_id jumps between two distant places. Each place must end up contiguous
// on disk, also when a way occurs twice in staging.
func TestImportRegionFromStaging_StoresWaysInSpatialOrder(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	const schema = "staging_test_order"
	for _, stmt := range []string{
		"CREATE SCHEMA " + schema,
		`CREATE TABLE ` + schema + `.osm_ways (
			way_id BIGINT NOT NULL,
			osm_id BIGINT NOT NULL,
			name TEXT,
			highway TEXT NOT NULL,
			geom GEOMETRY(LineString, 4326) NOT NULL
		)`,
		`INSERT INTO ` + schema + `.osm_ways (way_id, osm_id, name, highway, geom)
			SELECT 777000 + i, 777000 + i, 'way', 'path',
			       ST_SetSRID(ST_MakeLine(ST_MakePoint(x, y), ST_MakePoint(x + 0.0001, y + 0.0001)), 4326)
			FROM generate_series(1, 200) i,
			     LATERAL (SELECT CASE i % 2 WHEN 0 THEN 10 ELSE 20 END + i * 0.0001 AS x,
			                     CASE i % 2 WHEN 0 THEN 40 ELSE 50 END + i * 0.0001 AS y) p`,
		`INSERT INTO ` + schema + `.osm_ways (way_id, osm_id, name, highway, geom)
			SELECT way_id, osm_id, 'latest', highway, geom FROM ` + schema + `.osm_ways WHERE osm_id = 777100`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}

	if err := importRegionFromStaging(ctx, tx, schema, "test_order"); err != nil {
		t.Fatalf("importRegionFromStaging failed: %v", err)
	}

	var ways, placeChanges int
	var name string
	if err := tx.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE west <> previous),
		       max(name) FILTER (WHERE osm_id = 777100)
		FROM (
			SELECT osm_id, name, west, lag(west) OVER (ORDER BY ctid) AS previous
			FROM (
				SELECT ctid, osm_id, name, ST_XMin(geom) < 15 AS west
				FROM public.osm_ways WHERE osm_id BETWEEN 777001 AND 777200
			) stored
		) ordered`).Scan(&ways, &placeChanges, &name); err != nil {
		t.Fatalf("read physical order: %v", err)
	}
	if ways != 200 || name != "latest" {
		t.Errorf("stored %d ways, duplicate way named %q; want 200 ways and the latest duplicate", ways, name)
	}
	// Rows can start in a partly filled page and continue in an earlier one.
	if placeChanges > 4 {
		t.Errorf("place changes in physical order = %d, want a few; the staging order has 199", placeChanges)
	}
}

func TestImportRegionFromStaging_ReturnsOriginalErrorImmediately(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	const schemaBad = "staging_test_bad"
	for _, stmt := range []string{
		"CREATE SCHEMA " + schemaBad,
		`CREATE TABLE ` + schemaBad + `.osm_pois (
			id BIGINT NOT NULL,
			osm_id BIGINT NOT NULL,
			osm_type TEXT NOT NULL,
			name TEXT,
			category TEXT,
			type TEXT NOT NULL,
			geom GEOMETRY(Geometry, 4326) NOT NULL
		)`,
		`CREATE TABLE ` + schemaBad + `.osm_forests (
			area_id BIGINT NOT NULL,
			osm_id BIGINT NOT NULL,
			name TEXT,
			geom GEOMETRY(Geometry, 4326) NOT NULL
		)`,
		// Violates NOT NULL on public.osm_pois.category (SQLSTATE 23502).
		`INSERT INTO ` + schemaBad + `.osm_pois (id, osm_id, osm_type, name, category, type, geom) VALUES
			(1, 1, 'N', 'Broken POI', NULL, 'peak', ST_SetSRID(ST_MakePoint(7.5, 46.5), 4326))`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("setup bad staging: %v", err)
		}
	}

	err = importRegionFromStaging(ctx, tx, schemaBad, "test_bad")
	if err == nil {
		t.Fatal("expected importRegionFromStaging to return an error, got nil")
	}
	if !strings.Contains(err.Error(), "import osm_pois:") {
		t.Errorf("error = %q, want prefix containing %q", err.Error(), "import osm_pois:")
	}
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatalf("expected wrapped *pgconn.PgError, got %T (%v)", err, err)
	}
	if pgErr.Code != "23502" {
		t.Errorf("SQLSTATE = %q, want 23502 (not 25P02 cascade)", pgErr.Code)
	}
}

// TestIdentifyCorruptedRelation_ResolvesDataFiles resolves the data file a
// corruption error names to its schema and table: a staging table is never
// taken for the public table of the same name, and an index stands for its
// table.
func TestIdentifyCorruptedRelation_ResolvesDataFiles(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	schema := fmt.Sprintf("staging_corrupt_test_%d", time.Now().UnixNano())
	for _, stmt := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".osm_ways (osm_id bigint)",
		"CREATE INDEX osm_ways_osm_id_test_idx ON " + schema + ".osm_ways (osm_id)",
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })

	for _, rel := range []string{schema + ".osm_ways", schema + ".osm_ways_osm_id_test_idx"} {
		var path string
		if err := pool.QueryRow(ctx, "SELECT pg_relation_filepath($1::regclass)", rel).Scan(&path); err != nil {
			t.Fatal(err)
		}
		err := fmt.Errorf("import osm_ways: %w", &pgconn.PgError{Code: "XX001",
			Message: "invalid page in block 3 of relation " + path})
		gotSchema, gotTable := identifyCorruptedRelation(ctx, pool, err)
		if gotSchema != schema || gotTable != "osm_ways" {
			t.Errorf("%s (%s): identified %q.%q, want %s.osm_ways", rel, path, gotSchema, gotTable, schema)
		}
	}
}
