package migrations_test

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_MapLayersRadar_OrderAndRollback(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	up, down := readMigrationSQL(t, "*_map_layers_radar.up.sql"), readMigrationSQL(t, "*_map_layers_radar.down.sql")
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	order := func(want string) {
		t.Helper()
		var got string
		err := tx.QueryRow(ctx, `SELECT string_agg(key, ',' ORDER BY sort_order,id) FROM map_layers WHERE role='overlay'`).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("got %q, want %q (%v)", got, want, err)
		}
	}
	exec(down)
	exec(`DELETE FROM map_layers WHERE role='overlay';
 INSERT INTO map_layers(key,role,name,source_kind,url_template,sort_order) VALUES
 ('dwd_rain_radar','overlay','Radar','raster_tiles','https://example.org/a',10),
 ('dwd_wind_forecast','overlay','Wind','raster_tiles','https://example.org/b',10)`)
	exec(up)
	order("dwd_rain_radar,eumetnet_radar,dwd_wind_forecast")
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM map_layers WHERE key='eumetnet_radar' AND source_kind='radar_composite'
 AND is_system AND enabled AND category='weather' AND default_opacity=80 AND time_mode='none'
 AND url_template IS NULL AND style_url IS NULL AND bounds_west IS NULL AND max_zoom IS NULL AND min_zoom IS NULL
 AND attribution LIKE '%EUMETNET OPERA%CC BY 4.0%'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE map_layers SET name='Renamed',enabled=false WHERE key='eumetnet_radar'`)
	exec(up)
	if err := tx.QueryRow(ctx, `SELECT name FROM map_layers WHERE key='eumetnet_radar' AND NOT enabled`).Scan(&name); err != nil || name != "Renamed" {
		t.Fatalf("lost changes: %q, %v", name, err)
	}
	exec(down)
	order("dwd_rain_radar,dwd_wind_forecast")
	exec(`DELETE FROM map_layers WHERE key='dwd_rain_radar'`)
	exec(up)
	order("dwd_wind_forecast,eumetnet_radar")
	exec(down)
	exec(`UPDATE map_layers SET key='eumetnet_radar' WHERE key='dwd_wind_forecast'`)
	exec(up)
	exec(down)
	order("eumetnet_radar")
}
