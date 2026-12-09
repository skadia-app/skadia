package offlinemap

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// manifestTestTx opens a transaction on the test database with an empty
// manifest at revision 0; it is rolled back at the end of the test.
func manifestTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM geo_offline_cells`); err != nil {
		t.Fatalf("clear cells: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET manifest_rev = 0`); err != nil {
		t.Fatalf("reset state: %v", err)
	}
	return tx
}

func publishTestCell(t *testing.T, tx pgx.Tx, cell, key string, minZoom, maxZoom int, size any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom, size_bytes)
		VALUES ($1, $2, '20261207', $3, $4, $5)`, cell, key, minZoom, maxZoom, size); err != nil {
		t.Fatalf("publish %s: %v", cell, err)
	}
}

func TestLoadManifest_DB(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()

	m, err := LoadManifest(ctx, tx)
	if err != nil {
		t.Fatalf("empty manifest: %v", err)
	}
	if m.Rev != 0 || m.Managed() || len(m.Cells) != 0 || m.MaxZoom() != CellZoom {
		t.Fatalf("empty manifest = %+v", m)
	}

	publishTestCell(t, tx, "overview", "overview/20261207-1.pmtiles", 0, 6, 45_000_000)
	publishTestCell(t, tx, "6/34/21", "cells/6-34-21/20261207-2.pmtiles", 7, 13, 1_000)
	publishTestCell(t, tx, "6/63/0", "cells/6-63-0/20261207-3.pmtiles", 7, 15, nil)
	// Rows without a key are no part of the manifest: a first build running
	// and one that failed.
	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_offline_cells (cell, working_job_id) VALUES ('6/1/1', gen_random_uuid());
		INSERT INTO geo_offline_cells (cell, error) VALUES ('6/1/2', '{"code":"x"}')`); err != nil {
		t.Fatalf("insert unpublished cells: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET manifest_rev = 3`); err != nil {
		t.Fatalf("bump rev: %v", err)
	}

	m, err = LoadManifest(ctx, tx)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.Rev != 3 || !m.Managed() || len(m.Cells) != 2 || m.MaxZoom() != 15 {
		t.Fatalf("manifest = %+v", m)
	}
	want := Entry{Key: Key{Overview: true, Build: "20261207", Rev: 1}, Build: "20261207", MaxZoom: 6, SizeBytes: 45_000_000}
	if *m.Overview != want {
		t.Fatalf("overview = %+v, want %+v", *m.Overview, want)
	}
	e, ok := m.Cell(CellID{X: 34, Y: 21})
	if !ok || e.Key.String() != "cells/6-34-21/20261207-2.pmtiles" || e.MaxZoom != 13 || e.SizeBytes != 1_000 {
		t.Fatalf("cell 6/34/21 = %+v %v", e, ok)
	}
	if e, ok := m.Cell(CellID{X: 63, Y: 0}); !ok || e.SizeBytes != 0 {
		t.Fatalf("cell 6/63/0 = %+v %v", e, ok)
	}
	if _, ok := m.Cell(CellID{X: 1, Y: 1}); ok {
		t.Fatal("cell without key in the manifest")
	}

	rev, err := LoadManifestRev(ctx, tx)
	if err != nil || rev != 3 {
		t.Fatalf("LoadManifestRev = %d, %v", rev, err)
	}
}

// A row that passes the schema of an older or hand-edited database but not
// the loader's checks is skipped; the rest of the manifest is served.
func TestLoadManifest_DBSkipsInvalidRows(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `ALTER TABLE geo_offline_cells DROP CONSTRAINT geo_offline_cells_zoom_check`); err != nil {
		t.Fatalf("drop zoom check: %v", err)
	}
	publishTestCell(t, tx, "overview", "overview/20261207-1.pmtiles", 0, 6, nil)
	publishTestCell(t, tx, "6/2/2", "cells/6-2-2/20261207-2.pmtiles", 7, 16, nil)
	publishTestCell(t, tx, "6/2/3", "cells/6-2-3/20261207-3.pmtiles", 7, 12, nil)

	m, err := LoadManifest(ctx, tx)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if !m.Managed() || len(m.Cells) != 1 {
		t.Fatalf("manifest = %+v", m)
	}
	if _, ok := m.Cell(CellID{X: 2, Y: 2}); ok {
		t.Fatal("cell with max_zoom 16 served")
	}
}

func TestLoadManifest_DBSkipsKeyOfAnotherBuild(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `ALTER TABLE geo_offline_cells DROP CONSTRAINT geo_offline_cells_key_build_match_check`); err != nil {
		t.Fatalf("drop key/build check: %v", err)
	}
	publishTestCell(t, tx, "overview", "overview/20261207-1.pmtiles", 0, 6, nil)
	publishTestCell(t, tx, "6/2/2", "cells/6-2-2/20261130-2.pmtiles", 7, 12, nil) // row build 20261207
	publishTestCell(t, tx, "6/2/3", "cells/6-2-3/20261207-3.pmtiles", 7, 12, nil)

	m, err := LoadManifest(ctx, tx)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if !m.Managed() || len(m.Cells) != 1 {
		t.Fatalf("manifest = %+v", m)
	}
	if _, ok := m.Cell(CellID{X: 2, Y: 2}); ok {
		t.Fatal("cell whose key names another build served")
	}
}

func TestLoadManifest_DBNoState(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM geo_offline_state`); err != nil {
		t.Fatalf("delete state: %v", err)
	}
	if _, err := LoadManifest(ctx, tx); !errors.Is(err, ErrNoState) {
		t.Fatalf("LoadManifest err = %v, want ErrNoState", err)
	}
	if _, err := LoadManifestRev(ctx, tx); !errors.Is(err, ErrNoState) {
		t.Fatalf("LoadManifestRev err = %v, want ErrNoState", err)
	}
}

// ParseKey and the schema's key check admit the same keys.
func TestParseKey_MatchesSchema(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()
	keys := []string{
		"overview/20261207-1.pmtiles", "overview/20261207-0.pmtiles", "cells/6-0-0/20261207-1.pmtiles",
		"cells/6-63-63/20261207-999.pmtiles", "cells/6-34-21/19991231-17.pmtiles",
		"overview/20261207-01.pmtiles", "overview/2026120-1.pmtiles", "overview/20261207-1.mbtiles",
		"cells/6-64-0/20261207-1.pmtiles", "cells/6-00-1/20261207-1.pmtiles", "cells/7-1-1/20261207-1.pmtiles",
		"cells/../20261207-1.pmtiles", "/overview/20261207-1.pmtiles", "overview/20261207-1.pmtiles/",
		"cells/6-1-1/x/20261207-1.pmtiles", "overview/20261207-1.pmtiles\n",
	}
	for _, key := range keys {
		_, parseErr := ParseKey(key)
		if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, dbErr := tx.Exec(ctx, `INSERT INTO geo_offline_garbage (key) VALUES ($1)`, key)
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); err != nil {
			t.Fatalf("rollback to savepoint: %v", err)
		}
		if (parseErr == nil) != (dbErr == nil) {
			t.Fatalf("key %q: ParseKey err = %v, schema err = %v", key, parseErr, dbErr)
		}
	}
}

func TestManifestLoader_DB(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	l := NewManifestLoader(tx, ManifestLoaderOptions{Now: clock.Now})

	m1, err := l.Get(ctx)
	if err != nil || m1.Managed() {
		t.Fatalf("first Get: %+v %v", m1, err)
	}
	// A publish: the row and the revision change together.
	publishTestCell(t, tx, "overview", "overview/20261207-1.pmtiles", 0, 6, nil)
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET manifest_rev = manifest_rev + 1`); err != nil {
		t.Fatalf("bump rev: %v", err)
	}
	if m, _ := l.Get(ctx); m != m1 {
		t.Fatal("manifest reloaded within the interval")
	}
	clock.Advance(ManifestCheckInterval + time.Second)
	m2, err := l.Get(ctx)
	if err != nil || !m2.Managed() || m2.Rev != 1 {
		t.Fatalf("Get after publish: %+v %v", m2, err)
	}
	clock.Advance(ManifestCheckInterval + time.Second)
	if m, _ := l.Get(ctx); m != m2 {
		t.Fatal("unchanged revision replaced the manifest")
	}
}
