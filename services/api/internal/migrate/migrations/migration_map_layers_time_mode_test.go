package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_MapLayersTimeMode_ConstraintsAndRoundTrip checks that only overlays
// the browser loads can have a time, and that undoing the migration leaves
// addresses an older version can use.
func TestMigration_MapLayersTimeMode_ConstraintsAndRoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	down, up := readMigrationSQL(t, "*_map_layers_time_mode.down.sql"), readMigrationSQL(t, "*_map_layers_time_mode.up.sql")
	tables := []string{"map_layers", "user_map_layers"}

	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template)
		VALUES ('synthetic-time', 'overlay', 'Synthetic time', 'raster_tiles', 'https://maps.example.com/wms?BBOX={bbox-epsg-3857}')`)
	exec(`
		WITH u AS (
			INSERT INTO users (username, email, registration_source)
			SELECT name, name || '@example.com', 'test' FROM (SELECT 'map-time-' || gen_random_uuid()::text AS name) n
			RETURNING id
		)
		INSERT INTO user_map_layers (user_id, role, name, source_kind, url_template)
		SELECT id, 'overlay', 'Synthetic time', 'raster_tiles', 'https://maps.example.com/wms?BBOX={bbox-epsg-3857}' FROM u`)
	for stored, want := range map[string]string{
		"https://maps.example.com/wms?A=1&TIME={time}&BBOX={bbox-epsg-3857}": "https://maps.example.com/wms?A=1&BBOX={bbox-epsg-3857}",
		"https://maps.example.com/wms?time={time}&BBOX={bbox-epsg-3857}":     "https://maps.example.com/wms?BBOX={bbox-epsg-3857}",
		"https://maps.example.com/wms?BBOX={bbox-epsg-3857}&TIME={time}":     "https://maps.example.com/wms?BBOX={bbox-epsg-3857}",
	} {
		for _, table := range tables {
			exec(`UPDATE `+table+` SET url_template = $1, time_mode = 'wms' WHERE name = 'Synthetic time'`, stored)
		}
		exec(down)
		exec(down)
		for _, table := range tables {
			var address string
			if err := tx.QueryRow(ctx, `SELECT url_template FROM `+table+` WHERE name = 'Synthetic time'`).Scan(&address); err != nil {
				t.Fatal(err)
			}
			if address != want || columnExists(t, tx, table, "time_mode") {
				t.Errorf("%s after down: %s", table, address)
			}
		}
		exec(up)
		exec(up)
	}

	for _, table := range tables {
		for change, allowed := range map[string]bool{
			`time_mode = 'wms'`:                               true,
			`time_mode = 'range'`:                             false,
			`time_mode = NULL`:                                false,
			`time_mode = 'wms', role = 'base'`:                false,
			`time_mode = 'wms', proxy_through_backend = true`: false,
			`time_mode = 'wms', source_kind = 'vector_style', url_template = NULL, style_url = 'https://maps.example.com/s.json'`: false,
			`role = 'base', proxy_through_backend = true`: true,
		} {
			sub, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			tag, err := sub.Exec(ctx, `UPDATE `+table+` SET `+change+` WHERE name = 'Synthetic time'`)
			if (err == nil) != allowed || err == nil && tag.RowsAffected() != 1 {
				t.Errorf("%s: %s: %v", table, change, err)
			}
			if err := sub.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
				t.Fatal(err)
			}
		}
	}
}
