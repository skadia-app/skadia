package database

import (
	"math"
	"slices"
)

// maxBBoxFilterBoxes bounds the boxes bboxActivityClause tests one by one.
// Every box adds two correlated subqueries on activity_tracks per activity
// row, OR-ed together, so a long list (the union of many changed map areas)
// makes the listing slow. 50 is the most boxes the recompute parameters
// accept: a filter within that limit is used as given.
const maxBBoxFilterBoxes = 50

// boundBBoxes returns boxes unchanged when there are at most limit of them.
// Otherwise it merges two boxes into their union envelope until limit remain,
// each time the pair whose envelope adds the least area. Every input box lies
// within a box of the result, so a filter on the result matches every
// activity the input matched (and possibly more), never fewer. Boxes are
// [minLon, minLat, maxLon, maxLat]; the result keeps the input order of the
// boxes that remain. A limit below 1 counts as 1.
func boundBBoxes(boxes [][4]float64, limit int) [][4]float64 {
	limit = max(limit, 1)
	if len(boxes) <= limit {
		return boxes
	}
	bs := slices.Clone(boxes)
	n := len(bs)
	alive := make([]bool, n)
	for i := range alive {
		alive[i] = true
	}
	// best[i] is the partner whose merge with box i adds the least area,
	// bestCost[i] that area. A merge changes only the merged box, so only
	// the rows that pointed at one of the two boxes are searched anew.
	best := make([]int, n)
	bestCost := make([]float64, n)
	findBest := func(i int) {
		best[i] = -1
		for j := range n {
			if j == i || !alive[j] {
				continue
			}
			if c := mergeCost(bs[i], bs[j]); best[i] < 0 || c < bestCost[i] {
				best[i], bestCost[i] = j, c
			}
		}
	}
	for i := range n {
		findBest(i)
	}
	for left := n; left > limit; left-- {
		i := -1
		for k := range n {
			if alive[k] && best[k] >= 0 && (i < 0 || bestCost[k] < bestCost[i]) {
				i = k
			}
		}
		j := best[i]
		bs[i] = unionBBox(bs[i], bs[j])
		alive[j] = false
		findBest(i)
		for k := range n {
			if !alive[k] || k == i {
				continue
			}
			if best[k] == i || best[k] == j {
				findBest(k)
			} else if c := mergeCost(bs[k], bs[i]); c < bestCost[k] {
				best[k], bestCost[k] = i, c
			}
		}
	}
	out := make([][4]float64, 0, limit)
	for i, b := range bs {
		if alive[i] {
			out = append(out, b)
		}
	}
	return out
}

func unionBBox(a, b [4]float64) [4]float64 {
	return [4]float64{math.Min(a[0], b[0]), math.Min(a[1], b[1]), math.Max(a[2], b[2]), math.Max(a[3], b[3])}
}

func bboxArea(b [4]float64) float64 {
	return (b[2] - b[0]) * (b[3] - b[1])
}

// mergeCost is the area the union envelope of a and b covers beyond the two
// boxes (negative when they overlap): boxes close to each other merge first.
func mergeCost(a, b [4]float64) float64 {
	return bboxArea(unionBBox(a, b)) - bboxArea(a) - bboxArea(b)
}
