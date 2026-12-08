// Package geodata manages the geodata areas of an installation: what the
// admin wants installed per area (OSM data, elevation, routing data,
// coverage grids), the state of the source files and of the cells on the
// geodata grids, and the work that brings the installation to the wanted
// state.
package geodata

import (
	"fmt"
	"math"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// BBox is a geographic bounding box in degrees. The one type every geodata
// function uses; adapters convert it to each builder's argument order.
type BBox struct {
	MinLon float64 `json:"min_lon"`
	MinLat float64 `json:"min_lat"`
	MaxLon float64 `json:"max_lon"`
	MaxLat float64 `json:"max_lat"`
}

// Validate reports whether b is a finite box inside the coordinate range
// with a positive extent on both axes (the geo_areas CHECK constraint).
func (b BBox) Validate() error {
	for _, v := range []float64{b.MinLon, b.MinLat, b.MaxLon, b.MaxLat} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("bbox: coordinates must be finite")
		}
	}
	if b.MinLon < -180 || b.MaxLon > 180 {
		return fmt.Errorf("bbox: longitudes must lie within -180..180")
	}
	if b.MinLat < -90 || b.MaxLat > 90 {
		return fmt.Errorf("bbox: latitudes must lie within -90..90")
	}
	if b.MinLon >= b.MaxLon || b.MinLat >= b.MaxLat {
		return fmt.Errorf("bbox: min must be below max on both axes")
	}
	return nil
}

// LatLon returns [minLat, minLon, maxLat, maxLon], the order of
// dem.HGTCellsForBBox and coverage.BuildCoverageOptions.RegionBBox.
func (b BBox) LatLon() [4]float64 {
	return [4]float64{b.MinLat, b.MinLon, b.MaxLat, b.MaxLon}
}

// LonLat returns [minLon, minLat, maxLon, maxLat], the order of
// graph.TileBuildOptions.FilterBBox and routing.RebuildOptions.FilterBBox.
func (b BBox) LonLat() [4]float64 {
	return [4]float64{b.MinLon, b.MinLat, b.MaxLon, b.MaxLat}
}

// Outward returns b rounded outward to whole degrees, clamped to the
// coordinate range. The user view shows areas only at this precision.
func (b BBox) Outward() BBox {
	return BBox{
		MinLon: math.Max(-180, math.Floor(b.MinLon)),
		MinLat: math.Max(-90, math.Floor(b.MinLat)),
		MaxLon: math.Min(180, math.Ceil(b.MaxLon)),
		MaxLat: math.Min(90, math.Ceil(b.MaxLat)),
	}
}

// Intersects reports whether the interiors of b and o overlap.
func (b BBox) Intersects(o BBox) bool {
	return b.MinLon < o.MaxLon && b.MaxLon > o.MinLon && b.MinLat < o.MaxLat && b.MaxLat > o.MinLat
}

// RegionBBox returns the bbox of a catalogue region.
func RegionBBox(r osm.Region) BBox {
	return BBox{MinLon: r.MinLon, MinLat: r.MinLat, MaxLon: r.MaxLon, MaxLat: r.MaxLat}
}
