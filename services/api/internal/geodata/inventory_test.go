package geodata

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeGridFile writes a non-empty file of size bytes, creating directories.
func writeGridFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// inventoryTestDirs returns Dirs below a temp directory.
func inventoryTestDirs(t *testing.T) Dirs {
	t.Helper()
	base := t.TempDir()
	return Dirs{
		OSM: filepath.Join(base, "osm"), DEM: filepath.Join(base, "dem"), BRouter: filepath.Join(base, "segments"),
		Routing: filepath.Join(base, "tiles"), Coverage: filepath.Join(base, "coverage"),
	}
}

// writeCoverageCell writes the cell in every required layer plus one
// internal layer.
func writeCoverageCell(t *testing.T, d Dirs, cell string, layers []string) {
	t.Helper()
	for _, l := range layers {
		writeGridFile(t, filepath.Join(d.Coverage, l, cell+".bin"), 10)
	}
}

func TestInventory_ScanAll(t *testing.T) {
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt"), 100)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt.aux.xml"), 5) // side file
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "S01W070.hgt"), 7)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N48E009.hgt"), 0)   // empty: not present
	writeGridFile(t, filepath.Join(d.DEM, "sonny-1", "N46E009.hgt"), 9) // higher resolution: not inventoried
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 30)
	writeGridFile(t, filepath.Join(d.Routing, "tile_-10_-71.bin"), 30)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin.tmp"), 30)
	writeGridFile(t, filepath.Join(d.BRouter, "E5_N45.rd5"), 4)
	writeGridFile(t, filepath.Join(d.BRouter, "E5_N45.rd5.part"), 4)
	writeCoverageCell(t, d, "47_9", append(slices.Clone(CoverageLayers), "_traffic_populate"))
	writeCoverageCell(t, d, "46_9", CoverageLayers[:len(CoverageLayers)-1]) // one layer missing

	inv, err := ScanInventory(d, ScanScope{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[CellKind][]string{
		KindDEMCell:          {"N47E009", "S01W070"},
		KindRoutingTile:      {"-10_-71", "47_9"},
		KindBRouterSegment:   {"E5_N45"},
		KindCoverageTile:     {"47_9"},
		KindRoutingLandmarks: nil,
	}
	for kind, ids := range want {
		got := sortedCellIDs(inv.Cells[kind])
		if !slices.Equal(got, ids) {
			t.Errorf("%s cells = %v, want %v", kind, got, ids)
		}
	}
	if c := inv.Cells[KindCoverageTile]["47_9"]; c.SizeBytes != int64(10*(len(CoverageLayers)+1)) {
		t.Errorf("coverage size = %d", c.SizeBytes)
	}
	if slices.Contains(inv.Kinds, KindRoutingLandmarks) {
		t.Error("landmarks have no files and must not be scanned")
	}
	arts := inv.Artifacts(OriginAdopted)
	if len(arts) != 6 || arts[0].Kind != KindDEMCell || *arts[0].Origin != OriginAdopted || arts[0].State != ArtifactPresent {
		t.Fatalf("artifacts = %+v", arts)
	}
}

func sortedCellIDs[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestInventory_ScanBBoxAndMissingDirs(t *testing.T) {
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt"), 100)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E010.hgt"), 100) // outside the box
	if err := os.MkdirAll(d.Routing, 0o755); err != nil {               // exists, holds no tile
		t.Fatal(err)
	}
	box := BBox{MinLon: 9.47, MinLat: 47.05, MaxLon: 9.64, MaxLat: 47.27}
	inv, err := ScanInventory(d, ScanScope{Kinds: []CellKind{KindDEMCell, KindRoutingTile}, BBox: &box})
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedCellIDs(inv.Cells[KindDEMCell]); !slices.Equal(got, []string{"N47E009"}) {
		t.Fatalf("dem = %v", got)
	}
	if len(inv.Cells[KindRoutingTile]) != 0 || !slices.Equal(inv.Scanned[KindRoutingTile], []string{"47_9"}) {
		t.Fatalf("tiles = %v scanned %v", inv.Cells[KindRoutingTile], inv.Scanned[KindRoutingTile])
	}
	// Directories not configured are skipped.
	inv, err = ScanInventory(Dirs{}, ScanScope{})
	if err != nil || len(inv.Kinds) != 0 {
		t.Fatalf("empty dirs: %v %v", inv.Kinds, err)
	}
	// Configured directories that do not exist (a mount that is missing) are
	// left out instead of counting as "no cells"; so is a coverage base that
	// holds no layer directory.
	if err := os.MkdirAll(d.Coverage, 0o755); err != nil {
		t.Fatal(err)
	}
	d.Routing = filepath.Join(t.TempDir(), "not-mounted")
	inv, err = ScanInventory(d, ScanScope{BBox: &box})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(inv.Kinds, []CellKind{KindDEMCell}) {
		t.Fatalf("kinds = %v, want only the existing dem directory", inv.Kinds)
	}
	if _, ok := inv.Scanned[KindRoutingTile]; ok {
		t.Fatal("a missing directory counts as scanned")
	}
}

func TestInventory_SourcePath(t *testing.T) {
	d := Dirs{OSM: "/data/osm/"}
	p, err := d.SourcePath("liechtenstein")
	if err != nil || p != "/data/osm/liechtenstein-latest.osm.pbf" {
		t.Fatalf("path = %q, %v", p, err)
	}
	for _, id := range []string{"../etc", "a/b", "", "UPPER", "x.y"} {
		if _, err := d.SourcePath(id); err == nil {
			t.Errorf("id %q accepted", id)
		}
	}
	if _, err := (Dirs{}).SourcePath("x"); err == nil {
		t.Error("missing directory accepted")
	}
}

func TestInventory_DirsFromVolumes(t *testing.T) {
	d := inventoryTestDirs(t)
	if got := DirsFromVolumes(d.Volumes()); got != d {
		t.Fatalf("round trip = %+v", got)
	}
	if dir, ok := d.KindDir(KindDEMCell); !ok || dir != filepath.Join(d.DEM, "glo30") {
		t.Fatalf("dem dir = %q", dir)
	}
	if _, ok := d.KindDir(KindRoutingLandmarks); ok {
		t.Fatal("landmarks dir")
	}
}
