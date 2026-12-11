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

// Constraints of rectangle areas.
const (
	// DefaultMaxBBoxSqDeg is the default of the setting
	// geodata.max_bbox_sq_deg: the largest rectangle in square degrees.
	DefaultMaxBBoxSqDeg = 25.0
	// MaxBBoxSqDegLimit is the largest value of the setting
	// geodata.max_bbox_sq_deg (20° × 20°): beyond it the source choice and
	// the extract of one rectangle would handle hundreds of catalogue files.
	MaxBBoxSqDegLimit = 400.0
	// MinRectangleSide is the shortest side of a rectangle in degrees.
	MinRectangleSide = 0.05
	// MaxRectangleLat bounds the latitudes of a rectangle (the map
	// projection ends near ±85°).
	MaxRectangleLat = 85.0
	// rectangleEpsilon absorbs float noise in differences such as
	// 11.30 − 11.25; the frontend checks with the same tolerance.
	rectangleEpsilon = 1e-9
)

// Rules of a rejected rectangle (params.rule of CodeBBoxInvalid).
const (
	RectangleRuleRange = "range" // coordinates out of range or min not below max
	RectangleRuleSide  = "side"  // a side shorter than MinRectangleSide
	RectangleRuleArea  = "area"  // larger than the maximum area
)

// ValidateRectangle checks b as the rectangle of a new area:
// -180 ≤ min_lon < max_lon ≤ 180, -85 ≤ min_lat < max_lat ≤ 85, each side at
// least 0.05° and the area at most maxSqDeg square degrees (a maxSqDeg ≤ 0
// means DefaultMaxBBoxSqDeg). The error is an *AreaError with
// CodeBBoxInvalid and params {rule, max_sq_deg}.
func (b BBox) ValidateRectangle(maxSqDeg float64) error {
	if maxSqDeg <= 0 || math.IsNaN(maxSqDeg) || math.IsInf(maxSqDeg, 0) {
		maxSqDeg = DefaultMaxBBoxSqDeg
	}
	fail := func(rule, msg string) error {
		return &AreaError{Code: CodeBBoxInvalid, Params: map[string]any{"rule": rule, "max_sq_deg": maxSqDeg},
			Message: "rectangle: " + msg}
	}
	for _, v := range []float64{b.MinLon, b.MinLat, b.MaxLon, b.MaxLat} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fail(RectangleRuleRange, "coordinates must be finite")
		}
	}
	if b.MinLon < -180 || b.MaxLon > 180 || b.MinLat < -MaxRectangleLat || b.MaxLat > MaxRectangleLat ||
		b.MinLon >= b.MaxLon || b.MinLat >= b.MaxLat {
		return fail(RectangleRuleRange, "coordinates must lie within -180..180 and -85..85 with min below max")
	}
	if b.MaxLon-b.MinLon < MinRectangleSide-rectangleEpsilon || b.MaxLat-b.MinLat < MinRectangleSide-rectangleEpsilon {
		return fail(RectangleRuleSide, fmt.Sprintf("each side must be at least %g°", MinRectangleSide))
	}
	if b.AreaSqDeg() > maxSqDeg+rectangleEpsilon {
		return fail(RectangleRuleArea, fmt.Sprintf("the area must be at most %g square degrees", maxSqDeg))
	}
	return nil
}

// AreaSqDeg returns the area of b in square degrees (width × height).
func (b BBox) AreaSqDeg() float64 { return (b.MaxLon - b.MinLon) * (b.MaxLat - b.MinLat) }
