package geodata

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

func presentRow(kind CellKind, cell string, size int64, origin string) Artifact {
	o := origin
	return Artifact{Kind: kind, Cell: cell, State: ArtifactPresent, Origin: &o, SizeBytes: &size}
}

func unassignedOf(t *testing.T, got []UnassignedKind, kind CellKind) []UnassignedGroup {
	t.Helper()
	for _, k := range got {
		if k.Kind == kind {
			return k.Groups
		}
	}
	t.Fatalf("kind %s missing in %+v", kind, got)
	return nil
}

func TestUnassignedGroups(t *testing.T) {
	areas := []Area{
		// Desires routing tiles 47_10 and 47_11.
		{ID: "a", Features: []Feature{FeatureOSMData, FeatureRoutingBadRouter},
			BBox: BBox{MinLon: 10.2, MinLat: 47.1, MaxLon: 11.4, MaxLat: 47.9}},
		// Pending deletion: desires nothing.
		{ID: "gone", Features: []Feature{FeatureOSMData, FeatureRoutingBadRouter}, RequestedOps: []Op{OpDelete},
			BBox: BBox{MinLon: 20.1, MinLat: 40.1, MaxLon: 20.9, MaxLat: 40.9}},
	}
	arts := []Artifact{
		presentRow(KindRoutingTile, "47_10", 100, OriginBuild), // desired
		presentRow(KindRoutingTile, "47_11", 100, OriginBuild), // desired
		// Group 1: 47_12 touches 48_13 diagonally only (8-connected), 48_14
		// beside it; 47_12 is also beside the desired 47_11 (not listed).
		presentRow(KindRoutingTile, "47_12", 10, OriginBuild),
		presentRow(KindRoutingTile, "48_13", 20, OriginAdopted),
		presentRow(KindRoutingTile, "48_14", 30, OriginBuild),
		// Group 2: one cell two degrees away, bigger.
		presentRow(KindRoutingTile, "50_13", 500, OriginBuild),
		// Group 3: the cells of the area pending deletion.
		presentRow(KindRoutingTile, "40_20", 5, OriginBuild),
		// Not listed: empty and failed rows have no file.
		{Kind: KindRoutingTile, Cell: "30_5", State: ArtifactEmpty},
		{Kind: KindRoutingTile, Cell: "30_6", State: ArtifactFailed},
		// Not listed: an invalid id.
		presentRow(KindRoutingTile, "07_5", 1, OriginBuild),
		// Negative coordinates and a 5° grid.
		presentRow(KindBRouterSegment, "W5_S5", 7, OriginDownload),
		presentRow(KindBRouterSegment, "E0_N0", 8, OriginDownload),
		presentRow(KindBRouterSegment, "E10_N0", 9, OriginDownload),
		// Landmarks are never listed.
		presentRow(KindRoutingLandmarks, LandmarksCell, 1, OriginBuild),
	}
	got := UnassignedGroups(arts, areas)
	if len(got) != len(UnassignedCellKinds) {
		t.Fatalf("kinds = %+v", got)
	}
	for i, k := range got {
		if k.Kind != UnassignedCellKinds[i] || k.Groups == nil {
			t.Fatalf("kind %d = %+v", i, k)
		}
	}
	if g := unassignedOf(t, got, KindDEMCell); len(g) != 0 {
		t.Fatalf("dem groups = %+v", g)
	}

	tiles := unassignedOf(t, got, KindRoutingTile)
	if len(tiles) != 3 {
		t.Fatalf("tile groups = %+v", tiles)
	}
	if !slices.Equal(tiles[0].Cells, []string{"50_13"}) || tiles[0].Bytes != 500 || tiles[0].Adopted {
		t.Fatalf("largest group = %+v", tiles[0])
	}
	g := tiles[1]
	if !slices.Equal(g.Cells, []string{"47_12", "48_13", "48_14"}) || g.Bytes != 60 || !g.Adopted {
		t.Fatalf("connected group = %+v", g)
	}
	if g.BBox != (BBox{MinLon: 12, MinLat: 47, MaxLon: 15, MaxLat: 49}) {
		t.Fatalf("connected group bbox = %+v", g.BBox)
	}
	if !slices.Equal(tiles[2].Cells, []string{"40_20"}) || tiles[2].Adopted {
		t.Fatalf("deleted area's group = %+v", tiles[2])
	}

	segs := unassignedOf(t, got, KindBRouterSegment)
	if len(segs) != 2 {
		t.Fatalf("segment groups = %+v", segs)
	}
	// W5_S5 and E0_N0 touch diagonally; E10_N0 is one segment apart.
	if !slices.Equal(segs[0].Cells, []string{"W5_S5", "E0_N0"}) || segs[0].Bytes != 15 ||
		segs[0].BBox != (BBox{MinLon: -5, MinLat: -5, MaxLon: 5, MaxLat: 5}) {
		t.Fatalf("segment group = %+v", segs[0])
	}
	if !slices.Equal(segs[1].Cells, []string{"E10_N0"}) {
		t.Fatalf("second segment group = %+v", segs[1])
	}
}

// Groups of equal size keep the order of their first cell; cells on both
// sides of the antimeridian are not connected.
func TestUnassignedGroups_OrderAndAntimeridian(t *testing.T) {
	arts := []Artifact{
		presentRow(KindCoverageTile, "10_179", 1, OriginBuild),
		presentRow(KindCoverageTile, "10_-180", 1, OriginBuild),
		presentRow(KindCoverageTile, "-3_0", 1, OriginBuild),
	}
	got := unassignedOf(t, UnassignedGroups(arts, nil), KindCoverageTile)
	var firsts []string
	for _, g := range got {
		firsts = append(firsts, g.Cells[0])
	}
	if !slices.Equal(firsts, []string{"-3_0", "10_-180", "10_179"}) {
		t.Fatalf("groups = %v", firsts)
	}
}

func TestListIntermediate(t *testing.T) {
	d := inventoryTestDirs(t)
	osmFile := func(name string, size int) { writeGridFile(t, filepath.Join(d.OSM, name), size) }
	osmFile("used-latest.osm.pbf", 100)              // referenced: not listed
	osmFile("orphan-latest.osm.pbf", 200)            // source
	osmFile("maponly-latest.osm.pbf", 8)             // listed by a map-only area only: source
	osmFile("Bad_Name-latest.osm.pbf", 1)            // not an id: not listed
	osmFile("area-0000abcd-latest.osm.pbf", 50)      // extract of a rectangle
	osmFile("area-0000abcd-latest.osm.pbf.tmp", 5)   // extract being written
	osmFile("used-latest-filtered.osm.pbf", 40)      // filtered
	osmFile("orphan-latest-filtered.osm.pbf.tmp", 4) // of the unused source: source
	osmFile("used-latest.osm.pbf.part", 30)          // download
	osmFile("used-latest-patched.osm.pbf", 20)       // update output
	osmFile("brouter-merged.osm.pbf", 60)            // leftover of the earlier segment build
	osmFile("import-ready.osm.pbf", 1)               // not listed
	writeGridFile(t, filepath.Join(d.OSM, extractWorkPrefix+"area-0000abcd", "p1.pbf"), 7)
	writeGridFile(t, filepath.Join(d.OSM, ".osm-patch-123", "diff.osc.gz"), 3)
	writeGridFile(t, filepath.Join(d.OSM, "other-dir", "x"), 3) // not listed
	if err := os.Symlink(filepath.Join(d.OSM, "orphan-latest.osm.pbf"), filepath.Join(d.OSM, "link-latest.osm.pbf")); err != nil {
		t.Fatal(err)
	}
	writeGridFile(t, filepath.Join(d.BRouter, "E10_N45.rd5"), 1) // a cell: not listed
	writeGridFile(t, filepath.Join(d.BRouter, "E10_N45.rd5.tmp"), 9)
	writeGridFile(t, filepath.Join(d.BRouter, osm.SegmentBuildWorkPrefix+"E10_N45-123", "output", "x.rd5"), 11)
	writeGridFile(t, filepath.Join(d.BRouter, segmentWorkDir, "x.rd5"), 1) // leftover of the earlier segment build
	writeGridFile(t, filepath.Join(d.BRouter, osm.SegmentBuildWorkPrefix+"E10_N45-123", "merged.osm.pbf"), 6)
	writeGridFile(t, filepath.Join(d.Coverage, coverage.LayerForest, "47_11.bin"), 1) // a cell: not listed
	writeGridFile(t, filepath.Join(d.Coverage, coverage.LayerForest, ".47_11.bin.123.tmp"), 6)
	writeGridFile(t, filepath.Join(d.Coverage, "_traffic_roads", ".47_11.bin.456.tmp"), 8)
	writeGridFile(t, filepath.Join(d.DEM, demTempSubdir, "Copernicus_DSM_COG_10_N47_00_E011_00_DEM.tif"), 300)
	writeGridFile(t, filepath.Join(d.DEM, demTempSubdir, "B.TIF"), 1)
	writeGridFile(t, filepath.Join(d.DEM, demTempSubdir, "download-42", "x.tif"), 2)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_11.bin"), 1) // a cell: not listed
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_11.bin.tmp"), 13)
	writeGridFile(t, filepath.Join(d.Routing, "landmark_checkpoint_S0_L03.bin"), 17)
	writeGridFile(t, filepath.Join(d.Routing, "lm_ckpt_123.tmp"), 19)

	areas := []Area{
		{ID: "used", Kind: AreaKindCatalog, SourceIDs: []string{"used"}, Features: []Feature{FeatureOSMData}},
		{ID: "area-0000abcd", Kind: AreaKindBBox, SourceIDs: []string{"used"}, Features: []Feature{FeatureOSMData}},
		{ID: "maponly", Kind: AreaKindCatalog, SourceIDs: []string{"maponly"}, Features: []Feature{FeatureOfflineMap}},
	}
	files := ListIntermediate(d, areas)
	names := func(k IntermediateKind) []string {
		var out []string
		for _, f := range files[k] {
			out = append(out, filepath.Base(f.Path))
		}
		return out
	}
	want := map[IntermediateKind][]string{
		IntermediateSource:             {"maponly-latest.osm.pbf", "orphan-latest-filtered.osm.pbf.tmp", "orphan-latest.osm.pbf"},
		IntermediateFiltered:           {"used-latest-filtered.osm.pbf"},
		IntermediateExtract:            {extractWorkPrefix + "area-0000abcd", "area-0000abcd-latest.osm.pbf", "area-0000abcd-latest.osm.pbf.tmp"},
		IntermediatePart:               {"E10_N45.rd5.tmp", "download-42", "used-latest.osm.pbf.part"},
		IntermediatePatched:            {".osm-patch-123", "used-latest-patched.osm.pbf"},
		IntermediateSegmentBuild:       {"brouter-merged.osm.pbf", segmentWorkDir, osm.SegmentBuildWorkPrefix + "E10_N45-123"},
		IntermediateLandmarkCheckpoint: {"landmark_checkpoint_S0_L03.bin", "lm_ckpt_123.tmp"},
		IntermediateTileTemp:           {".47_11.bin.123.tmp", ".47_11.bin.456.tmp", "tile_47_11.bin.tmp"},
		IntermediateDEMSource:          {"B.TIF", "Copernicus_DSM_COG_10_N47_00_E011_00_DEM.tif"},
	}
	for _, k := range AllIntermediateKinds {
		got := names(k)
		slices.Sort(got)
		w := slices.Clone(want[k])
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s = %v, want %v", k, got, w)
		}
	}

	sum := SummarizeIntermediate(files)
	if len(sum) != len(AllIntermediateKinds) {
		t.Fatalf("summary = %+v", sum)
	}
	byKind := map[IntermediateKind]StorageIntermediate{}
	for _, s := range sum {
		byKind[s.Kind] = s
	}
	checks := map[IntermediateKind]StorageIntermediate{
		IntermediateSource:             {Count: 3, Bytes: 212, Deletable: true},
		IntermediateFiltered:           {Count: 1, Bytes: 40, Deletable: true},
		IntermediateExtract:            {Count: 3, Bytes: 62},
		IntermediatePart:               {Count: 3, Bytes: 41},
		IntermediatePatched:            {Count: 2, Bytes: 23},
		IntermediateSegmentBuild:       {Count: 3, Bytes: 78},
		IntermediateLandmarkCheckpoint: {Count: 2, Bytes: 36},
		IntermediateTileTemp:           {Count: 3, Bytes: 27},
		IntermediateDEMSource:          {Count: 2, Bytes: 301, Deletable: true},
	}
	for k, w := range checks {
		w.Kind = k
		if byKind[k] != w {
			t.Errorf("summary %s = %+v, want %+v", k, byKind[k], w)
		}
	}

	// Without areas every source file is intermediate, with the files
	// beside it; unconfigured directories list nothing.
	files = ListIntermediate(Dirs{OSM: d.OSM}, nil)
	got := names(IntermediateSource)
	slices.Sort(got)
	if want := []string{"area-0000abcd-latest.osm.pbf", "area-0000abcd-latest.osm.pbf.tmp", "maponly-latest.osm.pbf", "orphan-latest-filtered.osm.pbf.tmp",
		"orphan-latest.osm.pbf", "used-latest-filtered.osm.pbf", "used-latest-patched.osm.pbf", "used-latest.osm.pbf",
		"used-latest.osm.pbf.part"}; !slices.Equal(got, want) {
		t.Fatalf("sources without areas = %v, want %v", got, want)
	}
	if len(files[IntermediateDEMSource]) != 0 || len(files[IntermediateTileTemp]) != 0 {
		t.Fatalf("unconfigured dirs listed: %+v", files)
	}
	if got := SummarizeIntermediate(ListIntermediate(Dirs{}, nil)); len(got) != len(AllIntermediateKinds) || got[0].Count != 0 {
		t.Fatalf("empty summary = %+v", got)
	}
}

// A group names the cells with a pending cleanup request and the time of the
// earliest; a group without requests has an empty list and no time.
func TestUnassignedGroups_CleanupRequested(t *testing.T) {
	early := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	a, b, c := presentRow(KindRoutingTile, "60_10", 1, OriginBuild), presentRow(KindRoutingTile, "60_11", 1, OriginBuild),
		presentRow(KindRoutingTile, "60_12", 1, OriginBuild)
	b.CleanupRequestedAt, c.CleanupRequestedAt = &late, &early
	other := presentRow(KindRoutingTile, "10_10", 1, OriginBuild)
	tiles := unassignedOf(t, UnassignedGroups([]Artifact{a, b, c, other}, nil), KindRoutingTile)
	if len(tiles) != 2 {
		t.Fatalf("groups = %+v", tiles)
	}
	g := tiles[0] // the larger group
	if !slices.Equal(g.Cells, []string{"60_10", "60_11", "60_12"}) {
		t.Fatalf("group = %+v", g)
	}
	if !slices.Equal(g.CleanupRequested, []string{"60_11", "60_12"}) || g.CleanupRequestedAt == nil ||
		!g.CleanupRequestedAt.Equal(early) {
		t.Fatalf("requests of the group = %v %v", g.CleanupRequested, g.CleanupRequestedAt)
	}
	if none := tiles[1]; none.CleanupRequested == nil || len(none.CleanupRequested) != 0 || none.CleanupRequestedAt != nil {
		t.Fatalf("group without requests = %+v", none)
	}
}
