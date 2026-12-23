package geodata

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustExist(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("%s must still exist: %v", p, err)
	}
}

func mustBeGone(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("%s must be deleted (err %v)", p, err)
	}
}

func TestCleanup_RemoveInsideRefusesPathsOutsideTheBase(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "base")
	sentinel := filepath.Join(root, "sentinel.bin")
	writeFile(t, sentinel, "keep")
	writeFile(t, filepath.Join(base, "inner.bin"), "x")

	for _, p := range []string{
		filepath.Join(base, "..", "sentinel.bin"),
		sentinel,
		base,
		root,
		"/etc/passwd",
		filepath.Join(base, "..", "base2", "x"),
	} {
		if _, err := removeInside(base, p); err == nil {
			t.Errorf("removeInside(%q) must be refused", p)
		}
	}
	mustExist(t, sentinel)

	// A symbolic link inside the base is not followed or removed, neither as
	// the file nor as a directory on the way.
	if err := os.Symlink(sentinel, filepath.Join(base, "link.bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := removeInside(base, filepath.Join(base, "link.bin")); err == nil {
		t.Error("a symbolic link must not be removed")
	}
	if err := os.Symlink(root, filepath.Join(base, "layer")); err != nil {
		t.Fatal(err)
	}
	if _, err := removeInside(base, filepath.Join(base, "layer", "sentinel.bin")); err == nil {
		t.Error("a symbolic link on the way must be refused")
	}
	mustExist(t, sentinel)

	// A directory is not a regular file.
	if err := os.Mkdir(filepath.Join(base, "dir.bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := removeInside(base, filepath.Join(base, "dir.bin")); err == nil {
		t.Error("a directory must not be removed")
	}

	n, err := removeInside(base, filepath.Join(base, "inner.bin"))
	if err != nil || n != 1 {
		t.Fatalf("removeInside = %d, %v", n, err)
	}
	mustBeGone(t, filepath.Join(base, "inner.bin"))
	if n, err := removeInside(base, filepath.Join(base, "missing.bin")); err != nil || n != 0 {
		t.Fatalf("missing file = %d, %v", n, err)
	}
	if n, err := removeInside(base, filepath.Join(base, "nodir", "x.bin")); err != nil || n != 0 {
		t.Fatalf("missing directory = %d, %v", n, err)
	}
}

func TestCleanup_CellFilesEveryLayer(t *testing.T) {
	root := t.TempDir()
	dem := filepath.Join(root, "dem")
	c, _ := ParseCell(KindDEMCell, "N47E011")
	got, err := cellFiles(dem, c)
	if err != nil || !slices.Equal(got, []string{filepath.Join(dem, "N47E011.hgt"), filepath.Join(dem, "N47E011.hgt.aux.xml")}) {
		t.Fatalf("dem files = %v, %v", got, err)
	}
	c, _ = ParseCell(KindRoutingTile, "-12_-77")
	got, _ = cellFiles(root, c)
	if !slices.Equal(got, []string{filepath.Join(root, "tile_-12_-77.bin"), filepath.Join(root, "tile_-12_-77.bin.tmp")}) {
		t.Fatalf("tile files = %v", got)
	}
	c, _ = ParseCell(KindBRouterSegment, "W80_S10")
	writeFile(t, filepath.Join(root, "W80_S10.123.rd5.tmp"), "interrupted")
	writeFile(t, filepath.Join(root, "W80_S15.123.rd5.tmp"), "of another cell")
	got, _ = cellFiles(root, c)
	if !slices.Equal(got, []string{filepath.Join(root, "W80_S10.rd5"), filepath.Join(root, "W80_S10.rd5.tmp"),
		filepath.Join(root, "W80_S10.123.rd5.tmp")}) {
		t.Fatalf("segment files = %v", got)
	}

	cov := filepath.Join(root, "coverage")
	if err := os.MkdirAll(filepath.Join(cov, "_traffic_populate"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cov, "stray.bin"), "file, not a layer")
	c, _ = ParseCell(KindCoverageTile, "47_11")
	got, _ = cellFiles(cov, c)
	want := len(CoverageLayers) + 1
	if len(got) != want || !slices.Contains(got, filepath.Join(cov, "_traffic_populate", "47_11.bin")) ||
		!slices.Contains(got, filepath.Join(cov, CoverageLayers[0], "47_11.bin")) {
		t.Fatalf("coverage files = %v", got)
	}

	if _, err := cellFiles(root, Cell{Kind: KindRoutingLandmarks}); err == nil {
		t.Fatal("landmarks have no files of their own")
	}
}

func TestCleanup_DeleteCellFilesTouchesOnlyTheCell(t *testing.T) {
	root := t.TempDir()
	cov := filepath.Join(root, "coverage")
	layers := append(slices.Clone(CoverageLayers), "_traffic_hw_density")
	for _, l := range layers {
		writeFile(t, filepath.Join(cov, l, "47_11.bin"), "cell")
		writeFile(t, filepath.Join(cov, l, "47_12.bin"), "neighbour")
	}
	sentinel := filepath.Join(root, "47_11.bin")
	writeFile(t, sentinel, "outside")

	c, _ := ParseCell(KindCoverageTile, "47_11")
	n, err := deleteCellFiles(t.Context(), cov, c)
	if err != nil || n != int64(4*len(layers)) {
		t.Fatalf("deleteCellFiles = %d, %v", n, err)
	}
	for _, l := range layers {
		mustBeGone(t, filepath.Join(cov, l, "47_11.bin"))
		mustExist(t, filepath.Join(cov, l, "47_12.bin"))
	}
	mustExist(t, sentinel)

	dem := filepath.Join(root, "glo30")
	writeFile(t, filepath.Join(dem, "N47E011.hgt"), "hgt")
	writeFile(t, filepath.Join(dem, "N47E011.hgt.aux.xml"), "aux")
	writeFile(t, filepath.Join(dem, "N47E012.hgt"), "neighbour")
	c, _ = ParseCell(KindDEMCell, "N47E011")
	if _, err := deleteCellFiles(t.Context(), dem, c); err != nil {
		t.Fatal(err)
	}
	mustBeGone(t, filepath.Join(dem, "N47E011.hgt"))
	mustBeGone(t, filepath.Join(dem, "N47E011.hgt.aux.xml"))
	mustExist(t, filepath.Join(dem, "N47E012.hgt"))
}

func TestCleanup_CellOfOtherKindAndUnique(t *testing.T) {
	if !cellOfOtherKind(KindDEMCell, "47_11") || !cellOfOtherKind(KindRoutingTile, "N47E011") ||
		!cellOfOtherKind(KindRoutingTile, "E10_N45") {
		t.Fatal("ids of other kinds must be recognised")
	}
	if !cellOfOtherKind(KindRoutingTile, "47_11") {
		// 47_11 is also a coverage id: another grid kind.
		t.Fatal("coverage shares the tile pattern")
	}
	for _, id := range []string{"../47_11", "*", "N47E011.hgt", "", "global"} {
		if cellOfOtherKind(KindDEMCell, id) {
			t.Errorf("%q is a cell of no kind", id)
		}
	}
	if got := uniqueCells([]string{"a", "b", "a"}); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("uniqueCells = %v", got)
	}
}

func TestCleanup_IntermediateFilesMatchOnlyTheirPattern(t *testing.T) {
	root := t.TempDir()
	d := Dirs{OSM: filepath.Join(root, "osm"), DEM: filepath.Join(root, "dem")}
	writeFile(t, filepath.Join(d.OSM, "alpha-latest-filtered.osm.pbf"), "f")
	writeFile(t, filepath.Join(d.OSM, "alpha-latest.osm.pbf"), "s")
	writeFile(t, filepath.Join(d.OSM, "alpha-latest-filtered.osm.pbf.tmp"), "t")
	if err := os.Mkdir(filepath.Join(d.OSM, "dir-filtered.osm.pbf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(d.OSM, "alpha-latest.osm.pbf"), filepath.Join(d.OSM, "link-filtered.osm.pbf")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d.DEM, demTempSubdir, "Copernicus_DSM_COG_10_N47_00_E011_00_DEM.tif"), "tif")
	writeFile(t, filepath.Join(d.DEM, demTempSubdir, "download-1", "x.tif"), "per-call")
	writeFile(t, filepath.Join(d.DEM, "glo30", "N47E011.hgt"), "cell")

	// alpha is the source of an area: its filtered copy and the filter's
	// temporary output are filtered files, not files of an unused source.
	areas := []Area{{ID: "alpha", Kind: AreaKindCatalog, SourceIDs: []string{"alpha"}, Features: []Feature{FeatureOSMData}}}
	got, err := IntermediateFiles(d, areas, string(IntermediateFiltered))
	if err != nil || !slices.Equal(got, []string{filepath.Join(d.OSM, "alpha-latest-filtered.osm.pbf"),
		filepath.Join(d.OSM, "alpha-latest-filtered.osm.pbf.tmp")}) {
		t.Fatalf("filtered = %v, %v", got, err)
	}
	// Without the area all three files belong to the unused source alpha.
	got, err = IntermediateFiles(d, nil, string(IntermediateSource))
	if err != nil || len(got) != 3 {
		t.Fatalf("source = %v, %v", got, err)
	}
	got, err = IntermediateFiles(d, areas, string(IntermediateDEMSource))
	if err != nil || !slices.Equal(got, []string{filepath.Join(d.DEM, demTempSubdir, "Copernicus_DSM_COG_10_N47_00_E011_00_DEM.tif")}) {
		t.Fatalf("dem_source = %v, %v", got, err)
	}
	for _, k := range []string{"../osm", string(IntermediatePart)} {
		if _, err := IntermediateFiles(d, areas, k); !errors.Is(err, ErrUnknownIntermediate) {
			t.Fatalf("kind %q must be refused: %v", k, err)
		}
	}
	if got, err := IntermediateFiles(Dirs{}, areas, string(IntermediateFiltered)); err != nil || got != nil {
		t.Fatalf("unconfigured = %v, %v", got, err)
	}
}
