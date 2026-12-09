package migrations_test

import (
	"context"
	"slices"
	"testing"
)

// offlineAreaInsert inserts an area with the given features and offline max
// zoom (nil for none).
const offlineAreaInsert = `INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, offline_max_zoom)
	VALUES ($1, 'bbox', 'Test', 10, 50, 11, 51, $2::text[], $3)`

func TestMigration_GeodataOfflineMapAreas_Columns(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	for _, col := range []struct{ name, typ string }{
		{"offline_max_zoom", "smallint"},
		{"offline_refresh_requested_at", "timestamp with time zone"},
	} {
		var typ, nullable string
		if err := pool.QueryRow(ctx, `
			SELECT data_type, is_nullable FROM information_schema.columns
			 WHERE table_schema = 'public' AND table_name = 'geo_areas' AND column_name = $1`, col.name).Scan(&typ, &nullable); err != nil {
			t.Fatalf("column %s: %v", col.name, err)
		}
		if typ != col.typ || nullable != "YES" {
			t.Fatalf("column %s = %s nullable %s, want %s nullable", col.name, typ, nullable, col.typ)
		}
	}
}

func TestMigration_GeodataOfflineMapAreas_Checks(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	offlineMapCheck(t, tx, "no offline map", true, offlineAreaInsert, "area-0000aa01", []string{"osm_data"}, nil)
	offlineMapCheck(t, tx, "map only at z13", true, offlineAreaInsert, "area-0000aa01", []string{"offline_map"}, 13)
	offlineMapCheck(t, tx, "with osm data at z7", true, offlineAreaInsert, "area-0000aa01", []string{"osm_data", "offline_map"}, 7)
	offlineMapCheck(t, tx, "at z15", true, offlineAreaInsert, "area-0000aa01", []string{"offline_map"}, 15)
	offlineMapCheck(t, tx, "feature without zoom", false, offlineAreaInsert, "area-0000aa01", []string{"offline_map"}, nil)
	offlineMapCheck(t, tx, "zoom without feature", false, offlineAreaInsert, "area-0000aa01", []string{"osm_data"}, 13)
	offlineMapCheck(t, tx, "zoom below 7", false, offlineAreaInsert, "area-0000aa01", []string{"offline_map"}, 6)
	offlineMapCheck(t, tx, "zoom above 15", false, offlineAreaInsert, "area-0000aa01", []string{"offline_map"}, 16)

	if _, err := tx.Exec(ctx, offlineAreaInsert, "area-0000aa02", []string{"osm_data", "offline_map"}, 13); err != nil {
		t.Fatalf("insert area: %v", err)
	}
	offlineMapCheck(t, tx, "feature removed with its zoom", true,
		`UPDATE geo_areas SET features = '{osm_data}', offline_max_zoom = NULL WHERE id = 'area-0000aa02'`)
	offlineMapCheck(t, tx, "feature removed, zoom kept", false,
		`UPDATE geo_areas SET features = '{osm_data}' WHERE id = 'area-0000aa02'`)
	offlineMapCheck(t, tx, "zoom cleared, feature kept", false,
		`UPDATE geo_areas SET offline_max_zoom = NULL WHERE id = 'area-0000aa02'`)
	offlineMapCheck(t, tx, "refresh flag", true,
		`UPDATE geo_areas SET offline_refresh_requested_at = now() WHERE id = 'area-0000aa02'`)
}

func TestMigration_GeodataOfflineMapAreas_DownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "geodata_offline_map_areas")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	for _, seed := range []struct {
		id       string
		features []string
		zoom     any
	}{
		{"area-0000bb01", []string{"offline_map"}, 13},
		{"area-0000bb02", []string{"osm_data", "offline_map"}, 15},
		{"area-0000bb03", []string{"elevation"}, nil},
	} {
		if _, err := tx.Exec(ctx, offlineAreaInsert, seed.id, seed.features, seed.zoom); err != nil {
			t.Fatalf("seed %s: %v", seed.id, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom)
		VALUES ('overview', 'overview/20261207-1.pmtiles', '20261207', 0, 6)
		ON CONFLICT (cell) DO NOTHING`); err != nil {
		t.Fatalf("seed cell: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO geo_offline_garbage (key) VALUES ('overview/20261130-0.pmtiles')
		ON CONFLICT (key) DO NOTHING`); err != nil {
		t.Fatalf("seed garbage: %v", err)
	}
	var revBefore int64
	if err := tx.QueryRow(ctx, `SELECT manifest_rev FROM geo_offline_state`).Scan(&revBefore); err != nil {
		t.Fatalf("read rev: %v", err)
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	for _, col := range []string{"offline_max_zoom", "offline_refresh_requested_at"} {
		var exists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM information_schema.columns
			                WHERE table_schema = 'public' AND table_name = 'geo_areas' AND column_name = $1)`, col).Scan(&exists); err != nil {
			t.Fatalf("check column %s: %v", col, err)
		}
		if exists {
			t.Fatalf("column %s still exists after down.sql", col)
		}
	}
	features := func(id string) ([]string, bool) {
		t.Helper()
		var fs []string
		err := tx.QueryRow(ctx, `SELECT features FROM geo_areas WHERE id = $1`, id).Scan(&fs)
		if err != nil {
			return nil, false
		}
		return fs, true
	}
	if _, ok := features("area-0000bb01"); ok {
		t.Fatal("map-only area still exists after down.sql")
	}
	if fs, ok := features("area-0000bb02"); !ok || !slices.Equal(fs, []string{"osm_data"}) {
		t.Fatalf("osm+offline area after down = %v (exists %v), want [osm_data]", fs, ok)
	}
	if fs, ok := features("area-0000bb03"); !ok || !slices.Equal(fs, []string{"elevation"}) {
		t.Fatalf("other area after down = %v (exists %v)", fs, ok)
	}
	var cells, garbage int
	var revAfter int64
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM geo_offline_cells), (SELECT count(*) FROM geo_offline_garbage),
		(SELECT manifest_rev FROM geo_offline_state)`).Scan(&cells, &garbage, &revAfter); err != nil {
		t.Fatalf("read offline tables: %v", err)
	}
	if cells != 0 || garbage != 0 {
		t.Fatalf("after down: %d cells, %d garbage rows, want none", cells, garbage)
	}
	if revAfter <= revBefore {
		t.Fatalf("manifest_rev after down = %d, want above %d", revAfter, revBefore)
	}
	// The down is idempotent.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("second down.sql failed: %v", err)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}
	offlineMapCheck(t, tx, "feature without zoom after re-up", false, offlineAreaInsert, "area-0000bb04", []string{"offline_map"}, nil)
	offlineMapCheck(t, tx, "map only after re-up", true, offlineAreaInsert, "area-0000bb04", []string{"offline_map"}, 10)
}
