package geodata

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func testVersionArea(id string, gen int64, b BBox, fs ...Feature) Area {
	return Area{ID: id, OSMGeneration: gen, BBox: b, Features: append([]Feature{FeatureOSMData}, fs...),
		DerivedGeneration: map[Feature]int64{}}
}

// mustVersion computes the version of one cell; kinds used here read no
// database (nil Querier).
func mustVersion(t *testing.T, env VersionEnv, kind CellKind, cell string, areas []Area) string {
	t.Helper()
	got, err := InputVersions(context.Background(), nil, env, kind, []string{cell}, areas)
	if err != nil {
		t.Fatalf("InputVersions(%s %s): %v", kind, cell, err)
	}
	v, ok := got[cell]
	if !ok || len(v) != 64 {
		t.Fatalf("InputVersions(%s %s) = %v", kind, cell, got)
	}
	return v
}

func TestInputAreas(t *testing.T) {
	inside := testVersionArea("in", 1, BBox{MinLon: 10.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8})
	neighbour := testVersionArea("nb", 1, BBox{MinLon: 11.2, MinLat: 48.2, MaxLon: 11.8, MaxLat: 48.8})
	touching := testVersionArea("touch", 1, BBox{MinLon: 12, MinLat: 47, MaxLon: 12.5, MaxLat: 47.5})
	far := testVersionArea("far", 1, BBox{MinLon: 13.2, MinLat: 47.2, MaxLon: 13.8, MaxLat: 47.8})
	never := testVersionArea("never", 0, BBox{MinLon: 10.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8})
	noOSM := Area{ID: "no-osm", OSMGeneration: 3, Features: []Feature{FeatureElevation},
		BBox: BBox{MinLon: 10.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8}}
	areas := []Area{far, touching, never, noOSM, neighbour, inside}

	ids := func(as []Area) []string {
		out := make([]string, len(as))
		for i, a := range as {
			out[i] = a.ID
		}
		return out
	}
	tile := Cell{Kind: KindRoutingTile, Lat: 47, Lon: 10}
	if got := ids(InputAreas(tile, areas)); len(got) != 2 || got[0] != "in" || got[1] != "nb" {
		t.Fatalf("tile input areas = %v, want [in nb]", got)
	}
	seg := Cell{Kind: KindBRouterSegment, Lat: 45, Lon: 5}
	nearSeg := testVersionArea("near", 1, BBox{MinLon: 10.05, MinLat: 46, MaxLon: 10.5, MaxLat: 46.5})
	beyond := testVersionArea("beyond", 1, BBox{MinLon: 10.2, MinLat: 46, MaxLon: 10.5, MaxLat: 46.5})
	if got := ids(InputAreas(seg, []Area{beyond, nearSeg})); len(got) != 1 || got[0] != "near" {
		t.Fatalf("segment input areas = %v, want [near]", got)
	}
	if got := InputAreas(Cell{Kind: KindDEMCell, Lat: 47, Lon: 10}, areas); got != nil {
		t.Fatalf("dem input areas = %v", got)
	}
}

// An area whose removal is pending keeps feeding the cells around it until
// the removal ran: its rows are still in the tables, so a neighbour built in
// between reads them. Only the reset generation (or the deleted area) takes
// it out, which makes that neighbour outdated.
func TestInputAreas_PendingRemovalStaysUntilRemoved(t *testing.T) {
	env := VersionEnv{}
	b := BBox{MinLon: 10.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8}
	nbBox := BBox{MinLon: 11.2, MinLat: 47.2, MaxLon: 11.8, MaxLat: 47.8}
	nb := testVersionArea("nb", 1, nbBox, FeatureCoverage)
	gone := testVersionArea("gone", 2, b)
	before := mustVersion(t, env, KindCoverageTile, "47_11", []Area{nb, gone})

	// remove_osm takes osm_data out of the features at once.
	removing := gone
	removing.Features = []Feature{FeatureElevation}
	removing.RequestedOps = []Op{OpRemoveOSM}
	tile := Cell{Kind: KindCoverageTile, Lat: 47, Lon: 11}
	if got := InputAreas(tile, []Area{nb, removing}); len(got) != 2 {
		t.Fatalf("input areas while the removal is pending = %v", got)
	}
	if v := mustVersion(t, env, KindCoverageTile, "47_11", []Area{nb, removing}); v != before {
		t.Fatal("a pending removal changed the neighbour's version before the rows left the tables")
	}
	deleting := gone
	deleting.RequestedOps = []Op{OpDelete}
	if v := mustVersion(t, env, KindCoverageTile, "47_11", []Area{nb, deleting}); v != before {
		t.Fatal("a pending delete changed the neighbour's version before the rows left the tables")
	}

	// The removal step resets the generation: the neighbour is outdated.
	removed := removing
	removed.RequestedOps = nil
	removed.OSMGeneration = 0
	if got := InputAreas(tile, []Area{nb, removed}); len(got) != 1 || got[0].ID != "nb" {
		t.Fatalf("input areas after the removal = %v", got)
	}
	if v := mustVersion(t, env, KindCoverageTile, "47_11", []Area{nb, removed}); v == before {
		t.Fatal("the removal left the neighbour's version unchanged")
	}
	// Without map data and without a pending removal an area feeds nothing.
	stray := removing
	stray.RequestedOps = nil
	if got := InputAreas(tile, []Area{nb, stray}); len(got) != 1 {
		t.Fatalf("input areas with an area without map data = %v", got)
	}
}

func TestInputVersions_Coverage(t *testing.T) {
	env := VersionEnv{}
	b := BBox{MinLon: 10.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8}
	nbBox := BBox{MinLon: 11.2, MinLat: 47.2, MaxLon: 11.8, MaxLat: 47.8}
	farBox := BBox{MinLon: 13.2, MinLat: 47.2, MaxLon: 13.8, MaxLat: 47.8}
	base := []Area{testVersionArea("a", 2, b, FeatureCoverage), testVersionArea("nb", 1, nbBox), testVersionArea("far", 1, farBox)}
	v0 := mustVersion(t, env, KindCoverageTile, "47_10", base)
	if v := mustVersion(t, env, KindCoverageTile, "47_10", base); v != v0 {
		t.Fatal("version not stable")
	}
	// Order of the areas does not matter.
	if v := mustVersion(t, env, KindCoverageTile, "47_10", []Area{base[2], base[1], base[0]}); v != v0 {
		t.Fatal("version depends on area order")
	}

	changed := func(name string, areas []Area, want bool) {
		t.Helper()
		if got := mustVersion(t, env, KindCoverageTile, "47_10", areas) != v0; got != want {
			t.Fatalf("%s: version changed = %v, want %v", name, got, want)
		}
	}
	changed("own import", []Area{testVersionArea("a", 3, b, FeatureCoverage), base[1], base[2]}, true)
	changed("neighbour import", []Area{base[0], testVersionArea("nb", 2, nbBox), base[2]}, true)
	changed("far import", []Area{base[0], base[1], testVersionArea("far", 2, farBox)}, false)
	changed("neighbour removed", []Area{base[0], base[2]}, true)
	changed("new area without import", append(base, testVersionArea("new", 0, b)), false)
	changed("derived generation", []Area{func() Area { a := base[0]; a.DerivedGeneration = map[Feature]int64{FeatureCoverage: 2}; return a }(), base[1], base[2]}, false)

	old := BuildVersion[KindCoverageTile]
	BuildVersion[KindCoverageTile] = old + 1
	t.Cleanup(func() { BuildVersion[KindCoverageTile] = old })
	changed("build version", base, true)
}

func TestInputVersions_DEMAndSegmentDownload(t *testing.T) {
	v := mustVersion(t, VersionEnv{}, KindDEMCell, "N47E010", nil)
	if w := mustVersion(t, VersionEnv{}, KindDEMCell, "N47E010", []Area{testVersionArea("a", 4, BBox{MinLon: 10, MinLat: 47, MaxLon: 11, MaxLat: 48})}); w != v {
		t.Fatal("dem version depends on areas")
	}
	got, err := InputVersions(context.Background(), nil, VersionEnv{Mode: BRouterModeDownload}, KindBRouterSegment, []string{"E10_N45"}, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("download mode segment versions = %v, %v; want none", got, err)
	}
	if _, err := InputVersions(context.Background(), nil, VersionEnv{}, KindCoverageTile, []string{"../47_10"}, nil); err == nil {
		t.Fatal("invalid cell accepted")
	}
}

func writeVersionFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInputVersions_SegmentBuild(t *testing.T) {
	base := t.TempDir()
	env := VersionEnv{
		Dirs:        Dirs{DEM: filepath.Join(base, "dem")},
		ProfilesDir: filepath.Join(base, "profiles"),
		BRouterJar:  filepath.Join(base, "brouter.jar"),
		Mode:        BRouterModeBuild,
	}
	for _, f := range segmentProfileFiles {
		writeVersionFile(t, filepath.Join(env.ProfilesDir, f), f+" v1")
	}
	writeVersionFile(t, env.BRouterJar, "jar v1")
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "glo30", "N47E012.hgt"), "hgt")

	seq := int64(100)
	ts := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	area := testVersionArea("a", 2, BBox{MinLon: 12.2, MinLat: 47.2, MaxLon: 12.8, MaxLat: 47.8})
	area.OSMImportedSources = map[string]ImportedSource{"a": {Sequence: &seq, SourceTimestamp: &ts}}
	areas := []Area{area}
	v0 := mustVersion(t, env, KindBRouterSegment, "E10_N45", areas)

	changed := func(name string, want bool) {
		t.Helper()
		v := mustVersion(t, env, KindBRouterSegment, "E10_N45", areas)
		if (v != v0) != want {
			t.Fatalf("%s: version changed = %v, want %v", name, v != v0, want)
		}
		v0 = v
	}
	writeVersionFile(t, filepath.Join(env.ProfilesDir, "custom.brf"), "uploaded")
	changed("unrelated profile added", false)
	writeVersionFile(t, filepath.Join(env.ProfilesDir, "trekking.brf"), "trekking v2")
	changed("build profile changed", true)
	writeVersionFile(t, filepath.Join(env.ProfilesDir, "lookups.dat"), "lookups v2")
	changed("lookup table changed", true)
	writeVersionFile(t, env.BRouterJar, "jar v2 longer")
	changed("jar changed", true)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "sonny-05", "N49E014.hgt"), "fine")
	changed("higher-resolution elevation added", true)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "sonny-1", "N48E013.hgt"), "unread")
	changed("elevation in a directory the build does not read", false)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "glo30", "N50E012.hgt"), "outside")
	changed("elevation outside the cell", false)
	seq2 := int64(101)
	areas[0].OSMImportedSources = map[string]ImportedSource{"a": {Sequence: &seq2, SourceTimestamp: &ts}}
	changed("source state", true)
	areas[0].OSMGeneration = 3
	changed("generation", true)
	if v := mustVersion(t, env, KindBRouterSegment, "E15_N45", areas); v == v0 {
		t.Fatal("another cell has the same version")
	}
}

// A snapshot reads the builder files once; its copies share the reading. An
// env without snapshot sees a changed profile at once.
func TestVersionEnv_SnapshotReadsBuilderFilesOnce(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "all.brf")
	if err := os.WriteFile(profile, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := VersionEnv{ProfilesDir: dir, Mode: BRouterModeBuild}
	snap := env.Snapshot()
	first, err := segmentBuilderFiles(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte("version 2"), 0o644); err != nil {
		t.Fatal(err)
	}
	derived := Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild}.VersionEnv(snap)
	for _, e := range []VersionEnv{snap, derived} {
		got, err := segmentBuilderFiles(e)
		if err != nil || !slices.Equal(got, first) {
			t.Fatalf("snapshot read again: %v %v, want %v", got, err, first)
		}
	}
	fresh, err := segmentBuilderFiles(env)
	if err != nil || slices.Equal(fresh, first) {
		t.Fatalf("without snapshot: %v %v, want a changed hash", fresh, err)
	}
}
