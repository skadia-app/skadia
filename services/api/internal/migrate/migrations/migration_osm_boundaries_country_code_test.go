package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func osmBoundariesCountryCodeUpSQL(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob("*_osm_boundaries_country_code.up.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("expected 1 up migration file, got %v (err=%v)", files, err)
	}
	sql, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read up sql: %v", err)
	}
	return string(sql)
}

type osmBoundariesCountryCodeQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func osmBoundariesHasCountryCode(t *testing.T, ctx context.Context, q osmBoundariesCountryCodeQuerier) bool {
	t.Helper()
	var exists bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'osm_boundaries'
			  AND column_name = 'country_code' AND data_type = 'text'
		)`).Scan(&exists); err != nil {
		t.Fatalf("query country_code column: %v", err)
	}
	return exists
}

func TestMigration_OsmBoundariesCountryCode_RestoresDroppedColumn(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	upSQL := osmBoundariesCountryCodeUpSQL(t)

	if !osmBoundariesHasCountryCode(t, ctx, pool) {
		t.Fatal("osm_boundaries.country_code missing after migrations")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	// Simulate a table recreated by an import schema without the column.
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN country_code`); err != nil {
		t.Fatalf("drop country_code: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}
	if !osmBoundariesHasCountryCode(t, ctx, tx) {
		t.Fatal("up.sql did not restore osm_boundaries.country_code")
	}
	// Idempotent when the column already exists.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("re-applying up.sql failed: %v", err)
	}
}

func TestMigration_OsmBoundariesCountryCode_ToleratesMissingTable(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	upSQL := osmBoundariesCountryCodeUpSQL(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	// Installations without imported OSM data may lack the table entirely.
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries RENAME TO osm_boundaries_moved_for_test`); err != nil {
		t.Fatalf("rename osm_boundaries: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed without osm_boundaries: %v", err)
	}
}
