package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// coverageRegionBBox resolves the --region of build-coverage to its bbox
// [minLat, minLon, maxLat, maxLon]: an area of geo_areas first (rectangle
// areas have no catalogue entry, and an area's stored bbox is what its
// coverage step builds), then the catalogue.
func coverageRegionBBox(ctx context.Context, q geodata.Querier, id string) ([4]float64, error) {
	if geodata.ValidID(id) {
		a, err := geodata.GetArea(ctx, q, id)
		switch {
		case err == nil:
			return [4]float64{a.BBox.MinLat, a.BBox.MinLon, a.BBox.MaxLat, a.BBox.MaxLon}, nil
		case !errors.Is(err, geodata.ErrNotFound):
			return [4]float64{}, fmt.Errorf("read area %q: %w", id, err)
		}
	}
	reg, ok := osm.RegionByID(id)
	if !ok {
		return [4]float64{}, fmt.Errorf("unknown region %q (use an area id or a catalogue region id, e.g. austria)", id)
	}
	return [4]float64{reg.MinLat, reg.MinLon, reg.MaxLat, reg.MaxLon}, nil
}
