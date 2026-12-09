package geodata

import (
	"slices"
	"testing"
)

func TestAvailableFeatures(t *testing.T) {
	box := BBox{MinLon: 9.4, MinLat: 47.0, MaxLon: 9.7, MaxLat: 47.3}
	demCells := CellIDsFor(KindDEMCell, box)
	if len(demCells) == 0 {
		t.Fatal("no elevation cells for the test box")
	}
	allDEM := func(state string) map[CellKind]map[string]Artifact {
		rows := map[string]Artifact{}
		for _, c := range demCells {
			rows[c] = Artifact{Kind: KindDEMCell, Cell: c, State: state}
		}
		return map[CellKind]map[string]Artifact{KindDEMCell: rows}
	}
	base := func(edit func(*Area)) Area {
		a := Area{
			ID: "test-area", BBox: box,
			Features:          []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage},
			OSMGeneration:     2,
			DerivedGeneration: map[Feature]int64{FeatureCoverage: 1},
		}
		if edit != nil {
			edit(&a)
		}
		return a
	}
	all := []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage}
	withOffline := func(a *Area) { a.Features = append(a.Features, FeatureOfflineMap) }
	ready := map[string]bool{"test-area": true}
	for _, tc := range []struct {
		name  string
		area  Area
		arts  map[CellKind]map[string]Artifact
		ready map[string]bool
		want  []Feature
	}{
		{"everything in place, coverage older than the map data", base(nil), allDEM(ArtifactPresent), nil, all},
		{"empty cells count as in place", base(nil), allDEM(ArtifactEmpty), nil, all},
		{"reimport and refresh pending keep the map data", base(func(a *Area) {
			a.RequestedOps = []Op{OpReimport, OpRebuild}
			a.LastError = &ErrorInfo{Code: CodeStepFailed, Step: string(StepOSMImport)}
		}), allDEM(ArtifactPresent), nil, all},
		{"never imported", base(func(a *Area) {
			a.OSMGeneration = 0
			a.DerivedGeneration = nil
		}), allDEM(ArtifactPresent), nil, []Feature{FeatureElevation}},
		{"removal of the map data pending", base(func(a *Area) { a.RequestedOps = []Op{OpRemoveOSM} }),
			allDEM(ArtifactPresent), nil, []Feature{FeatureElevation, FeatureCoverage}},
		{"a failed cell", base(nil), allDEM(ArtifactFailed), nil, []Feature{FeatureOSMData, FeatureCoverage}},
		{"no cell rows", base(nil), nil, nil, []Feature{FeatureOSMData, FeatureCoverage}},
		{"deletion pending", base(func(a *Area) { a.RequestedOps = []Op{OpDelete} }), allDEM(ArtifactPresent), nil, nil},
		{"offline map served", base(withOffline), allDEM(ArtifactPresent), ready, append(slices.Clone(all), FeatureOfflineMap)},
		{"offline map not served yet", base(withOffline), allDEM(ArtifactPresent), map[string]bool{"other": true}, all},
		{"offline map without states", base(withOffline), allDEM(ArtifactPresent), nil, all},
		{"offline map of an area being deleted", base(func(a *Area) {
			withOffline(a)
			a.RequestedOps = []Op{OpDelete}
		}), allDEM(ArtifactPresent), ready, nil},
		{"map-only area served", Area{ID: "test-area", BBox: box, Features: []Feature{FeatureOfflineMap}}, nil, ready,
			[]Feature{FeatureOfflineMap}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AvailableFeatures(tc.area, tc.arts, tc.ready); !slices.Equal(got, tc.want) {
				t.Errorf("AvailableFeatures = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAvailableCellKinds(t *testing.T) {
	areas := []Area{
		{Features: []Feature{FeatureOSMData, FeatureCoverage, FeatureRoutingBadRouter}},
		{Features: []Feature{FeatureElevation, FeatureRoutingBRouter}},
		{Features: []Feature{FeatureElevation}},
	}
	got := AvailableCellKinds(areas)
	if !slices.Equal(got, []CellKind{KindDEMCell, KindBRouterSegment}) {
		t.Errorf("AvailableCellKinds = %v", got)
	}
}
