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
	for _, tc := range []struct {
		name string
		area Area
		arts map[CellKind]map[string]Artifact
		want []Feature
	}{
		{"everything in place, coverage older than the map data", base(nil), allDEM(ArtifactPresent), all},
		{"empty cells count as in place", base(nil), allDEM(ArtifactEmpty), all},
		{"reimport and refresh pending keep the map data", base(func(a *Area) {
			a.RequestedOps = []Op{OpReimport, OpRebuild}
			a.LastError = &ErrorInfo{Code: CodeStepFailed, Step: string(StepOSMImport)}
		}), allDEM(ArtifactPresent), all},
		{"never imported", base(func(a *Area) {
			a.OSMGeneration = 0
			a.DerivedGeneration = nil
		}), allDEM(ArtifactPresent), []Feature{FeatureElevation}},
		{"removal of the map data pending", base(func(a *Area) { a.RequestedOps = []Op{OpRemoveOSM} }),
			allDEM(ArtifactPresent), []Feature{FeatureElevation, FeatureCoverage}},
		{"a failed cell", base(nil), allDEM(ArtifactFailed), []Feature{FeatureOSMData, FeatureCoverage}},
		{"no cell rows", base(nil), nil, []Feature{FeatureOSMData, FeatureCoverage}},
		{"deletion pending", base(func(a *Area) { a.RequestedOps = []Op{OpDelete} }), allDEM(ArtifactPresent), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AvailableFeatures(tc.area, tc.arts); !slices.Equal(got, tc.want) {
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
