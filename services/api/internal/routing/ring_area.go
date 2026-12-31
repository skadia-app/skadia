package routing

import (
	"cmp"
	"math"
	"slices"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geo"
)

// RingState says whether a ring encloses an area that can be stated.
type RingState int

const (
	// RingNoArea is a missing ring or one that lies on a line or point.
	RingNoArea RingState = iota
	// RingMeasured is a simple closed ring with a positive area.
	RingMeasured
	// RingNotMeasurable is a ring that is open, touches or crosses itself,
	// or spans half the globe between two neighbouring points.
	RingNotMeasurable
)

// MeasureArea returns the geographic area of the band's outline in km².
// Unusable numbers are an error, never an empty band.
func (b IsochroneBand) MeasureArea() (float64, RingState, error) {
	if b.Err != nil {
		return 0, RingNoArea, b.Err
	}
	for _, p := range b.Ring {
		if !onGlobe(p) {
			return 0, RingNoArea, ErrInvalidBand
		}
	}
	points := gridRing(b.Ring)
	if collinear(points) {
		return 0, RingNoArea, nil
	}
	if points[0] != points[len(points)-1] || wideStep(points) || touchesItself(points) {
		return 0, RingNotMeasurable, nil
	}
	km2 := geo.Area(b.Ring) / 1e6
	if !finite(km2) {
		return 0, RingNoArea, ErrInvalidBand
	}
	if km2 <= 0 {
		return 0, RingNoArea, nil
	}
	return km2, RingMeasured, nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// onGlobe is false for anything that is not a number, too.
func onGlobe(p orb.Point) bool {
	return math.Abs(p[0]) <= 180 && math.Abs(p[1]) <= 90
}

// gridPoint is a coordinate in the graph's own unit of 1e-7 degrees. Whole
// numbers make the checks below exact.
type gridPoint struct{ x, y int64 }

// halfTurn is 180 degrees of longitude.
const halfTurn = 1_800_000_000

func gridRing(ring orb.Ring) []gridPoint {
	points := make([]gridPoint, 0, len(ring))
	for _, p := range ring {
		points = append(points, gridPoint{int64(math.Round(p[0] * 1e7)), int64(math.Round(p[1] * 1e7))})
	}
	return slices.Compact(points)
}

// turn returns the side of the line a-b on which c lies, 0 on the line. The
// products stay below the int64 limit, their difference might not.
func turn(a, b, c gridPoint) int {
	return cmp.Compare((b.x-a.x)*(c.y-a.y), (b.y-a.y)*(c.x-a.x))
}

// collinear reports fewer than three different points or points on one line.
func collinear(points []gridPoint) bool {
	for _, p := range points {
		if p == points[0] {
			continue
		}
		return !slices.ContainsFunc(points, func(q gridPoint) bool { return turn(points[0], p, q) != 0 })
	}
	return true
}

func wideStep(points []gridPoint) bool {
	for i := 1; i < len(points); i++ {
		if d := points[i].x - points[i-1].x; d >= halfTurn || d <= -halfTurn {
			return true
		}
	}
	return false
}

// ringEdge is one edge of a closed ring with its place in the ring.
type ringEdge struct {
	from, to   gridPoint
	minX, maxX int64
	index      int
}

// touchesItself reports whether two edges of a closed ring share more than
// the point between neighbours. Edges are compared in order of longitude, so
// the many short edges of an outline meet only their surroundings.
func touchesItself(points []gridPoint) bool {
	edges := make([]ringEdge, len(points)-1)
	for i := range edges {
		a, b := points[i], points[i+1]
		edges[i] = ringEdge{a, b, min(a.x, b.x), max(a.x, b.x), i}
	}
	slices.SortFunc(edges, func(a, b ringEdge) int { return cmp.Compare(a.minX, b.minX) })
	for i, a := range edges {
		for _, b := range edges[i+1:] {
			if b.minX > a.maxX {
				break
			}
			if edgesTouch(a, b, len(edges)) {
				return true
			}
		}
	}
	return false
}

// edgesTouch reports whether two edges of a closed ring with count edges
// share more than the point between neighbours.
func edgesTouch(a, b ringEdge, count int) bool {
	switch {
	case (a.index+1)%count == b.index:
		return turnsBack(a, b)
	case (b.index+1)%count == a.index:
		return turnsBack(b, a)
	default:
		return segmentsMeet(a.from, a.to, b.from, b.to)
	}
}

// turnsBack reports whether an edge and the next one, which share a point,
// lie on top of each other.
func turnsBack(first, next ringEdge) bool {
	return turn(first.from, first.to, next.to) == 0 &&
		(onSegment(first.from, first.to, next.to) || onSegment(next.from, next.to, first.from))
}

func segmentsMeet(a, b, c, d gridPoint) bool {
	t1, t2, t3, t4 := turn(a, b, c), turn(a, b, d), turn(c, d, a), turn(c, d, b)
	if t1*t2 < 0 && t3*t4 < 0 {
		return true
	}
	return t1 == 0 && onSegment(a, b, c) || t2 == 0 && onSegment(a, b, d) ||
		t3 == 0 && onSegment(c, d, a) || t4 == 0 && onSegment(c, d, b)
}

// onSegment reports whether p, a point on the line a-b, lies between them.
func onSegment(a, b, p gridPoint) bool {
	return min(a.x, b.x) <= p.x && p.x <= max(a.x, b.x) && min(a.y, b.y) <= p.y && p.y <= max(a.y, b.y)
}
