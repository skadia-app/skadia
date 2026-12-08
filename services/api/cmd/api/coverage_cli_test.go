package main

import (
	"context"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

func TestCoverageRegionBBox(t *testing.T) {
	ctx := context.Background()
	tx := geodataWiringTx(t)
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas`); err != nil {
		t.Fatal(err)
	}
	rect := geodata.BBox{MinLon: 11.25, MinLat: 46.5, MaxLon: 11.75, MaxLat: 46.75}
	if err := geodata.InsertAreaRow(ctx, tx, geodata.Area{
		ID: "area-0000abcd", Kind: geodata.AreaKindBBox, Label: "Test", BBox: rect,
		Features: []geodata.Feature{geodata.FeatureOSMData}, SourceIDs: []string{"austria"}, DesiredRev: 1,
	}); err != nil {
		t.Fatalf("insert rectangle: %v", err)
	}

	got, err := coverageRegionBBox(ctx, tx, "area-0000abcd")
	if err != nil || got != [4]float64{46.5, 11.25, 46.75, 11.75} {
		t.Errorf("rectangle = %v, %v", got, err)
	}

	// Not an area: the catalogue.
	reg, _ := osm.RegionByID("austria")
	got, err = coverageRegionBBox(ctx, tx, "austria")
	if err != nil || got != [4]float64{reg.MinLat, reg.MinLon, reg.MaxLat, reg.MaxLon} {
		t.Errorf("catalogue region = %v, %v", got, err)
	}

	// An area wins over the catalogue entry of the same id.
	stored := geodata.BBox{MinLon: 10, MinLat: 47, MaxLon: 11, MaxLat: 48}
	if err := geodata.InsertAreaRow(ctx, tx, geodata.Area{
		ID: "austria", Kind: geodata.AreaKindCatalog, Label: "Österreich", BBox: stored,
		Features: []geodata.Feature{geodata.FeatureOSMData}, SourceIDs: []string{"austria"}, DesiredRev: 1,
	}); err != nil {
		t.Fatalf("insert catalogue area: %v", err)
	}
	if got, err = coverageRegionBBox(ctx, tx, "austria"); err != nil || got != [4]float64{47, 10, 48, 11} {
		t.Errorf("area over catalogue = %v, %v", got, err)
	}

	for _, id := range []string{"atlantis", "Not An Id"} {
		if _, err := coverageRegionBBox(ctx, tx, id); err == nil || !strings.Contains(err.Error(), "unknown region") {
			t.Errorf("%q: err = %v", id, err)
		}
	}
	if _, err := coverageRegionBBox(ctx, errorQuerier{}, "austria"); err == nil || strings.Contains(err.Error(), "unknown region") {
		t.Errorf("read failure: err = %v", err)
	}
}
