package geodata

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A finalize scan over a configured directory that does not exist (a mount
// that is missing) keeps the present rows instead of deleting them.
func TestInventoryDB_ScanAreaKeepsRowsOfMissingDirectory(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt"), 100)
	a := Area{ID: "inv-missing", BBox: BBox{MinLon: 9.47, MinLat: 47.05, MaxLon: 9.64, MaxLat: 47.27}}
	scanner := NewInventoryScanner(tx, d)
	if err := scanner.ScanArea(ctx, a, []CellKind{KindDEMCell, KindRoutingTile}); err != nil {
		t.Fatal(err)
	}
	size, origin := int64(30), OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "47_9", State: ArtifactPresent,
		Origin: &origin, SizeBytes: &size}}); err != nil {
		t.Fatal(err)
	}

	// The dem directory disappears, the tiles directory was never there.
	missing := d
	missing.DEM = filepath.Join(t.TempDir(), "not-mounted")
	if err := NewInventoryScanner(tx, missing).ScanArea(ctx, a, []CellKind{KindDEMCell, KindRoutingTile}); err != nil {
		t.Fatal(err)
	}
	for kind, cell := range map[CellKind]string{KindDEMCell: "N47E009", KindRoutingTile: "47_9"} {
		c, err := CountCells(ctx, tx, kind, []string{cell})
		if err != nil || c.Present != 1 {
			t.Fatalf("%s %s after a scan without its directory: %+v %v", kind, cell, c, err)
		}
	}
}

// An inventory pass over a present cell whose file time changed (a landmark
// run rewrote the tile) keeps the stored input version; a cell that becomes
// present from failed loses the version the failed row carried.
func TestInventoryDB_RecordInventoryKeepsInputVersion(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 100)
	a := Area{ID: "inv-version", BBox: BBox{MinLon: 9.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8}}
	scanner := NewInventoryScanner(tx, d)
	if err := scanner.ScanArea(ctx, a, []CellKind{KindRoutingTile}); err != nil {
		t.Fatal(err)
	}
	origin := OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "47_10", State: ArtifactFailed,
		Origin: &origin, InputVersion: new("v-failed"), Error: &ErrorInfo{Code: "x"}}}); err != nil {
		t.Fatal(err)
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"47_9": "v1"}); err != nil {
		t.Fatal(err)
	}

	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(d.Routing, "tile_47_9.bin"), later, later); err != nil {
		t.Fatal(err)
	}
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_10.bin"), 50)
	if err := scanner.ScanArea(ctx, a, []CellKind{KindRoutingTile}); err != nil {
		t.Fatal(err)
	}
	arts, err := ListArtifacts(ctx, tx, KindRoutingTile, []string{"47_9", "47_10"})
	if err != nil {
		t.Fatal(err)
	}
	kept := arts["47_9"]
	if kept.InputVersion == nil || *kept.InputVersion != "v1" || kept.BuiltAt == nil || !kept.BuiltAt.Equal(later.Truncate(time.Microsecond)) {
		t.Fatalf("rewritten tile = %+v, want version v1 and the new file time", kept)
	}
	found := arts["47_10"]
	if found.State != ArtifactPresent || found.InputVersion != nil {
		t.Fatalf("tile found after a failure = %+v, want present without version", found)
	}
}
