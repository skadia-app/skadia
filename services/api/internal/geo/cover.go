package geo

import (
	"cmp"
	"math"
	"slices"

	"github.com/paulmach/orb"
)

// LineCoveredPlanar reports whether every point of line lies within limit of
// other, also between the vertices of line. Measuring at the vertices alone
// misses a deviation along a long edge. Both lines are in a projection with
// Euclidean distances. It is false if either line is empty.
func LineCoveredPlanar(line, other orb.LineString, limit float64) bool {
	if len(line) == 0 || len(other) == 0 {
		return false
	}
	index := newLineIndex(other)
	distances := make([]float64, len(line))
	near := 0 // the next point is usually close to the same legs
	for i, p := range line {
		if distances[i], near = index.distance(p, near); distances[i] > limit {
			return false
		}
	}
	for i := 1; i < len(line); i++ {
		// A distance changes by no more than the way travelled, so short edges
		// between close vertices cannot leave the limit.
		if (distances[i-1]+distances[i]+pointDistancePlanar(line[i-1], line[i]))/2 <= limit {
			continue
		}
		if !edgeCoveredPlanar(line[i-1], line[i], index, limit) {
			return false
		}
	}
	return true
}

// span is a part of an edge, as shares of its length from 0 to 1.
type span struct{ from, to float64 }

// edgeCoveredPlanar reports whether the parts of the edge near each segment of
// other leave no gap.
func edgeCoveredPlanar(p, q orb.Point, other *lineIndex, limit float64) bool {
	const rounding = 1e-9
	reach := orb.Bound{Min: p, Max: p}.Extend(q).Pad(limit)
	var near []span
	other.eachLeaf(1, &reach, func(points orb.LineString) {
		for i := range max(1, len(points)-1) {
			a, b := points[i], points[min(i+1, len(points)-1)]
			// Most segments are far away.
			if max(a[0], b[0]) < reach.Min[0] || min(a[0], b[0]) > reach.Max[0] ||
				max(a[1], b[1]) < reach.Min[1] || min(a[1], b[1]) > reach.Max[1] {
				continue
			}
			if s, ok := spanNearSegment(p, q, a, b, limit); ok {
				near = append(near, s)
			}
		}
	})
	slices.SortFunc(near, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	covered := 0.0
	for _, s := range near {
		if s.from > covered+rounding {
			return false
		}
		covered = max(covered, s.to)
	}
	return covered >= 1-rounding
}

// spanNearSegment returns the part of the edge p-q within limit of the segment
// a-b. The points near a segment form a convex area, a strip with a circle at
// each end, so the parts of the edge in the three shapes join to a single one.
func spanNearSegment(p, q, a, b orb.Point, limit float64) (span, bool) {
	joined := span{math.Inf(1), math.Inf(-1)}
	add := func(s span) {
		if s.from <= s.to {
			joined = span{min(joined.from, s.from), max(joined.to, s.to)}
		}
	}
	dir := orb.Point{q[0] - p[0], q[1] - p[1]}
	add(spanInCircle(p, dir, a, limit))
	add(spanInCircle(p, dir, b, limit))
	if length := pointDistancePlanar(a, b); length > 0 {
		along := orb.Point{(b[0] - a[0]) / length, (b[1] - a[1]) / length}
		across := orb.Point{-along[1], along[0]}
		offset := orb.Point{p[0] - a[0], p[1] - a[1]}
		s := span{0, 1}
		s = s.clip(dot(offset, along), dot(dir, along), 0, length)
		s = s.clip(dot(offset, across), dot(dir, across), -limit, limit)
		add(s)
	}
	return joined, joined.from <= joined.to
}

func spanInCircle(p, dir, center orb.Point, radius float64) span {
	offset := orb.Point{p[0] - center[0], p[1] - center[1]}
	a, b, c := dot(dir, dir), dot(offset, dir), dot(offset, offset)-radius*radius
	root := b*b - a*c
	if a == 0 || root < 0 {
		return span{1, 0}
	}
	root = math.Sqrt(root)
	return span{max(0, (-b-root)/a), min(1, (-b+root)/a)}
}

// clip keeps the part of s where start + t*slope lies between low and high.
func (s span) clip(start, slope, low, high float64) span {
	if slope == 0 {
		if start < low || start > high {
			return span{1, 0}
		}
		return s
	}
	from, to := (low-start)/slope, (high-start)/slope
	return span{max(s.from, min(from, to)), min(s.to, max(from, to))}
}

func dot(a, b orb.Point) float64 { return a[0]*b[0] + a[1]*b[1] }
