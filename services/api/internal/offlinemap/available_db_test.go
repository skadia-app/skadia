package offlinemap

import (
	"context"
	"testing"
)

func TestAvailable_DB(t *testing.T) {
	tx := manifestTestTx(t)
	ctx := context.Background()
	noLegacy := writeLegacy(t, nil)

	if ok, err := OverviewPublished(ctx, tx); err != nil || ok {
		t.Fatalf("empty manifest: %v, %v", ok, err)
	}
	if Available(ctx, tx, noLegacy) {
		t.Fatal("available without overview or legacy archive")
	}
	if !Available(ctx, tx, writeLegacy(t, legacyArchive(t))) {
		t.Fatal("legacy archive not available next to an empty manifest")
	}
	// A cell alone is not a managed map.
	publishTestCell(t, tx, "6/33/22", "cells/6-33-22/20261207-1.pmtiles", 7, 12, nil)
	if Available(ctx, tx, noLegacy) {
		t.Fatal("available with a cell but no overview")
	}
	// An overview row without a key is not published.
	if _, err := tx.Exec(ctx, `INSERT INTO geo_offline_cells (cell) VALUES ('overview')`); err != nil {
		t.Fatal(err)
	}
	if Available(ctx, tx, noLegacy) {
		t.Fatal("available with an unpublished overview")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE geo_offline_cells
		   SET key = 'overview/20261207-1.pmtiles', build = '20261207', min_zoom = 0, max_zoom = 6
		 WHERE cell = 'overview'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := OverviewPublished(ctx, tx); err != nil || !ok {
		t.Fatalf("published overview: %v, %v", ok, err)
	}
	if !Available(ctx, tx, noLegacy) {
		t.Fatal("published overview not available")
	}
}
