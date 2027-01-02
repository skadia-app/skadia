package geo

import (
	"math"

	"github.com/paulmach/orb"
)

// legsPerLeaf is the number of consecutive legs of a line that share a box at
// the lowest level of a lineIndex.
const legsPerLeaf = 8

// lineIndex finds the legs of a line near a place without looking at all of
// them. It is a binary tree of boxes around consecutive legs: node 1 is the
// whole line, the halves of node i are 2i and 2i+1. Long legs and repeated laps
// take no more room than others, and the memory is at most about the size of
// the line.
type lineIndex struct {
	line   orb.LineString
	leaves int // a power of two; leaf k is node leaves+k
	boxes  []orb.Bound
}

// newLineIndex returns the index of a line with at least one point. A single
// point is a leg without length.
func newLineIndex(line orb.LineString) *lineIndex {
	x := &lineIndex{line: line, leaves: 1}
	for x.leaves*legsPerLeaf < x.legs() {
		x.leaves *= 2
	}
	x.boxes = make([]orb.Bound, 2*x.leaves)
	for leaf := range x.leaves {
		if leaf*legsPerLeaf < x.legs() {
			x.boxes[x.leaves+leaf] = boxAround(x.points(leaf))
		} else {
			x.boxes[x.leaves+leaf] = nowhere
		}
	}
	for node := x.leaves - 1; node > 0; node-- {
		a, b := &x.boxes[2*node], &x.boxes[2*node+1]
		x.boxes[node] = orb.Bound{
			Min: orb.Point{min(a.Min[0], b.Min[0]), min(a.Min[1], b.Min[1])},
			Max: orb.Point{max(a.Max[0], b.Max[0]), max(a.Max[1], b.Max[1])},
		}
	}
	return x
}

// nowhere is the box of no points. Nothing is near it.
var nowhere = orb.Bound{
	Min: orb.Point{math.Inf(1), math.Inf(1)},
	Max: orb.Point{math.Inf(-1), math.Inf(-1)},
}

// boxAround returns the box of the points, a little larger than they need: the
// calculated nearest point of a leg can lie outside its ends by rounding.
func boxAround(points orb.LineString) orb.Bound {
	const rounding = 1e-14
	box := nowhere
	for _, p := range points {
		box.Min[0], box.Max[0] = min(box.Min[0], p[0]), max(box.Max[0], p[0])
		box.Min[1], box.Max[1] = min(box.Min[1], p[1]), max(box.Max[1], p[1])
	}
	return box.Pad(rounding * max(-box.Min[0], -box.Min[1], box.Max[0], box.Max[1], 0))
}

func (x *lineIndex) legs() int { return max(1, len(x.line)-1) }

// points returns the points of the legs in a leaf.
func (x *lineIndex) points(leaf int) orb.LineString {
	last := len(x.line) - 1
	return x.line[min(leaf*legsPerLeaf, last) : min((leaf+1)*legsPerLeaf, last)+1]
}

// distance returns exactly pointToLineStringDistancePlanar for the line, and
// the leaf with the nearest leg. It is fastest if that is the leaf near.
func (x *lineIndex) distance(p orb.Point, near int) (float64, int) {
	best := pointToLineStringDistancePlanar(p, x.points(near))
	if x.leaves == 1 {
		return best, near
	}
	return x.closer(1, p, best, near)
}

// closer returns the distance to the nearest leg below node and its leaf, or
// best and near if none is closer than best.
func (x *lineIndex) closer(node int, p orb.Point, best float64, near int) (float64, int) {
	box := &x.boxes[node]
	nearest := orb.Point{max(box.Min[0], min(box.Max[0], p[0])), max(box.Min[1], min(box.Max[1], p[1]))}
	if pointDistancePlanar(p, nearest) >= best {
		return best, near
	}
	if leaf := node - x.leaves; leaf >= 0 {
		if d := pointToLineStringDistancePlanar(p, x.points(leaf)); d < best {
			return d, leaf
		}
		return best, near
	}
	best, near = x.closer(2*node, p, best, near)
	return x.closer(2*node+1, p, best, near)
}

// eachLeaf calls visit in order with the points of the leaves below node whose
// box touches area. Every leg that touches area is among them.
func (x *lineIndex) eachLeaf(node int, area *orb.Bound, visit func(points orb.LineString)) {
	box := &x.boxes[node]
	if box.Max[0] < area.Min[0] || box.Min[0] > area.Max[0] || box.Max[1] < area.Min[1] || box.Min[1] > area.Max[1] {
		return
	}
	if node < x.leaves {
		x.eachLeaf(2*node, area, visit)
		x.eachLeaf(2*node+1, area, visit)
		return
	}
	if leaf := node - x.leaves; leaf*legsPerLeaf < x.legs() {
		visit(x.points(leaf))
	}
}
