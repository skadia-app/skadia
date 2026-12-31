package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_MapLayersProxy_ConstraintsAndRoundTrip checks that only raster
// maps can be loaded through the server, that maps stored before are corrected
// and that the migration can be undone and applied again.
func TestMigration_MapLayersProxy_ConstraintsAndRoundTrip(t *testing.T) {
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
	down, up := readMigrationSQL(t, "*_map_layers_proxy.down.sql"), readMigrationSQL(t, "*_map_layers_proxy.up.sql")

	// Later migrations are undone first. Maps with a choice of times cannot be loaded through the server.
	exec(readMigrationSQL(t, "*_map_layers_weather.down.sql"))
	exec(down)
	exec(down)
	if columnExists(t, tx, "user_map_layers", "proxy_through_backend") || !columnExists(t, tx, "map_layers", "proxy_through_backend") {
		t.Error("down must remove the column of user_map_layers and keep the older one of map_layers")
	}
	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template, style_url, proxy_through_backend) VALUES
			('synthetic-raster', 'base', 'Synthetic', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', NULL, true),
			('synthetic-vector', 'base', 'Synthetic', 'vector_style', NULL, 'https://tiles.example.com/style.json', true)`)
	exec(`
		WITH u AS (
			INSERT INTO users (username, email, registration_source)
			SELECT name, name || '@example.com', 'test' FROM (SELECT 'map-proxy-' || gen_random_uuid()::text AS name) n
			RETURNING id
		)
		INSERT INTO user_map_layers (user_id, name, source_kind, url_template, style_url)
		SELECT id, 'Synthetic ' || kind, kind, tpl, style FROM u, (VALUES
			('raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', NULL),
			('vector_style', NULL, 'https://tiles.example.com/style.json')) AS l (kind, tpl, style)`)
	exec(up)
	exec(up)

	for key, want := range map[string]bool{"synthetic-raster": true, "synthetic-vector": false} {
		var got bool
		if err := tx.QueryRow(ctx, `SELECT proxy_through_backend FROM map_layers WHERE key = $1`, key).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: proxy_through_backend = %v after up, want %v", key, got, want)
		}
	}
	for _, table := range []string{"map_layers", "user_map_layers"} {
		for kind, allowed := range map[string]bool{"raster_tiles": true, "vector_style": false} {
			err := pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
				tag, err := sub.Exec(ctx, `UPDATE `+table+` SET proxy_through_backend = true WHERE source_kind = $1`, kind)
				if err == nil && tag.RowsAffected() == 0 {
					t.Errorf("%s: no %s map to test with", table, kind)
				}
				return err
			})
			if err == nil != allowed {
				t.Errorf("%s: proxy for %s: %v", table, kind, err)
			}
		}
	}
}
