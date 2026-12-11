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
// run rewrote the tile) keeps the stored input version; a failed cell whose
// file is found stays failed with its error and version.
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
	if found.State != ArtifactFailed || found.InputVersion == nil || *found.InputVersion != "v-failed" ||
		found.Error == nil || found.Error.Code != "x" {
		t.Fatalf("tile found after a failure = %+v, want failed with its error and version", found)
	}
}

// A failed build keeps the file it could not replace. Inventory passes keep
// the failure (state and error) until a build of the cell succeeds, and the
// cell stays one the steps build again.
func TestInventoryDB_FailedCellWithFileStaysFailed(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 100)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_10.bin"), 100)
	origin := OriginBuild
	failure := &ErrorInfo{Code: CodeCellsFailed, Message: "build failed"}
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "47_9", State: ArtifactFailed,
		Origin: &origin, Error: failure}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := RecordFullInventory(ctx, tx, d); err != nil {
			t.Fatal(err)
		}
	}
	arts, err := ListArtifacts(ctx, tx, KindRoutingTile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := arts["47_9"]; r.State != ArtifactFailed || r.Error == nil || r.Error.Message != "build failed" {
		t.Fatalf("failed cell after inventory passes = %+v", r)
	}
	st, err := CellsToBuild(ctx, tx, VersionEnv{}, KindRoutingTile, []string{"47_9"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Failed) != 1 {
		t.Fatalf("cells to build = %+v, want the failed cell", st)
	}

	// A successful build records the cell present; the next pass keeps it.
	size := int64(100)
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "47_9", State: ArtifactPresent,
		Origin: &origin, SizeBytes: &size, InputVersion: new("v2")}}); err != nil {
		t.Fatal(err)
	}
	if err := RecordFullInventory(ctx, tx, d); err != nil {
		t.Fatal(err)
	}
	if r, _ := ListArtifacts(ctx, tx, KindRoutingTile, []string{"47_9"}); r["47_9"].State != ArtifactPresent ||
		r["47_9"].Error != nil || r["47_9"].InputVersion == nil || *r["47_9"].InputVersion != "v2" {
		t.Fatalf("built cell after a pass = %+v", r["47_9"])
	}
}

// A grid directory that exists but holds no cell file while present rows
// of its kind exist looks like a volume that is not mounted: neither the
// full pass nor an area scan deletes the rows. Once the directory holds a
// cell file again, the rows of missing files go.
func TestInventoryDB_EmptyDirectoryKeepsRows(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 100)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_10.bin"), 100)
	if err := RecordFullInventory(ctx, tx, d); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		arts, err := ListArtifacts(ctx, tx, KindRoutingTile, nil)
		if err != nil {
			t.Fatal(err)
		}
		return len(arts)
	}
	if n := count(); n != 2 {
		t.Fatalf("rows after the first pass = %d", n)
	}

	// Another (empty) directory at the same path, plus a file that is no
	// cell: nothing is deleted.
	empty := d
	empty.Routing = filepath.Join(t.TempDir(), "tiles")
	writeGridFile(t, filepath.Join(empty.Routing, "landmarks.ckpt"), 10)
	if err := RecordFullInventory(ctx, tx, empty); err != nil {
		t.Fatal(err)
	}
	a := Area{ID: "inv-empty", BBox: BBox{MinLon: 9.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8}}
	if err := NewInventoryScanner(tx, empty).ScanArea(ctx, a, []CellKind{KindRoutingTile}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2 {
		t.Fatalf("rows after passes over an empty directory = %d, want 2", n)
	}

	// The real directory with one file gone: its row is deleted.
	if err := os.Remove(filepath.Join(d.Routing, "tile_47_10.bin")); err != nil {
		t.Fatal(err)
	}
	if err := RecordFullInventory(ctx, tx, d); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("rows after a file was removed = %d, want 1", n)
	}
}
