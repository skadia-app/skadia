package geodata

import (
	"slices"
	"testing"
)

func TestDesiredCells(t *testing.T) {
	areas := []Area{
		{ID: "b", Features: []Feature{FeatureOSMData, FeatureCoverage}, BBox: BBox{MinLon: 9.5, MinLat: 47.2, MaxLon: 10.5, MaxLat: 47.8}},
		{ID: "a", Features: []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter},
			BBox: BBox{MinLon: 10.2, MinLat: 47.1, MaxLon: 11.4, MaxLat: 47.9}},
		{ID: "c", Features: []Feature{FeatureOSMData}, BBox: BBox{MinLon: 12.1, MinLat: 47.1, MaxLon: 12.9, MaxLat: 47.9}},
		{ID: "gone", Features: []Feature{FeatureOSMData, FeatureCoverage}, RequestedOps: []Op{OpDelete},
			BBox: BBox{MinLon: 13.1, MinLat: 47.1, MaxLon: 13.9, MaxLat: 47.9}},
		{ID: "seg", Features: []Feature{FeatureRoutingBRouter}, BBox: BBox{MinLon: 14.5, MinLat: 44.5, MaxLon: 15.5, MaxLat: 45.5}},
	}

	cov := DesiredCells(areas, KindCoverageTile)
	want := map[string][]string{"47_9": {"b"}, "47_10": {"a", "b"}, "47_11": {"a"}}
	if len(cov) != len(want) {
		t.Fatalf("coverage cells = %v, want %v", cov, want)
	}
	for id, ids := range want {
		if !slices.Equal(cov[id], ids) {
			t.Fatalf("coverage cell %s areas = %v, want %v", id, cov[id], ids)
		}
	}
	if got := SortedCellIDs(cov); !slices.Equal(got, []string{"47_10", "47_11", "47_9"}) {
		t.Fatalf("SortedCellIDs = %v", got)
	}

	tiles := DesiredCells(areas, KindRoutingTile)
	if len(tiles) != 2 || !slices.Equal(tiles["47_10"], []string{"a"}) {
		t.Fatalf("routing tiles = %v", tiles)
	}
	if lm := DesiredCells(areas, KindRoutingLandmarks); len(lm) != 1 || !slices.Equal(lm[LandmarksCell], []string{"a"}) {
		t.Fatalf("landmarks = %v", lm)
	}
	if dem := DesiredCells(areas, KindDEMCell); len(dem) != 2 || !slices.Equal(dem["N47E011"], []string{"a"}) {
		t.Fatalf("dem cells = %v", dem)
	}
	segs := DesiredCells(areas, KindBRouterSegment)
	if len(segs) != 4 || !slices.Equal(segs["E10_N45"], []string{"seg"}) || !slices.Equal(segs["E15_N40"], []string{"seg"}) {
		t.Fatalf("segments = %v", segs)
	}
	if got := DesiredCells(nil, KindCoverageTile); len(got) != 0 {
		t.Fatalf("no areas: %v", got)
	}
}
