package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_OsmTablesStagingParity_AllowsMixedGeomsAndMultiRegionOsmIDs(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()

	// 1. Verify osm_boundaries, osm_forests, osm_waters, osm_waterways, osm_lifts
	// have no PK/UNIQUE constraint or standalone UNIQUE index solely on osm_id,
	// and keep valid non-unique indexes on osm_id.
	for _, tbl := range []string{"osm_boundaries", "osm_forests", "osm_waters", "osm_waterways", "osm_lifts"} {
		var uniqueCount int
		err := pool.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_constraint c
			JOIN pg_class cl ON cl.oid = c.conrelid
			JOIN pg_namespace n ON n.oid = cl.relnamespace
			WHERE n.nspname = 'public'
			  AND cl.relname = $1
			  AND c.contype IN ('p', 'u')
			  AND array_length(c.conkey, 1) = 1
			  AND EXISTS (
			      SELECT 1 FROM pg_attribute a
			      WHERE a.attrelid = c.conrelid AND a.attnum = c.conkey[1] AND a.attname = 'osm_id'
			  )
		`, tbl).Scan(&uniqueCount)
		if err != nil {
			t.Fatalf("query constraints on %s: %v", tbl, err)
		}
		if uniqueCount != 0 {
			t.Errorf("%s still has %d PK/UNIQUE constraint(s) on osm_id", tbl, uniqueCount)
		}

		var idxCount int
		err = pool.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_index i
			JOIN pg_class cl ON cl.oid = i.indrelid
			JOIN pg_namespace n ON n.oid = cl.relnamespace
			WHERE n.nspname = 'public'
			  AND cl.relname = $1
			  AND NOT i.indisunique
			  AND i.indisvalid
			  AND i.indnatts = 1
			  AND EXISTS (
			      SELECT 1 FROM pg_attribute a
			      WHERE a.attrelid = cl.oid AND a.attnum = i.indkey[0] AND a.attname = 'osm_id'
			  )
		`, tbl).Scan(&idxCount)
		if err != nil {
			t.Fatalf("query indexes on %s: %v", tbl, err)
		}
		if idxCount == 0 {
			t.Errorf("%s has no valid non-unique index on osm_id", tbl)
		}
	}

	// Verify osm_route_members has no PK and has a non-unique route_osm_id index.
	var rwmPKCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_constraint c
		JOIN pg_class cl ON cl.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = cl.relnamespace
		WHERE n.nspname = 'public' AND cl.relname = 'osm_route_members' AND c.contype = 'p'
	`).Scan(&rwmPKCount); err != nil {
		t.Fatalf("query osm_route_members PK: %v", err)
	}
	if rwmPKCount != 0 {
		t.Errorf("osm_route_members still has %d PK constraint(s)", rwmPKCount)
	}
	var rwmIdxCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_index i
		JOIN pg_class cl ON cl.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = cl.relnamespace
		WHERE n.nspname = 'public'
		  AND cl.relname = 'osm_route_members'
		  AND NOT i.indisunique
		  AND i.indisvalid
		  AND i.indnatts = 1
		  AND EXISTS (
		      SELECT 1 FROM pg_attribute a
		      WHERE a.attrelid = cl.oid AND a.attnum = i.indkey[0] AND a.attname = 'route_osm_id'
		  )
	`).Scan(&rwmIdxCount); err != nil {
		t.Fatalf("query osm_route_members index: %v", err)
	}
	if rwmIdxCount == 0 {
		t.Errorf("osm_route_members has no valid non-unique index on route_osm_id")
	}

	// 2. Verify area tables accept mixed geometries via search_path-independent PostGIS typmod helpers.
	for _, tbl := range []string{"osm_boundaries", "osm_forests", "osm_waters", "osm_glaciers", "osm_wetlands"} {
		var typ string
		var srid int
		err := pool.QueryRow(ctx, `
			SELECT postgis_typmod_type(a.atttypmod), postgis_typmod_srid(a.atttypmod)
			FROM pg_class cl
			JOIN pg_namespace n ON n.oid = cl.relnamespace
			JOIN pg_attribute a ON a.attrelid = cl.oid AND a.attname = 'geom' AND NOT a.attisdropped
			WHERE n.nspname = 'public' AND cl.relkind IN ('r', 'p') AND cl.relname = $1
		`, tbl).Scan(&typ, &srid)
		if err != nil {
			t.Fatalf("query geom typmod on %s: %v", tbl, err)
		}
		if typ != "Geometry" || srid != 4326 {
			t.Errorf("%s.geom = (%q, %d), want (Geometry, 4326)", tbl, typ, srid)
		}
	}

	// 3. Verify missing Lua columns were added.
	for _, tc := range []struct {
		table string
		col   string
	}{
		{"osm_forests", "landuse"},
		{"osm_waters", "water"},
	} {
		var dataType string
		err := pool.QueryRow(ctx, `
			SELECT data_type
			FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
		`, tc.table, tc.col).Scan(&dataType)
		if err != nil {
			t.Fatalf("query column %s.%s: %v", tc.table, tc.col, err)
		}
		if !strings.EqualFold(dataType, "text") {
			t.Errorf("%s.%s data_type = %q, want text", tc.table, tc.col, dataType)
		}
	}

	// 4. Smoke-test Polygon + MultiPolygon + GeometryCollection + multi-region duplicate osm_ids
	// and verify down.sql -> up.sql round-trip inside a rolled-back transaction.
	downFiles, err := filepath.Glob("*_osm_tables_staging_parity.down.sql")
	if err != nil || len(downFiles) != 1 {
		t.Fatalf("expected 1 down migration file, got %v (err=%v)", downFiles, err)
	}
	upFiles, err := filepath.Glob("*_osm_tables_staging_parity.up.sql")
	if err != nil || len(upFiles) != 1 {
		t.Fatalf("expected 1 up migration file, got %v (err=%v)", upFiles, err)
	}
	downSQL, err := os.ReadFile(downFiles[0])
	if err != nil {
		t.Fatalf("read down sql: %v", err)
	}
	upSQL, err := os.ReadFile(upFiles[0])
	if err != nil {
		t.Fatalf("read up sql: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)
	// Replay the historical migration against its own table layout.
	if _, err := tx.Exec(ctx, "ALTER TABLE osm_route_members RENAME TO osm_route_way_members; ALTER TABLE osm_route_way_members DROP COLUMN source_region"); err != nil {
		t.Fatal(err)
	}

	poly := "POLYGON((7.0 47.0, 7.1 47.0, 7.1 47.1, 7.0 47.1, 7.0 47.0))"
	mpoly := "MULTIPOLYGON(((7.2 47.2, 7.3 47.2, 7.3 47.3, 7.2 47.3, 7.2 47.2)))"
	gcoll := "GEOMETRYCOLLECTION(POLYGON((7.4 47.4, 7.5 47.4, 7.5 47.5, 7.4 47.5, 7.4 47.4)), LINESTRING(7.4 47.4, 7.5 47.5))"
	line := "LINESTRING(7.0 47.0, 7.1 47.1)"
	for _, stmt := range []string{
		`INSERT INTO osm_forests (osm_id, name, landuse, geom, source_region) VALUES (800001, 'Wood A', 'forest', ST_GeomFromText('` + poly + `', 4326), 'reg_a')`,
		`INSERT INTO osm_forests (osm_id, name, landuse, geom, source_region) VALUES (800001, 'Wood A', 'forest', ST_GeomFromText('` + gcoll + `', 4326), 'reg_b')`,
		`INSERT INTO osm_waters (osm_id, name, water, geom, source_region) VALUES (800002, 'Lake A', 'lake', ST_GeomFromText('` + poly + `', 4326), 'reg_a')`,
		`INSERT INTO osm_waters (osm_id, name, water, geom, source_region) VALUES (800002, 'Lake A', 'lake', ST_GeomFromText('` + mpoly + `', 4326), 'reg_b')`,
		`INSERT INTO osm_boundaries (osm_id, name, geom, source_region) VALUES (800003, 'Border A', ST_GeomFromText('` + poly + `', 4326), 'reg_a')`,
		`INSERT INTO osm_boundaries (osm_id, name, geom, source_region) VALUES (800003, 'Border A', ST_GeomFromText('` + gcoll + `', 4326), 'reg_b')`,
		`INSERT INTO osm_glaciers (osm_id, name, geom, source_region) VALUES (800004, 'Glacier A', ST_GeomFromText('` + poly + `', 4326), 'reg_a')`,
		`INSERT INTO osm_wetlands (osm_id, name, geom, source_region) VALUES (800005, 'Bog A', ST_GeomFromText('` + gcoll + `', 4326), 'reg_a')`,
		`INSERT INTO osm_waterways (osm_id, name, waterway, geom, source_region) VALUES (800006, 'Stream A', 'stream', ST_GeomFromText('` + line + `', 4326), 'reg_a')`,
		`INSERT INTO osm_waterways (osm_id, name, waterway, geom, source_region) VALUES (800006, 'Stream A', 'stream', ST_GeomFromText('` + line + `', 4326), 'reg_b')`,
		`INSERT INTO osm_lifts (osm_id, name, aerialway, geom, source_region) VALUES (800007, 'Lift A', 'gondola', ST_GeomFromText('` + line + `', 4326), 'reg_a')`,
		`INSERT INTO osm_lifts (osm_id, name, aerialway, geom, source_region) VALUES (800007, 'Lift A', 'gondola', ST_GeomFromText('` + line + `', 4326), 'reg_b')`,
		`INSERT INTO osm_route_way_members (route_osm_id, way_osm_id, role, source) VALUES (800008, 800009, 'forward', 'relation')`,
		`INSERT INTO osm_route_way_members (route_osm_id, way_osm_id, role, source) VALUES (800008, 800009, 'backward', 'proximity')`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("statement failed (%s): %v", stmt, err)
		}
	}

	// Execute down.sql -> up.sql -> up.sql (verifies rollback with GeometryCollection + duplicates, and up idempotency).
	if _, err := tx.Exec(ctx, string(downSQL)); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	if _, err := tx.Exec(ctx, string(upSQL)); err != nil {
		t.Fatalf("re-apply up.sql after down failed: %v", err)
	}
	if _, err := tx.Exec(ctx, string(upSQL)); err != nil {
		t.Fatalf("idempotent up.sql re-apply failed: %v", err)
	}
}
