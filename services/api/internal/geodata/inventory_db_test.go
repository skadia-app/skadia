package geodata

import (
	"context"
	"path/filepath"
	"testing"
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
