package geo

import (
	"math"

	"github.com/paulmach/orb"
)

// HausdorffDistance returns the discrete Hausdorff distance in meters between
// two WGS84 LineStrings using the Haversine formula.
// Returns math.Inf(1) if either LineString is empty.
func HausdorffDistance(a, b orb.LineString) float64 {
	if len(a) == 0 || len(b) == 0 {
		return math.Inf(1)
	}
	return max(directedHausdorff(a, b), directedHausdorff(b, a))
}

// HausdorffWithin reports whether HausdorffDistance is at most limit. It is much
// faster, because it stops at the first point that is too far from the other line.
func HausdorffWithin(a, b orb.LineString, limit float64) bool {
	return len(a) > 0 && len(b) > 0 && directedWithin(a, b, limit) && directedWithin(b, a, limit)
}

func directedWithin(a, b orb.LineString, limit float64) bool {
	at := 0 // the last match, because neighbors usually have neighbors nearby
	for _, p := range a {
		near := false
		for i := range b {
			q := b[(at+i)%len(b)]
			if DistanceHaversine(p[1], p[0], q[1], q[0]) <= limit {
				at, near = (at+i)%len(b), true
				break
			}
		}
		if !near {
			return false
		}
	}
	return true
}

// FarthestPointPlanar returns how far the farthest point of line is from other,
// for lines in a projection with Euclidean distances. Only the points of line
// count, not the way between them; LineCoveredPlanar measures that too.
// Returns math.Inf(1) if either LineString is empty.
func FarthestPointPlanar(line, other orb.LineString) float64 {
	if len(line) == 0 || len(other) == 0 {
		return math.Inf(1)
	}
	index := newLineIndex(other)
	farthest, near := 0.0, 0
	for _, p := range line {
		var distance float64
		distance, near = index.distance(p, near)
		farthest = max(farthest, distance)
	}
	return farthest
}

// directedHausdorff computes max over all points in a of (min Haversine distance to b).
func directedHausdorff(a, b orb.LineString) float64 {
	maxDist := 0.0
	for _, pa := range a {
		minDist := math.Inf(1)
		for _, pb := range b {
			d := DistanceHaversine(pa[1], pa[0], pb[1], pb[0])
			if d < minDist {
				minDist = d
			}
		}
		if minDist > maxDist {
			maxDist = minDist
		}
	}
	return maxDist
}

func pointToLineStringDistancePlanar(p orb.Point, ls orb.LineString) float64 {
	if len(ls) == 0 {
		return math.Inf(1)
	}
	if len(ls) == 1 {
		return pointDistancePlanar(p, ls[0])
	}

	minDist := math.Inf(1)
	for i := 0; i < len(ls)-1; i++ {
		d := pointToSegmentDistancePlanar(p, ls[i], ls[i+1])
		if d < minDist {
			minDist = d
		}
	}
	return minDist
}

func pointToSegmentDistancePlanar(p, a, b orb.Point) float64 {
	dx := b[0] - a[0]
	dy := b[1] - a[1]
	if dx == 0 && dy == 0 {
		return pointDistancePlanar(p, a)
	}

	t := ((p[0]-a[0])*dx + (p[1]-a[1])*dy) / (dx*dx + dy*dy)
	t = max(0, min(1, t))
	proj := orb.Point{a[0] + t*dx, a[1] + t*dy}
	return pointDistancePlanar(p, proj)
}

func pointDistancePlanar(a, b orb.Point) float64 {
	dx := a[0] - b[0]
	dy := a[1] - b[1]
	return math.Sqrt(dx*dx + dy*dy)
}
