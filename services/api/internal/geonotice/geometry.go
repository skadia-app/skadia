package geonotice

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"
	"github.com/paulmach/orb/planar"
)

// maxLatitude is the edge of the web map.
const maxLatitude = 85.05

var errGeometry = errors.New("unusable geometry")

// parseAreas reads a GeoJSON geometry and places its symbols. Several points
// become an area each, so that every one of them has a symbol.
func parseAreas(raw json.RawMessage) ([]Area, error) {
	var g geojson.Geometry
	if err := json.Unmarshal(raw, &g); err != nil || g.Coordinates == nil {
		return nil, errGeometry
	}
	parts := []orb.Geometry{g.Coordinates}
	if points, ok := g.Coordinates.(orb.MultiPoint); ok {
		parts = parts[:0]
		for _, p := range points {
			parts = append(parts, p)
		}
	}
	areas := make([]Area, 0, len(parts))
	for _, part := range parts {
		symbol, ok := symbolPoint(part)
		b := part.Bound()
		if !ok || b.Min[0] < -180 || b.Max[0] > 180 || b.Min[1] < -maxLatitude || b.Max[1] > maxLatitude {
			return nil, errGeometry
		}
		areas = append(areas, Area{Geometry: part, Symbol: symbol})
	}
	if len(areas) == 0 {
		return nil, errGeometry
	}
	return areas, nil
}

// symbolPoint returns a point on the geometry: the middle of the longest
// line, a point in the largest polygon or the point itself. False: the
// geometry is of another type or has a part without extent.
func symbolPoint(g orb.Geometry) (orb.Point, bool) {
	switch g := g.(type) {
	case orb.Point:
		return g, true
	case orb.LineString:
		return pointOnLines(orb.MultiLineString{g})
	case orb.MultiLineString:
		return pointOnLines(g)
	case orb.Polygon:
		return pointInPolygons(orb.MultiPolygon{g})
	case orb.MultiPolygon:
		return pointInPolygons(g)
	}
	return orb.Point{}, false
}

func pointOnLines(lines orb.MultiLineString) (orb.Point, bool) {
	if len(lines) == 0 || slices.ContainsFunc(lines, func(l orb.LineString) bool { return len(l) < 2 }) {
		return orb.Point{}, false
	}
	return middle(slices.MaxFunc(lines, func(a, b orb.LineString) int {
		return cmp.Compare(planar.Length(a), planar.Length(b))
	})), true
}

func pointInPolygons(polygons orb.MultiPolygon) (orb.Point, bool) {
	var largest orb.Polygon
	best := 0.0
	for _, polygon := range polygons {
		if slices.ContainsFunc(polygon, func(r orb.Ring) bool { return len(r) < 4 || !r.Closed() }) {
			return orb.Point{}, false
		}
		if a := planar.Area(polygon); a > best {
			largest, best = polygon, a
		}
	}
	if largest == nil {
		return orb.Point{}, false
	}
	if c, _ := planar.CentroidArea(largest); planar.PolygonContains(largest, c) {
		return c, true
	}
	return middle(orb.LineString(largest[0])), true
}

// middle returns the point halfway along a line.
func middle(line orb.LineString) orb.Point {
	left := planar.Length(line) / 2
	for i := 1; i < len(line); i++ {
		a, b := line[i-1], line[i]
		if d := planar.Distance(a, b); d > 0 && d >= left {
			f := left / d
			return orb.Point{a[0] + (b[0]-a[0])*f, a[1] + (b[1]-a[1])*f}
		} else {
			left -= d
		}
	}
	return line[len(line)-1]
}
