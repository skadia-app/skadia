package handler

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

func TestElevationAreasKeepsAreasThatWantElevation(t *testing.T) {
	areas := []geodata.Area{
		{ID: "with-elevation", Features: []geodata.Feature{geodata.FeatureOSMData, geodata.FeatureElevation}},
		{ID: "map-only", Features: []geodata.Feature{geodata.FeatureOSMData}},
		{ID: "deleting", Features: []geodata.Feature{geodata.FeatureElevation}, RequestedOps: []geodata.Op{geodata.OpDelete}},
	}
	var ids []string
	for _, a := range elevationAreas(areas) {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, []string{"with-elevation"}) {
		t.Fatalf("elevation areas = %v, want [with-elevation]", ids)
	}
	if len(areas) != 3 || areas[1].ID != "map-only" {
		t.Fatal("elevationAreas changed its input")
	}
}

func TestElevationAreaStatus(t *testing.T) {
	areas := []geodata.Area{
		// Cells N10E020, N10E021, N11E020, N11E021.
		{ID: "first", Label: "First", BBox: geodata.BBox{MinLat: 10.5, MinLon: 20.5, MaxLat: 11.5, MaxLon: 21.5}},
		// Cell N11E021, shared with the first area.
		{ID: "second", BBox: geodata.BBox{MinLat: 11.2, MinLon: 21.2, MaxLat: 11.8, MaxLon: 21.8}},
	}
	hgtDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hgtDir, "N10E020.hgt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("without manifest", func(t *testing.T) {
		status, missing := elevationAreaStatus(areas, hgtDir)
		want := []dem.RegionDEMStatus{
			{ID: "first", Label: "First", TilesNeeded: -1, TilesPresent: 1},
			{ID: "second", Label: "second", TilesNeeded: -1, TilesPresent: 0},
		}
		if !slices.Equal(status, want) || missing != -1 {
			t.Fatalf("status = %+v missing = %d, want %+v and -1", status, missing, want)
		}
	})

	t.Run("with manifest", func(t *testing.T) {
		ts := dem.LoadTileStatus(hgtDir)
		ts.Set("N10E020.hgt", "land")
		ts.Set("N10E021.hgt", "land")
		ts.Set("N11E020.hgt", "ocean")
		ts.Set("N11E021.hgt", "land")
		if err := ts.Save(); err != nil {
			t.Fatal(err)
		}
		status, missing := elevationAreaStatus(areas, hgtDir)
		want := []dem.RegionDEMStatus{
			{ID: "first", Label: "First", TilesNeeded: 3, TilesPresent: 1},
			{ID: "second", Label: "second", TilesNeeded: 1, TilesPresent: 0},
		}
		if !slices.Equal(status, want) || missing != 2 {
			t.Fatalf("status = %+v missing = %d, want %+v and 2", status, missing, want)
		}
	})

	t.Run("no areas", func(t *testing.T) {
		status, _ := elevationAreaStatus(nil, hgtDir)
		if status == nil || len(status) != 0 {
			t.Fatalf("status = %#v, want an empty list", status)
		}
	})
}
