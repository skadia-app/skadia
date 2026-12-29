package routing

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"slices"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func HasGPXOriginal(segments []model.RouteSegment) bool {
	return slices.ContainsFunc(segments, func(s model.RouteSegment) bool { return s.GPXOriginal })
}

// OrderedSegments also handles older routes whose segments were saved out of order.
func OrderedSegments(route *model.PlannedRoute) []model.RouteSegment {
	position := make(map[string]int, len(route.Waypoints))
	for i, wp := range route.Waypoints {
		position[wp.ID] = i
	}
	if len(position) < len(route.Waypoints) {
		return route.Segments
	}
	index := func(s model.RouteSegment) int {
		if i, ok := position[s.FromWaypoint]; ok {
			return i
		}
		return len(route.Waypoints)
	}
	return slices.SortedStableFunc(slices.Values(route.Segments), func(a, b model.RouteSegment) int {
		return cmp.Compare(index(a), index(b))
	})
}

func plannerDistance(a, b orb.Point) float64 {
	// The planner uses a sphere with a different radius from the general geo helpers.
	return geo.DistanceHaversine(a[1], a[0], b[1], b[0]) * (earthRM / orb.EarthRadius)
}

func canonicalPoint(p orb.Point) orb.Point {
	if p[0] == 180 {
		p[0] = -180
	}
	return p
}

func validPoint(p orb.Point) bool {
	return math.Abs(p[0]) <= 180 && math.Abs(p[1]) <= 85.0511
}

// CompactLine compares coordinates as numbers, in travel order, without
// changing later returns to a place (including the end of a circuit).
func CompactLine(line orb.LineString) orb.LineString {
	for i := range line {
		line[i] = canonicalPoint(line[i])
	}
	return slices.Compact(line)
}

var errLine = errors.New("invalid or disconnected route geometry")

// SegmentLine includes both approaches. A shared endpoint must actually
// coincide before it can be collapsed, even for three-dimensional lines.
func SegmentLine(s model.RouteSegment, strict bool) (orb.LineString, error) {
	if s.Geometry == nil || len(s.Geometry.Coordinates) == 0 || strict && s.Geometry.Type != "LineString" {
		return nil, errLine
	}
	var line orb.LineString
	for _, part := range [][][]float64{s.ApproachFrom, s.Geometry.Coordinates, s.ApproachTo} {
		var err error
		line, err = appendLinePart(line, part, strict, s.GPXOriginal)
		if err != nil {
			return nil, err
		}
	}
	if strict && len(line) < 2 {
		return nil, errLine
	}
	return line, nil
}

// A new part must start on the preceding endpoint. Original samples are
// already compacted, so another duplicate would break their profile indices.
func appendLinePart(line orb.LineString, part [][]float64, strict, original bool) (orb.LineString, error) {
	for i, c := range part {
		p, err := segmentPoint(c, strict, original)
		if err != nil {
			return nil, err
		}
		same := len(line) > 0 && line[len(line)-1] == p
		gap := i == 0 && len(line) > 0 && !same
		if strict && (gap || original && same) {
			return nil, errLine
		}
		if !same {
			line = append(line, p)
		}
	}
	return line, nil
}

func segmentPoint(c []float64, strict, original bool) (orb.Point, error) {
	if len(c) < 2 || strict && (len(c) > 3 || original && len(c) != 2) {
		return orb.Point{}, errLine
	}
	p := canonicalPoint(orb.Point(c[:2]))
	if strict && !validPoint(p) {
		return orb.Point{}, errLine
	}
	return p, nil
}

// StoredLine prefers the unsimplified segments, including approaches which
// older route geometries did not contain. The fallback must be lossless.
func StoredLine(route *model.PlannedRoute, fallback orb.LineString) (orb.LineString, error) {
	var line orb.LineString
	for _, s := range OrderedSegments(route) {
		if s.Geometry == nil || len(s.Geometry.Coordinates) == 0 {
			return CompactLine(fallback), nil
		}
		part, err := SegmentLine(s, false)
		if err != nil {
			return nil, err
		}
		line = append(line, part...)
	}
	if len(line) == 0 {
		line = fallback
	}
	return CompactLine(line), nil
}

func LineJSON(line orb.LineString) (string, error) {
	raw, err := json.Marshal(struct {
		Type        string         `json:"type"`
		Coordinates orb.LineString `json:"coordinates"`
	}{"LineString", line})
	return string(raw), err
}
