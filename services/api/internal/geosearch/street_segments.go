package geosearch

import (
	"math"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// A street is mapped as many ways (a single village street can be a dozen
// segments). Segments of one name less than streetSegmentGapM apart belong to
// the same street. In the map data, segments of one street lie within a few
// hundred metres of each other, while streets of the same name in
// neighbouring villages are usually more than a kilometre apart.
const streetSegmentGapM = 1000

// maxStreetExtentM bounds the bounding box diagonal of one merged street.
// Long streets through a town stay well below it; a chain of same-named
// streets through several villages stops merging at it.
const maxStreetExtentM = 5000

// streetSegment is one osm_ways row of a street result before
// collapseStreetSegments merges the segments of one street.
type streetSegment struct {
	result  Result
	osmID   int64
	lengthM float64
	box     bbox
	// near lists the returned segments of the same name and a lower osm_id
	// within streetSegmentGapM.
	near []int64
	// connecting marks a segment read by the follow-up query
	// (connectStreets). It only joins and completes streets that were found
	// before and is no result of its own.
	connecting bool
}

// bbox is a bounding box in degrees.
type bbox struct {
	minLng, minLat, maxLng, maxLat float64
}

func (b bbox) union(o bbox) bbox {
	return bbox{min(b.minLng, o.minLng), min(b.minLat, o.minLat), max(b.maxLng, o.maxLng), max(b.maxLat, o.maxLat)}
}

func (b bbox) overlaps(o bbox) bool {
	return b.minLng <= o.maxLng && o.minLng <= b.maxLng && b.minLat <= o.maxLat && o.minLat <= b.maxLat
}

// expand grows the box by m metres on every side.
func (b bbox) expand(m float64) bbox {
	dy := m / geo.MetersPerDegreeLat
	dx := dy / math.Cos((b.minLat+b.maxLat)/2*math.Pi/180)
	return bbox{b.minLng - dx, b.minLat - dy, b.maxLng + dx, b.maxLat + dy}
}

// diagonalM is the box diagonal in metres, on a sphere; precise enough for
// the few kilometres of maxStreetExtentM.
func (b bbox) diagonalM() float64 {
	dy := (b.maxLat - b.minLat) * geo.MetersPerDegreeLat
	dx := (b.maxLng - b.minLng) * geo.MetersPerDegreeLat * math.Cos((b.minLat+b.maxLat)/2*math.Pi/180)
	return math.Hypot(dx, dy)
}

// streetGap is an area that may hold unread segments of the street name.
type streetGap struct {
	name string
	box  bbox
}

// addStreetGap adds gap to gaps: joined with an overlapping area of the name
// up to maxStreetGapExtentM, otherwise as its own area up to maxStreetGaps.
func addStreetGap(gaps []streetGap, gap streetGap) []streetGap {
	for i, g := range gaps {
		if g.name != gap.name || !g.box.overlaps(gap.box) {
			continue
		}
		if joined := g.box.union(gap.box); joined.diagonalM() <= maxStreetGapExtentM {
			gaps[i].box = joined
			return gaps
		}
	}
	if len(gaps) < maxStreetGaps {
		gaps = append(gaps, gap)
	}
	return gaps
}

// streetGaps returns the areas around the streets of one of names that could
// be parts of one street, in the order of the results and at most
// maxStreetGaps.
func streetGaps(segments []streetSegment, names map[string]bool) []streetGap {
	if len(names) == 0 {
		return nil
	}
	groups := groupStreetSegments(segments)
	var roots []int
	for i, seg := range segments {
		if groups.root[i] == i && names[seg.result.Name] {
			roots = append(roots, i)
		}
	}
	var gaps []streetGap
	for i, a := range roots {
		for _, b := range roots[i+1:] {
			name := segments[a].result.Name
			if name != segments[b].result.Name {
				continue
			}
			if box := groups.box[a].union(groups.box[b]); box.diagonalM() <= maxStreetExtentM {
				gaps = addStreetGap(gaps, streetGap{name: name, box: box.expand(streetSegmentGapM / 2)})
			}
		}
	}
	return gaps
}

// collapseStreetSegments produces one result per street in first-seen order.
// The pin (the middle of the longest segment) and road type come from the
// longest segment, but distance comes from the nearest segment to the reference
// point; the pin can therefore lie farther away than the listed distance.
func collapseStreetSegments(segments []streetSegment) []Result {
	groups := groupStreetSegments(segments)
	slot := make(map[int]int, len(segments))
	var results []Result
	var longest []float64
	for i, seg := range segments {
		root := groups.root[i]
		// Connecting segments follow all others, so the first segment of a
		// street is one only if the street was not found before.
		if segments[root].connecting {
			continue
		}
		k, ok := slot[root]
		if !ok {
			slot[root] = len(results)
			r := seg.result
			r.osmID = seg.osmID
			results = append(results, r)
			longest = append(longest, seg.lengthM)
			continue
		}
		r := &results[k]
		r.osmID = min(r.osmID, seg.osmID)
		if seg.lengthM > longest[k] {
			longest[k] = seg.lengthM
			r.Subtype, r.Lat, r.Lng = seg.result.Subtype, seg.result.Lat, seg.result.Lng
			r.Object = seg.result.Object
		}
		if d := seg.result.DistanceM; d != nil && (r.DistanceM == nil || *d < *r.DistanceM) {
			r.DistanceM = d
		}
	}
	return results
}

// withoutStreetSquares leaves out the outline of a square (no length) next to
// a street of its name. It would bring the street nearer to the reference
// point than it is, or join it to another one.
func withoutStreetSquares(segments []streetSegment) []streetSegment {
	length := make(map[int64]float64, len(segments))
	for _, seg := range segments {
		length[seg.osmID] = seg.lengthM
	}
	atStreet := map[int64]bool{}
	for _, seg := range segments {
		for _, id := range seg.near {
			atStreet[seg.osmID] = atStreet[seg.osmID] || length[id] > 0
			atStreet[id] = atStreet[id] || seg.lengthM > 0
		}
	}
	return slices.DeleteFunc(segments, func(seg streetSegment) bool {
		return seg.lengthM == 0 && atStreet[seg.osmID]
	})
}

// streetGroups assigns segments to streets.
type streetGroups struct {
	// root is the index of the first segment of the street of each segment.
	root []int
	// box is the bounding box of a street, at the index of its first segment.
	box []bbox
}

// groupStreetSegments joins same-named segments connected by gaps below
// streetSegmentGapM, keeping each group's bounding-box diagonal within
// maxStreetExtentM.
func groupStreetSegments(segments []streetSegment) streetGroups {
	index := make(map[int64]int, len(segments))
	for i, seg := range segments {
		index[seg.osmID] = i
	}
	parent := make([]int, len(segments))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	// box[root] is the bounding box of the segments merged so far.
	box := make([]bbox, len(segments))
	for i, seg := range segments {
		box[i] = seg.box
	}
	for i, seg := range segments {
		for _, id := range seg.near {
			j, ok := index[id]
			if !ok {
				continue
			}
			a, b := find(i), find(j)
			if a == b {
				continue
			}
			merged := box[a].union(box[b])
			if merged.diagonalM() > maxStreetExtentM {
				continue
			}
			// The lower index becomes the root, so a street is the
			// component of its first segment.
			root := min(a, b)
			parent[max(a, b)] = root
			box[root] = merged
		}
	}

	for i := range parent {
		parent[i] = find(i)
	}
	return streetGroups{root: parent, box: box}
}
