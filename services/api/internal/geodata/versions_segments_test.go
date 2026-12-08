package geodata

import "testing"

// The segment build reads source files, not the tables: an area whose
// removal is pending feeds no segment (its file may be gone already), while
// it still feeds the coverage and routing tiles around it until its rows
// leave the tables.
func TestInputAreas_SegmentsSkipPendingRemovals(t *testing.T) {
	b := BBox{MinLon: 10.2, MinLat: 47.2, MaxLon: 10.8, MaxLat: 47.8}
	keep := testVersionArea("keep", 1, b)
	deleting := testVersionArea("deleting", 2, b)
	deleting.RequestedOps = []Op{OpDelete}
	removing := testVersionArea("removing", 2, b)
	removing.Features = []Feature{FeatureElevation} // remove_osm takes osm_data out at once
	removing.RequestedOps = []Op{OpRemoveOSM}
	areas := []Area{keep, deleting, removing}

	seg := Cell{Kind: KindBRouterSegment, Lat: 45, Lon: 10}
	if got := InputAreas(seg, areas); len(got) != 1 || got[0].ID != "keep" {
		t.Fatalf("segment input areas = %v, want [keep]", got)
	}
	tile := Cell{Kind: KindRoutingTile, Lat: 47, Lon: 10}
	if got := InputAreas(tile, areas); len(got) != 3 {
		t.Fatalf("tile input areas = %v, want all three", got)
	}

	// The segment's version does not change when the removal completes.
	env := VersionEnv{Mode: BRouterModeBuild, Dirs: Dirs{DEM: t.TempDir()}}
	before := mustVersion(t, env, KindBRouterSegment, seg.ID(), areas)
	removed := removing
	removed.RequestedOps, removed.OSMGeneration = nil, 0
	if v := mustVersion(t, env, KindBRouterSegment, seg.ID(), []Area{keep, removed}); v != before {
		t.Fatal("the completed removal changed the segment's version")
	}
}
