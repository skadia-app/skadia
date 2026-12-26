package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// countryIndexTestLockKey serializes the tests of the osm, database,
// handler and migrations packages that touch the country boundary tables;
// their packages may run in parallel against one test database. Test-only
// key.
const countryIndexTestLockKey int64 = 0x7465737463696478

// lockCountryIndexTests holds the test lock and the index build lock (so no
// refresh writes the index tables meanwhile) on a dedicated connection until
// the test ends. Take it before beginning the test's transaction.
func lockCountryIndexTests(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	keys := []int64{countryIndexTestLockKey, osm.CountryBoundaryIndexLockKey}
	for _, key := range keys {
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
			conn.Release()
			t.Fatalf("lock %x: %v", key, err)
		}
	}
	t.Cleanup(func() {
		for _, key := range keys {
			_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, key)
		}
		conn.Release()
	})
}

func osmCountryBoundaryIndexSQL(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("*_osm_country_boundary_index." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("expected 1 %s migration file, got %v (err=%v)", direction, files, err)
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read %s sql: %v", direction, err)
	}
	return string(sql)
}

var osmCountryBoundaryIndexRelations = []string{
	"public.osm_country_boundary_sources",
	"public.osm_country_boundary_edges",
	"public.osm_country_boundary_cells",
	"public.osm_country_boundary_sources_row_key",
	"public.idx_osm_country_boundary_edges_geom",
	"public.idx_osm_country_boundary_edges_boundary",
	"public.idx_osm_country_boundary_cells_geom",
	"public.idx_osm_country_boundary_cells_boundary",
}

func osmCountryBoundaryIndexPresent(t *testing.T, ctx context.Context, tx pgx.Tx) map[string]bool {
	t.Helper()
	present := make(map[string]bool, len(osmCountryBoundaryIndexRelations))
	for _, rel := range osmCountryBoundaryIndexRelations {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, rel).Scan(&ok); err != nil {
			t.Fatalf("to_regclass(%s): %v", rel, err)
		}
		present[rel] = ok
	}
	return present
}

func TestMigration_OsmCountryBoundaryIndex_UpDownRoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	upSQL := osmCountryBoundaryIndexSQL(t, "up")
	downSQL := osmCountryBoundaryIndexSQL(t, "down")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE public.osm_boundaries, public.osm_country_boundary_sources, public.osm_country_boundary_edges,
		public.osm_country_boundary_cells IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock boundary tables: %v", err)
	}

	for rel, ok := range osmCountryBoundaryIndexPresent(t, ctx, tx) {
		if !ok {
			t.Errorf("%s missing after migrations", rel)
		}
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	for rel, ok := range osmCountryBoundaryIndexPresent(t, ctx, tx) {
		if ok {
			t.Errorf("%s still present after down.sql", rel)
		}
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql after down.sql failed: %v", err)
	}
	for rel, ok := range osmCountryBoundaryIndexPresent(t, ctx, tx) {
		if !ok {
			t.Errorf("%s missing after re-applying up.sql", rel)
		}
	}
	// Idempotent when everything exists.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-applying up.sql failed: %v", err)
	}

	// One index row per row version.
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.osm_country_boundary_sources (cluster_id, row_file, row_ctid, row_xmin, osm_id) VALUES (1, 16384, '(0,1)', 4000000000, 990000001)`); err != nil {
		t.Fatalf("insert source row: %v", err)
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT duplicate_row`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.osm_country_boundary_sources (cluster_id, row_file, row_ctid, row_xmin, osm_id) VALUES (1, 16384, '(0,1)', 4000000000, 990000002)`); err == nil {
		t.Fatal("a second index row for the same row version was accepted")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT duplicate_row`); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}

	// Edges and cells go with their source row.
	var boundaryID int64
	if err := tx.QueryRow(ctx, `SELECT boundary_id FROM public.osm_country_boundary_sources WHERE osm_id = 990000001`).Scan(&boundaryID); err != nil {
		t.Fatalf("load source row: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.osm_country_boundary_edges (boundary_id, geom)
		VALUES ($1, ST_GeomFromText('LINESTRING(0 0, 1 0)', 4326))`, boundaryID); err != nil {
		t.Fatalf("insert edge: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.osm_country_boundary_cells (boundary_id, inside, geom)
		VALUES ($1, true, ST_MakeEnvelope(0, 0, 1, 1, 4326))`, boundaryID); err != nil {
		t.Fatalf("insert cell: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM public.osm_country_boundary_sources WHERE boundary_id = $1`, boundaryID); err != nil {
		t.Fatalf("delete source row: %v", err)
	}
	var left int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM public.osm_country_boundary_edges WHERE boundary_id = $1)
		     + (SELECT count(*) FROM public.osm_country_boundary_cells WHERE boundary_id = $1)`, boundaryID).Scan(&left); err != nil {
		t.Fatalf("count edges and cells: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d edges and cells left after deleting their source row", left)
	}
}

// The migration only creates its own tables; it neither reads nor locks
// osm_boundaries, which installations without imported OSM data lack.
func TestMigration_OsmCountryBoundaryIndex_ToleratesMissingBoundaryTable(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	upSQL := osmCountryBoundaryIndexSQL(t, "up")
	downSQL := osmCountryBoundaryIndexSQL(t, "down")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE public.osm_boundaries, public.osm_country_boundary_sources, public.osm_country_boundary_edges,
		public.osm_country_boundary_cells IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock boundary tables: %v", err)
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	// Installations without imported OSM data may lack the table entirely.
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries RENAME TO osm_boundaries_moved_for_test`); err != nil {
		t.Fatalf("rename osm_boundaries: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed without osm_boundaries: %v", err)
	}
	for rel, ok := range osmCountryBoundaryIndexPresent(t, ctx, tx) {
		if !ok {
			t.Errorf("%s missing after up.sql without osm_boundaries", rel)
		}
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed without osm_boundaries: %v", err)
	}
}
