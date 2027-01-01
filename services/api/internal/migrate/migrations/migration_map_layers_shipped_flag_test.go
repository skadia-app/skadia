package migrations_test

import (
	"context"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_MapLayersShippedFlag_RoundTrip checks that only the maps Skadia
// ships keep is_system, and that the migration can be undone and applied again.
func TestMigration_MapLayersShippedFlag_RoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	flags := func() map[string]bool {
		t.Helper()
		rows, err := tx.Query(ctx, `SELECT key, is_system FROM map_layers`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		var key string
		var shipped bool
		if _, err := pgx.ForEachRow(rows, []any{&key, &shipped}, func() error {
			got[key] = shipped
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	down, up := readMigrationSQL(t, "*_map_layers_shipped_flag.down.sql"), readMigrationSQL(t, "*_map_layers_shipped_flag.up.sql")

	// Later migrations are undone first.
	exec(readMigrationSQL(t, "*_map_layers_radar.down.sql"))
	exec(readMigrationSQL(t, "*_map_layers_weather.down.sql"))
	exec(`DELETE FROM map_layers WHERE NOT is_system OR key = 'local'`)
	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template, style_url, is_system) VALUES
			('local', 'base', 'Synthetic', 'vector_style', NULL, '/api/v1/tiles/style.json', true),
			('synthetic-base', 'base', 'Synthetic', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', NULL, true),
			('osm-2', 'overlay', 'Synthetic', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', NULL, true)`)
	shipped := map[string]bool{
		"osm": true, "topo": true, "cyclosm": true, "satellite": true, "dark": true, "offline": true, "local": true,
		"synthetic-base": false, "osm-2": false,
	}

	exec(up)
	if got := flags(); !maps.Equal(got, shipped) {
		t.Errorf("after up: got %v, want %v", got, shipped)
	}
	exec(down)
	for key, isSystem := range flags() {
		if !isSystem {
			t.Errorf("after down: %s lost the flag it had before", key)
		}
	}
	exec(up)
	exec(up)
	if got := flags(); !maps.Equal(got, shipped) {
		t.Errorf("after the second up: got %v, want %v", got, shipped)
	}

	// Somebody replaced the address that was shipped: the map is their own.
	exec(down)
	exec(`UPDATE map_layers SET style_url = 'https://example.com/style.json' WHERE key = 'local'`)
	exec(up)
	if flags()["local"] {
		t.Error("a 'local' map with another address counts as shipped")
	}
}
