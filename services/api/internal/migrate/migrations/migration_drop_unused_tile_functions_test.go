package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

var unusedTileFunctions = []string{
	"peaks_mvt(integer,integer,integer,json)",
	"amenities_mvt(integer,integer,integer,json)",
}

func readDropUnusedTileFunctionsMigration(t *testing.T) (up, down string) {
	t.Helper()
	read := func(suffix string) string {
		matches, err := filepath.Glob("*_drop_unused_tile_functions." + suffix + ".sql")
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 *_drop_unused_tile_functions.%s.sql file, got %v (err %v)", suffix, matches, err)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("up"), read("down")
}

func TestMigration_DropUnusedTileFunctions_NotPublishedByTileServer(t *testing.T) {
	functions := readMartinFunctionSources(t)
	for _, name := range []string{"peaks_mvt", "amenities_mvt"} {
		for source, fn := range functions {
			if fn.Function == name {
				t.Errorf("tile source %q still publishes %s, which the migration drops", source, name)
			}
		}
	}
}

func TestMigration_DropUnusedTileFunctions_SQLStructure(t *testing.T) {
	up, down := readDropUnusedTileFunctionsMigration(t)
	for _, needle := range []string{
		"DROP FUNCTION IF EXISTS peaks_mvt(INTEGER, INTEGER, INTEGER, JSON);",
		"DROP FUNCTION IF EXISTS amenities_mvt(INTEGER, INTEGER, INTEGER, JSON);",
	} {
		if !strings.Contains(up, needle) {
			t.Errorf("up.sql missing %q", needle)
		}
	}
	for _, needle := range []string{
		"CREATE OR REPLACE FUNCTION peaks_mvt(",
		"CREATE OR REPLACE FUNCTION amenities_mvt(",
	} {
		if !strings.Contains(down, needle) {
			t.Errorf("down.sql missing %q", needle)
		}
	}
}

func TestMigration_DropUnusedTileFunctions_RoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	up, down := readDropUnusedTileFunctionsMigration(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	exists := func(fn string) bool {
		t.Helper()
		var reg *string
		if err := tx.QueryRow(ctx, `SELECT to_regprocedure($1)::text`, fn).Scan(&reg); err != nil {
			t.Fatalf("lookup %s: %v", fn, err)
		}
		return reg != nil
	}

	// Applying up.sql must be safe whether or not the functions exist.
	for range 2 {
		if _, err := tx.Exec(ctx, up); err != nil {
			t.Fatalf("exec up.sql: %v", err)
		}
	}
	for _, fn := range unusedTileFunctions {
		if exists(fn) {
			t.Errorf("%s still exists after up", fn)
		}
	}

	// down.sql recreates them, and up.sql removes them again.
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("exec down.sql: %v", err)
	}
	for _, fn := range unusedTileFunctions {
		if !exists(fn) {
			t.Errorf("%s missing after down", fn)
		}
	}
	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("exec up.sql after down: %v", err)
	}
	for _, fn := range unusedTileFunctions {
		if exists(fn) {
			t.Errorf("%s still exists after up roundtrip", fn)
		}
	}

	// The tile functions the tile server publishes are untouched.
	for _, name := range []string{"summits_mvt", "forests_mvt", "waters_mvt"} {
		if !exists(name + "(integer,integer,integer,json)") {
			t.Errorf("%s missing; the migration must not drop published tile functions", name)
		}
	}
}
