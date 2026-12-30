package handler

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

func TestGeodataCatalogEntries_RegionPresentation(t *testing.T) {
	regions := []osm.Region{
		{
			ID: "sample/child", Label: "Sample label", Name: "Sample name",
			Continent: "sample-continent", Parent: "sample-parent", Class: osm.ClassSubdivision,
			ISO: []string{"AA", "BB"}, MinLon: 1, MinLat: 2, MaxLon: 3, MaxLat: 4, SizeMB: 7,
		},
		{ID: "sample-retired", SizeMB: 9, SourceMissing: true},
	}
	areas := []geodata.Area{{ID: "sample-retired"}}
	got := geodataCatalogEntries(regions, areas, nil)
	want := []GeodataCatalogEntry{
		{
			ID: "sample/child", Label: "Sample label", Name: "Sample name",
			Continent: "sample-continent", Parent: "sample-parent", Class: osm.ClassSubdivision,
			ISO: []string{"AA", "BB"}, BBox: geodata.BBox{MinLon: 1, MinLat: 2, MaxLon: 3, MaxLat: 4}, SizeMB: 7,
		},
		{ID: "sample-retired", ISO: []string{}, SizeMB: 9, Installed: true, SourceMissing: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalogue = %#v, want %#v", got, want)
	}
}

func TestGeodataCatalogEntries_RememberedSizes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bytes *int64
		want  int
	}{
		{name: "unknown uses hint", want: 7},
		{name: "zero uses hint", bytes: new(int64(0)), want: 7},
		{name: "negative uses hint", bytes: new(int64(-1)), want: 7},
		{name: "one byte rounds up", bytes: new(int64(1)), want: 1},
		{name: "whole MiB", bytes: new(int64(1 << 20)), want: 1},
		{name: "partial MiB rounds up", bytes: new(int64(1<<20 + 1)), want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := geodataCatalogEntries(
				[]osm.Region{{ID: "sample-region", SizeMB: 7}}, nil,
				[]geodata.Source{{ID: "sample-region", SizeBytes: tc.bytes}},
			)
			if len(got) != 1 || got[0].SizeMB != tc.want {
				t.Fatalf("catalogue = %#v, want one entry of %d MiB", got, tc.want)
			}
		})
	}
}

func TestGeodataCatalogEntries_MatchesSizesByRegionID(t *testing.T) {
	regions := []osm.Region{
		{ID: "sample-first", SizeMB: 7},
		{ID: "sample-without-source", SizeMB: 9},
		{ID: "sample-last", SizeMB: 11},
	}
	sources := []geodata.Source{
		{ID: "sample-last", SizeBytes: new(int64(2 << 20))},
		{ID: "sample-first", SizeBytes: new(int64(1 << 20))},
	}
	got := geodataCatalogEntries(regions, nil, sources)
	want := []GeodataCatalogEntry{
		{ID: "sample-first", ISO: []string{}, SizeMB: 1},
		{ID: "sample-without-source", ISO: []string{}, SizeMB: 9},
		{ID: "sample-last", ISO: []string{}, SizeMB: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalogue = %#v, want %#v", got, want)
	}
}

func TestGeodataUserCatalogEntries_AreaFeatures(t *testing.T) {
	regions := []osm.Region{
		{
			ID: "sample-active", Label: "Sample label", Name: "Sample name",
			Continent: "sample-continent", Parent: "sample-parent", Class: osm.ClassSubdivision,
			ISO: []string{"AA"}, MinLon: 1, MinLat: 2, MaxLon: 3, MaxLat: 4,
		},
		{ID: "sample-retired", SourceMissing: true},
		{ID: "sample-removing"},
		{ID: "sample-new"},
		{ID: "sample-empty"},
	}
	features := []geodata.Feature{geodata.FeatureCoverage, geodata.FeatureOSMData, geodata.FeatureOSMData}
	originalFeatures := slices.Clone(features)
	areas := []geodata.Area{
		{ID: "sample-active", Features: features},
		{ID: "sample-retired", Features: []geodata.Feature{geodata.FeatureElevation}},
		{ID: "sample-removing", Features: []geodata.Feature{geodata.FeatureElevation}, RequestedOps: []geodata.Op{geodata.OpDelete}},
		{ID: "sample-empty"},
	}
	got := geodataUserCatalogEntries(regions, areas)
	want := []GeodataUserCatalogEntry{
		{
			ID: "sample-active", Label: "Sample label", Name: "Sample name",
			Continent: "sample-continent", Parent: "sample-parent", Class: osm.ClassSubdivision,
			ISO: []string{"AA"}, BBox: geodata.BBox{MinLon: 1, MinLat: 2, MaxLon: 3, MaxLat: 4},
			Installed: true, AreaFeatures: []string{"osm_data", "coverage"},
		},
		{ID: "sample-removing", ISO: []string{}, Installed: true, AreaFeatures: []string{}},
		{ID: "sample-new", ISO: []string{}, AreaFeatures: []string{}},
		{ID: "sample-empty", ISO: []string{}, Installed: true, AreaFeatures: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalogue = %#v, want %#v", got, want)
	}
	if !slices.Equal(features, originalFeatures) {
		t.Fatalf("input features changed: %v", features)
	}
}

func TestGeodataCatalogEntries_EmptyJSONArrays(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{name: "empty catalogue", value: geodataCatalogEntries(nil, nil, nil), want: "[]"},
		{name: "empty user catalogue", value: geodataUserCatalogEntries(nil, nil), want: "[]"},
		{
			name: "catalogue ISO", value: geodataCatalogEntries([]osm.Region{{ID: "sample"}}, nil, nil),
			want: `[{"id":"sample","label":"","name":"","continent":"","parent":"","class":"","iso":[],"bbox":{"min_lon":0,"min_lat":0,"max_lon":0,"max_lat":0},"size_mb":0,"installed":false,"source_missing":false}]`,
		},
		{
			name: "user ISO and features", value: geodataUserCatalogEntries([]osm.Region{{ID: "sample"}}, nil),
			want: `[{"id":"sample","label":"","name":"","continent":"","parent":"","class":"","iso":[],"bbox":{"min_lon":0,"min_lat":0,"max_lon":0,"max_lat":0},"installed":false,"area_features":[]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("JSON = %s, want %s", data, tc.want)
			}
		})
	}
}
