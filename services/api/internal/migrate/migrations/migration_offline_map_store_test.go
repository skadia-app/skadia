package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

var offlineMapStoreTables = []string{"geo_offline_state", "geo_offline_cells", "geo_offline_garbage"}

// offlineMapCheck runs one statement inside a savepoint of tx and asserts
// whether the schema accepts it.
func offlineMapCheck(t *testing.T, tx pgx.Tx, name string, wantOK bool, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err := tx.Exec(ctx, sql, args...)
	if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); rbErr != nil {
		t.Fatalf("rollback to savepoint: %v", rbErr)
	}
	if wantOK && err != nil {
		t.Fatalf("%s: rejected: %v", name, err)
	}
	if !wantOK && err == nil {
		t.Fatalf("%s: accepted, want violation", name)
	}
}

func TestMigration_OfflineMapStore_TablesAndPrivileges(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	for _, table := range offlineMapStoreTables {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("expected table %s", table)
		}
		var roAny bool
		if err := pool.QueryRow(ctx, `
			SELECT has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'SELECT')
			    OR has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'INSERT')
			    OR has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'UPDATE')
			    OR has_table_privilege(public.skadia_db_role('skadia_readonly'), $1, 'DELETE')`, table).Scan(&roAny); err != nil {
			t.Fatalf("query readonly privilege for %s: %v", table, err)
		}
		if roAny {
			t.Fatalf("skadia_readonly must have no privilege on %s", table)
		}
	}
}

func TestMigration_OfflineMapStore_SingletonState(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM geo_offline_state`).Scan(&n); err != nil {
		t.Fatalf("count state: %v", err)
	}
	if n != 1 {
		t.Fatalf("geo_offline_state rows = %d, want 1", n)
	}
	var probes string
	if err := tx.QueryRow(ctx, `SELECT store_probe_errors::text FROM geo_offline_state`).Scan(&probes); err != nil {
		t.Fatalf("read state: %v", err)
	}
	if probes != "{}" {
		t.Fatalf("store_probe_errors = %s, want {}", probes)
	}

	offlineMapCheck(t, tx, "second row", false, `INSERT INTO geo_offline_state DEFAULT VALUES`)
	offlineMapCheck(t, tx, "false singleton", false, `INSERT INTO geo_offline_state (singleton) VALUES (false)`)
	offlineMapCheck(t, tx, "negative rev", false, `UPDATE geo_offline_state SET manifest_rev = -1`)
	offlineMapCheck(t, tx, "reserve rev", true, `UPDATE geo_offline_state SET manifest_rev = manifest_rev + 1`)
	offlineMapCheck(t, tx, "valid builds", true, `UPDATE geo_offline_state SET target_build = '20261207', latest_build = '20261209'`)
	offlineMapCheck(t, tx, "short target build", false, `UPDATE geo_offline_state SET target_build = '2026120'`)
	offlineMapCheck(t, tx, "dashed latest build", false, `UPDATE geo_offline_state SET latest_build = '2026-12-09'`)
}

func TestMigration_OfflineMapStore_CellAndKeyPatterns(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM geo_offline_cells`); err != nil {
		t.Fatalf("clear cells: %v", err)
	}

	bare := `INSERT INTO geo_offline_cells (cell) VALUES ($1)`
	for _, cell := range []string{"overview", "6/0/0", "6/63/63", "6/9/10", "6/34/21"} {
		offlineMapCheck(t, tx, "cell "+cell, true, bare, cell)
	}
	for _, cell := range []string{"6/64/0", "6/0/64", "6/07/1", "7/1/1", "6/1", "6/1/1/1", "Overview", "6/-1/0", "6/a/0", " 6/1/1", "overview/"} {
		offlineMapCheck(t, tx, "cell "+cell, false, bare, cell)
	}

	keyed := `INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom) VALUES ($1, $2, $3, $4, $5)`
	offlineMapCheck(t, tx, "overview key", true, keyed, "overview", "overview/20261207-1.pmtiles", "20261207", 0, 6)
	offlineMapCheck(t, tx, "cell key", true, keyed, "6/34/21", "cells/6-34-21/20261207-17.pmtiles", "20261207", 7, 13)
	offlineMapCheck(t, tx, "rev zero", true, keyed, "6/0/0", "cells/6-0-0/20261207-0.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "rev leading zero", false, keyed, "6/0/0", "cells/6-0-0/20261207-01.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "cell x out of range", false, keyed, "6/0/0", "cells/6-64-0/20261207-1.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "cell x leading zero", false, keyed, "6/0/0", "cells/6-00-0/20261207-1.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "short build in key", false, keyed, "6/0/0", "cells/6-0-0/2026120-1.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "wrong extension", false, keyed, "6/0/0", "cells/6-0-0/20261207-1.mbtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "path traversal", false, keyed, "6/0/0", "cells/../20261207-1.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "absolute key", false, keyed, "overview", "/overview/20261207-1.pmtiles", "20261207", 0, 6)
	offlineMapCheck(t, tx, "bad build column", false, keyed, "6/0/0", "cells/6-0-0/20261207-1.pmtiles", "2026-12-07", 7, 15)

	// The key names the cell it is stored under.
	offlineMapCheck(t, tx, "key of another cell", false, keyed, "6/1/2", "cells/6-2-1/20261207-1.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "key prefix of a longer cell", false, keyed, "6/1/2", "cells/6-1-21/20261207-1.pmtiles", "20261207", 7, 15)
	offlineMapCheck(t, tx, "cell key for overview", false, keyed, "overview", "cells/6-0-0/20261207-1.pmtiles", "20261207", 0, 6)
	offlineMapCheck(t, tx, "overview key for cell", false, keyed, "6/0/0", "overview/20261207-1.pmtiles", "20261207", 7, 15)

	// The key carries the build of its row.
	offlineMapCheck(t, tx, "cell key of another build", false, keyed, "6/3/3", "cells/6-3-3/20261207-1.pmtiles", "20261208", 7, 15)
	offlineMapCheck(t, tx, "overview key of another build", false, keyed, "overview", "overview/20261130-2.pmtiles", "20261207", 0, 6)
	offlineMapCheck(t, tx, "build only in the rev", false, keyed, "6/3/3", "cells/6-3-3/20261207-20261208.pmtiles", "20261208", 7, 15)
	offlineMapCheck(t, tx, "matching build", true, keyed, "6/3/3", "cells/6-3-3/20261208-20261207.pmtiles", "20261208", 7, 15)
	if _, err := tx.Exec(ctx, `INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom) VALUES ('6/4/4', 'cells/6-4-4/20261207-5.pmtiles', '20261207', 7, 12)`); err != nil {
		t.Fatalf("publish 6/4/4: %v", err)
	}
	offlineMapCheck(t, tx, "build changed without the key", false, `UPDATE geo_offline_cells SET build = '20261208' WHERE cell = '6/4/4'`)
	offlineMapCheck(t, tx, "key and build moved together", true, `UPDATE geo_offline_cells SET key = 'cells/6-4-4/20261208-6.pmtiles', build = '20261208' WHERE cell = '6/4/4'`)
	offlineMapCheck(t, tx, "key and build cleared", true, `UPDATE geo_offline_cells SET key = NULL, build = NULL WHERE cell = '6/4/4'`)
}

func TestMigration_OfflineMapStore_RowChecks(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM geo_offline_cells`); err != nil {
		t.Fatalf("clear cells: %v", err)
	}

	keyed := `INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom) VALUES ($1, $2, $3, $4, $5)`
	// Key and build are set together.
	offlineMapCheck(t, tx, "key without build", false, keyed, "6/5/5", "cells/6-5-5/20261207-1.pmtiles", nil, 7, 13)
	offlineMapCheck(t, tx, "build without key", false, keyed, "6/5/5", nil, "20261207", nil, nil)
	offlineMapCheck(t, tx, "neither key nor build", true, keyed, "6/5/5", nil, nil, nil, nil)

	// A published archive records its zooms; cells hold 7-15, the overview 0-6.
	offlineMapCheck(t, tx, "key without zooms", false, keyed, "6/5/5", "cells/6-5-5/20261207-1.pmtiles", "20261207", nil, nil)
	offlineMapCheck(t, tx, "cell below z7", false, keyed, "6/5/5", "cells/6-5-5/20261207-1.pmtiles", "20261207", 6, 13)
	offlineMapCheck(t, tx, "cell above z15", false, keyed, "6/5/5", "cells/6-5-5/20261207-1.pmtiles", "20261207", 7, 16)
	offlineMapCheck(t, tx, "cell min above max", false, keyed, "6/5/5", "cells/6-5-5/20261207-1.pmtiles", "20261207", 12, 10)
	offlineMapCheck(t, tx, "overview above z6", false, keyed, "overview", "overview/20261207-1.pmtiles", "20261207", 0, 7)
	offlineMapCheck(t, tx, "overview min above max", false, keyed, "overview", "overview/20261207-1.pmtiles", "20261207", 6, 5)

	other := `INSERT INTO geo_offline_cells (cell, origin, size_bytes, tile_count) VALUES ('6/5/6', $1, $2, $3)`
	offlineMapCheck(t, tx, "valid origin and sizes", true, other, "shrink", 0, 0)
	offlineMapCheck(t, tx, "unknown origin", false, other, "download", 0, 0)
	offlineMapCheck(t, tx, "negative size", false, other, "upstream", -1, 0)
	offlineMapCheck(t, tx, "negative tile count", false, other, "upstream", 0, -1)

	var inputs string
	if _, err := tx.Exec(ctx, `INSERT INTO geo_offline_cells (cell) VALUES ('6/9/9')`); err != nil {
		t.Fatalf("insert bare cell: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT inputs::text FROM geo_offline_cells WHERE cell = '6/9/9'`).Scan(&inputs); err != nil {
		t.Fatalf("read inputs: %v", err)
	}
	if inputs != "[]" {
		t.Fatalf("default inputs = %s, want []", inputs)
	}

	garbage := `INSERT INTO geo_offline_garbage (key) VALUES ($1)`
	offlineMapCheck(t, tx, "garbage cell key", true, garbage, "cells/6-5-5/20261207-3.pmtiles")
	offlineMapCheck(t, tx, "garbage overview key", true, garbage, "overview/20261207-4.pmtiles")
	offlineMapCheck(t, tx, "garbage bad key", false, garbage, "cells/6-5-5/../x.pmtiles")
}

func TestMigration_OfflineMapStore_DownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "offline_map_store")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom)
		VALUES ('overview', 'overview/20261207-1.pmtiles', '20261207', 0, 6)
		ON CONFLICT (cell) DO NOTHING`); err != nil {
		t.Fatalf("seed cell: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	for _, table := range offlineMapStoreTables {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.' || $1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", table, err)
		}
		if exists {
			t.Fatalf("%s still exists after down.sql", table)
		}
	}
	// The down is idempotent.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("second down.sql failed: %v", err)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}
	var rows int
	var rev int64
	if err := tx.QueryRow(ctx, `SELECT count(*), max(manifest_rev) FROM geo_offline_state`).Scan(&rows, &rev); err != nil {
		t.Fatalf("read state after up: %v", err)
	}
	if rows != 1 || rev != 0 {
		t.Fatalf("state after up: rows=%d rev=%d, want 1 row at rev 0", rows, rev)
	}
	var cells int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM geo_offline_cells`).Scan(&cells); err != nil {
		t.Fatalf("count cells after up: %v", err)
	}
	if cells != 0 {
		t.Fatalf("cells after up = %d, want 0", cells)
	}
	for _, table := range offlineMapStoreTables {
		var roSelect bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege('skadia_readonly', $1, 'SELECT')`, table).Scan(&roSelect); err != nil {
			t.Fatalf("query readonly privilege for %s: %v", table, err)
		}
		if roSelect {
			t.Fatalf("skadia_readonly must NOT have SELECT privilege on %s after re-up", table)
		}
	}
}
