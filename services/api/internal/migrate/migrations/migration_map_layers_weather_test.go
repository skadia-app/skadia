package migrations_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestMigration_MapLayersWeather_KeepsOtherMaps checks what is shipped, that the
// maps of an administrator stay, also one with the same key, and that the
// migration can be undone and applied again.
func TestMigration_MapLayersWeather_KeepsOtherMaps(t *testing.T) {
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
	// The maps from bottom to top, with what an administrator may have changed.
	maps := func() string {
		t.Helper()
		rows, err := tx.Query(ctx, `
			SELECT key || CASE WHEN is_system THEN '' ELSE ' own' END || CASE WHEN enabled THEN '' ELSE ' hidden' END
			FROM map_layers WHERE role = 'overlay' ORDER BY sort_order, id`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, ", ")
	}
	down, up := readMigrationSQL(t, "*_map_layers_weather.down.sql"), readMigrationSQL(t, "*_map_layers_weather.up.sql")

	exec(`DELETE FROM map_layers WHERE role = 'overlay'`)
	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template, sort_order) VALUES
			('synthetic', 'overlay', 'Synthetic', 'raster_tiles', 'https://maps.example.com/{z}/{x}/{y}.png', 70),
			('dwd_rain_radar', 'overlay', 'Synthetic radar', 'raster_tiles', 'https://maps.example.com/{z}/{x}/{y}.png', 71)`)
	const own = "synthetic own, dwd_rain_radar own"
	const all = own + ", dwd_satellite, dwd_temperature_forecast, dwd_rain_forecast, dwd_wind_forecast"

	exec(up)
	if got := maps(); got != all {
		t.Errorf("after up:\n got %s\nwant %s", got, all)
	}
	exec(`UPDATE map_layers SET enabled = false WHERE key = 'dwd_satellite'`)
	exec(up)
	if got, want := maps(), strings.Replace(all, "dwd_satellite", "dwd_satellite hidden", 1); got != want {
		t.Errorf("after the second up:\n got %s\nwant %s", got, want)
	}
	exec(down)
	if got := maps(); got != own {
		t.Errorf("after down:\n got %s\nwant %s", got, own)
	}
	exec(`DELETE FROM map_layers WHERE key = 'dwd_rain_radar'`)
	exec(up)

	rows, err := tx.Query(ctx, `
		SELECT key, enabled, url_template, attribution, `+strings.Join(model.MapLayerColumns(), ", ")+`
		FROM map_layers WHERE is_system AND category = 'weather'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	shipped := 0
	for rows.Next() {
		var key, address, attribution string
		var enabled bool
		var layer model.MapLayerFields
		if err := rows.Scan(append([]any{&key, &enabled, &address, &attribution}, layer.Refs()...)...); err != nil {
			t.Fatal(err)
		}
		shipped++
		if !enabled {
			t.Errorf("%s is hidden for everybody", key)
		}
		if !strings.Contains(attribution, "Quelle: <a href=\"https://www.dwd.de\">Deutscher Wetterdienst</a>") {
			t.Errorf("%s: attribution %q", key, attribution)
		}
		// Each address asks for its own layer, with a time that can be left out.
		_, rest, _ := strings.Cut(address, "/geoserver/dwd/")
		name, _, _ := strings.Cut(rest, "/")
		if name == "" || !strings.Contains(address, fmt.Sprintf("&LAYERS=%s&", name)) || !strings.HasSuffix(address, "&TIME={time}") {
			t.Errorf("%s: address %s", key, address)
		}
		if err := model.ValidateURLTemplate(ctx, address, false); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if shipped != 5 {
		t.Errorf("%d weather maps are shipped, want 5", shipped)
	}
}
