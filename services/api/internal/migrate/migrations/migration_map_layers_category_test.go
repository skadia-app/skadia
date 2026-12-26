package migrations_test

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_MapLayersCategory_ShippedMapsAndRoundTrip checks that the maps
// shipped with Skadia get a category, all others the last one, and that only
// known ones can be stored.
func TestMigration_MapLayersCategory_ShippedMapsAndRoundTrip(t *testing.T) {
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
	category := func(table, name string) (got string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT category FROM `+table+` WHERE name = $1`, name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	down, up := readMigrationSQL(t, "*_map_layers_category.down.sql"), readMigrationSQL(t, "*_map_layers_category.up.sql")

	exec(`DELETE FROM map_layers`)
	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template, is_system) VALUES
			('synthetic-own', 'base', 'synthetic-own', 'raster_tiles', 'https://maps.example.com/{z}/{x}/{y}.png', false)`)
	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template, is_system)
		SELECT key, 'base', key, 'raster_tiles', 'https://maps.example.com/{z}/{x}/{y}.png', true
		FROM unnest(ARRAY['osm', 'topo', 'cyclosm', 'satellite', 'dark', 'offline']) AS key`)
	exec(`
		WITH u AS (
			INSERT INTO users (username, email, registration_source)
			SELECT name, name || '@example.com', 'test' FROM (SELECT 'map-category-' || gen_random_uuid()::text AS name) n
			RETURNING id
		)
		INSERT INTO user_map_layers (user_id, role, name, source_kind, url_template)
		SELECT id, 'overlay', 'Synthetic category', 'raster_tiles', 'https://maps.example.com/{z}/{x}/{y}.png' FROM u`)

	exec(down)
	exec(down)
	for _, table := range []string{"map_layers", "user_map_layers"} {
		if columnExists(t, tx, table, "category") {
			t.Errorf("%s keeps its category", table)
		}
	}
	exec(up)
	exec(`UPDATE map_layers SET category = 'routes' WHERE key = 'osm'`)
	exec(up)
	for name, want := range map[string]string{
		"osm": "routes", "topo": "topographic", "cyclosm": "topographic", "satellite": "aerial",
		"dark": "topographic", "offline": "topographic", "synthetic-own": "other",
	} {
		if got := category("map_layers", name); got != want {
			t.Errorf("%s: category %q, want %q", name, got, want)
		}
	}
	if got := category("user_map_layers", "Synthetic category"); got != "other" {
		t.Errorf("own layer: category %q", got)
	}

	for _, table := range []string{"map_layers", "user_map_layers"} {
		for _, value := range []string{"topographic", "aerial", "relief", "nature", "hazards", "weather", "routes", "other"} {
			exec(`UPDATE ` + table + ` SET category = '` + value + `'`)
		}
		for _, value := range []string{"'Weather'", "''", "NULL"} {
			sub, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sub.Exec(ctx, `UPDATE `+table+` SET category = `+value); err == nil {
				t.Errorf("%s accepts the category %s", table, value)
			}
			_ = sub.Rollback(ctx)
		}
	}
}
