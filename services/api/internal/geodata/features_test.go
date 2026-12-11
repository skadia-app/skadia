package geodata

import (
	"errors"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestFeatureKeysMatchSettings(t *testing.T) {
	if !slices.Equal(FeatureStrings(AllFeatures), settings.GeodataFeatureKeys) {
		t.Fatalf("settings.GeodataFeatureKeys = %v, want %v", settings.GeodataFeatureKeys, FeatureStrings(AllFeatures))
	}
}

func TestFeatureTable(t *testing.T) {
	want := map[Feature]struct {
		cap, vol string
		kinds    []CellKind
	}{
		FeatureOSMData:          {capabilities.KeyOSMImport, tasks.VolumeOSM, nil},
		FeatureElevation:        {capabilities.KeyDEMCorrection, tasks.VolumeDEM, []CellKind{KindDEMCell}},
		FeatureRoutingBRouter:   {capabilities.KeyBRouterSegmentDownload, tasks.VolumeBRouter, []CellKind{KindBRouterSegment}},
		FeatureRoutingBadRouter: {capabilities.KeyRoutingTiles, tasks.VolumeRouting, []CellKind{KindRoutingTile, KindRoutingLandmarks}},
		FeatureCoverage:         {capabilities.KeyCoverage, tasks.VolumeCoverage, []CellKind{KindCoverageTile}},
		FeatureOfflineMap:       {capabilities.KeyOfflineMap, "", nil},
	}
	if len(want) != len(AllFeatures) {
		t.Fatalf("table covers %d features, AllFeatures has %d", len(want), len(AllFeatures))
	}
	for _, f := range AllFeatures {
		w := want[f]
		if f.Capability() != w.cap || f.Volume() != w.vol || !slices.Equal(f.CellKinds(), w.kinds) {
			t.Errorf("%s: cap %s vol %s kinds %v", f, f.Capability(), f.Volume(), f.CellKinds())
		}
		k, ok := f.CellKind()
		if ok != (len(w.kinds) > 0) || (ok && k != w.kinds[0]) {
			t.Errorf("%s: CellKind = %s, %v", f, k, ok)
		}
	}
}

func TestFeatureRequirements(t *testing.T) {
	got := WithRequirements([]Feature{FeatureRoutingBadRouter})
	want := []Feature{FeatureOSMData, FeatureElevation, FeatureRoutingBadRouter, FeatureCoverage}
	if !slices.Equal(got, want) {
		t.Fatalf("WithRequirements(badrouter) = %v, want %v", got, want)
	}
	if got := WithRequirements([]Feature{FeatureCoverage, FeatureRoutingBRouter}); !slices.Equal(got, []Feature{FeatureOSMData, FeatureRoutingBRouter, FeatureCoverage}) {
		t.Fatalf("WithRequirements(coverage, brouter) = %v", got)
	}
	if err := CheckRequirements(want); err != nil {
		t.Fatalf("complete set rejected: %v", err)
	}
	if err := CheckRequirements([]Feature{FeatureRoutingBRouter}); err != nil {
		t.Fatalf("brouter alone rejected: %v", err)
	}
	// A required feature cannot be removed while a dependent one is selected.
	err := CheckRequirements([]Feature{FeatureElevation, FeatureRoutingBadRouter, FeatureCoverage})
	var fe *FeatureError
	if !errors.As(err, &fe) || fe.Code != CodeRequirementMissing || fe.Feature != FeatureRoutingBadRouter || fe.Requires != FeatureOSMData {
		t.Fatalf("missing osm_data = %v", err)
	}
	err = CheckRequirements([]Feature{FeatureCoverage})
	if !errors.As(err, &fe) || fe.Feature != FeatureCoverage || fe.Requires != FeatureOSMData {
		t.Fatalf("coverage without osm_data = %v", err)
	}
}

func TestParseAndValidateFeatures(t *testing.T) {
	fs, err := ParseFeatures([]string{"coverage", "osm_data"})
	if err != nil || !slices.Equal(fs, []Feature{FeatureOSMData, FeatureCoverage}) {
		t.Fatalf("ParseFeatures = %v, %v", fs, err)
	}
	var fe *FeatureError
	for keys, code := range map[string][]string{
		CodeUnknownFeature:   {"osm_data", "maps"},
		CodeDuplicateFeature: {"osm_data", "osm_data"},
	} {
		if _, err := ParseFeatures(code); !errors.As(err, &fe) || fe.Code != keys {
			t.Errorf("ParseFeatures(%v) = %v, want %s", code, err, keys)
		}
	}
	if _, err := ValidateFeatures(nil, nil); !errors.As(err, &fe) || fe.Code != CodeNoFeature {
		t.Errorf("empty = %v", err)
	}
	core := func(c string) bool { return c == capabilities.KeyBRouterSegmentDownload }
	if fs, err := ValidateFeatures([]string{"routing_brouter"}, core); err != nil || !slices.Equal(fs, []Feature{FeatureRoutingBRouter}) {
		t.Errorf("core brouter = %v, %v", fs, err)
	}
	if _, err := ValidateFeatures([]string{"osm_data"}, core); !errors.As(err, &fe) || fe.Code != CodeFeatureNotOffered || fe.Feature != FeatureOSMData {
		t.Errorf("core osm_data = %v", err)
	}
	if got := OfferedFeatures(core); !slices.Equal(got, []Feature{FeatureRoutingBRouter}) {
		t.Errorf("offered on core = %v", got)
	}
	if !SameFeatures([]Feature{FeatureCoverage, FeatureOSMData}, []Feature{FeatureOSMData, FeatureCoverage}) {
		t.Error("SameFeatures ignores order")
	}
	if SameFeatures([]Feature{FeatureOSMData}, []Feature{FeatureOSMData, FeatureCoverage}) {
		t.Error("SameFeatures equal for different sets")
	}
	if got := VolumesFor([]Feature{FeatureCoverage, FeatureOSMData, FeatureRoutingBRouter}); !slices.Equal(got, []string{tasks.VolumeOSM, tasks.VolumeBRouter, tasks.VolumeCoverage}) {
		t.Errorf("VolumesFor = %v", got)
	}
}

// A feature without a volume (offline_map, built by its own task) adds no
// volume: an "" entry would keep geodata.reconcile from being claimed (no
// worker lists it) and every worker from adopting (VolumesFor(AllFeatures)).
func TestVolumesForSkipsFeaturesWithoutVolume(t *testing.T) {
	all := VolumesFor(AllFeatures)
	if slices.Contains(all, "") {
		t.Fatalf("VolumesFor(AllFeatures) = %q contains an empty volume", all)
	}
	want := []string{tasks.VolumeOSM, tasks.VolumeDEM, tasks.VolumeBRouter, tasks.VolumeRouting, tasks.VolumeCoverage}
	if !slices.Equal(all, want) {
		t.Fatalf("VolumesFor(AllFeatures) = %v, want %v", all, want)
	}
	if got := VolumesFor([]Feature{FeatureOfflineMap}); len(got) != 0 {
		t.Fatalf("VolumesFor(offline_map) = %q, want none", got)
	}
	if got := VolumesFor([]Feature{FeatureOfflineMap, FeatureElevation}); !slices.Equal(got, []string{tasks.VolumeDEM}) {
		t.Fatalf("VolumesFor(offline_map, elevation) = %q", got)
	}
	for _, f := range AllFeatures {
		if slices.Contains(VolumesFor([]Feature{f}), "") {
			t.Errorf("VolumesFor(%s) contains an empty volume", f)
		}
	}
	if _, ok := FeatureOfflineMap.CellKind(); ok || len(FeatureOfflineMap.CellKinds()) != 0 || len(FeatureOfflineMap.Requires()) != 0 {
		t.Fatalf("offline_map has a grid or requirements: %v %v", FeatureOfflineMap.CellKinds(), FeatureOfflineMap.Requires())
	}
}

func TestDefaultsAndPresets(t *testing.T) {
	// Every feature except offline_map: a new area gets no offline map
	// unless an admin makes it part of the server standard.
	d, err := ParseDefaults(settings.DefaultGeodataDefaults, nil)
	if err != nil || !d.AutoUpdate || !slices.Equal(d.Features, withoutOfflineMap(AllFeatures)) {
		t.Fatalf("built-in default = %+v, %v", d, err)
	}
	d, err = ParseDefaults(`{"features":["offline_map"],"auto_update":true}`, nil)
	if err != nil || !slices.Equal(d.Features, []Feature{FeatureOfflineMap}) {
		t.Fatalf("map-only default = %+v, %v", d, err)
	}
	// Requirements are added.
	d, err = ParseDefaults(`{"features":["routing_badrouter"],"auto_update":false}`, nil)
	if err != nil || d.AutoUpdate || !slices.Equal(d.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureRoutingBadRouter, FeatureCoverage}) {
		t.Fatalf("closed default = %+v, %v", d, err)
	}
	// A feature that is not offered drops the features that need it.
	offered := []Feature{FeatureOSMData, FeatureElevation, FeatureRoutingBRouter, FeatureRoutingBadRouter}
	d, err = ParseDefaults(settings.DefaultGeodataDefaults, offered)
	if err != nil || !slices.Equal(d.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureRoutingBRouter}) {
		t.Fatalf("restricted default = %+v, %v", d, err)
	}
	if _, err := ParseDefaults(`{"features":["maps"],"auto_update":true}`, nil); err == nil {
		t.Fatal("unknown feature accepted")
	}
	if got := ReadDefaults(nil, []Feature{FeatureRoutingBRouter}); !slices.Equal(got.Features, []Feature{FeatureRoutingBRouter}) || !got.AutoUpdate {
		t.Fatalf("ReadDefaults(nil) = %+v", got)
	}

	presets := Presets(Defaults{Features: AllFeatures, AutoUpdate: true}, []Feature{FeatureOSMData, FeatureElevation, FeatureRoutingBRouter})
	if len(presets) != 3 {
		t.Fatalf("presets = %+v", presets)
	}
	all, analysis, routing := presets[0], presets[1], presets[2]
	if all.Key != PresetAll || !slices.Equal(all.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureRoutingBRouter}) || all.AutoUpdate == nil || !*all.AutoUpdate {
		t.Errorf("all = %+v", all)
	}
	if analysis.Key != PresetAnalysis || !slices.Equal(analysis.Features, []Feature{FeatureOSMData, FeatureElevation}) || analysis.AutoUpdate == nil || *analysis.AutoUpdate {
		t.Errorf("analysis = %+v", analysis)
	}
	if routing.Key != PresetRouting || !slices.Equal(routing.Features, []Feature{FeatureRoutingBRouter}) || routing.AutoUpdate != nil {
		t.Errorf("routing = %+v", routing)
	}
}
