package main

import (
	"fmt"
	"math"
	"sort"
)

// point is longitude, latitude in degrees.
type point [2]float64

// ring is a closed linear ring (first point equals last point).
type ring []point

// polygon is an outer ring followed by its holes.
type polygon []ring

// multiPolygon is the geometry of an index entry.
type multiPolygon []polygon

// simplifyTolerance is the Douglas-Peucker tolerance in degrees.
const simplifyTolerance = 0.01

// coordDecimals is the number of decimals polygon coordinates are rounded
// to: the smallest that keeps every ring of the index simple. With two
// decimals the rounding (up to 0.005°, half the tolerance) makes rings of
// neighbouring narrow inlets touch; the generator fails when a ring is not
// simple after rounding (ringValid).
const coordDecimals = 3

// coordScale is 10^coordDecimals.
var coordScale = math.Pow(10, coordDecimals)

// bboxScale rounds bboxes outward to three decimals.
const bboxScale = 1000

// minToleranceDivisor bounds the retries of simplifyRing: the tolerance is
// halved down to simplifyTolerance / minToleranceDivisor.
const minToleranceDivisor = 64

// simplifyRing reduces a ring with Douglas-Peucker, rounds it to
// coordDecimals and removes consecutive duplicates. It returns nil for a ring
// that collapses (fewer than four points or no area left). When the result is
// not a simple ring (ringValid), the tolerance is halved and the ring
// simplified again; it fails when the ring is still invalid at
// tol/minToleranceDivisor. retries counts the halvings.
func simplifyRing(r ring, tol float64) (out ring, retries int, err error) {
	for t := tol; t >= tol/minToleranceDivisor; t /= 2 {
		out = dpRound(r, t)
		if len(out) < 4 || out[0] != out[len(out)-1] || ringArea(out) == 0 {
			return nil, retries, nil
		}
		if ringValid(out) {
			return out, retries, nil
		}
		retries++
	}
	return nil, retries, fmt.Errorf("ring of %d points is not simple after simplification and rounding to %d decimals", len(r), coordDecimals)
}

// dpRound applies Douglas-Peucker at tol, rounds to coordDecimals and removes
// consecutive duplicates.
func dpRound(r ring, tol float64) ring {
	if len(r) < 4 {
		return nil
	}
	keep := make([]bool, len(r))
	keep[0], keep[len(r)-1] = true, true
	type span struct{ a, b int }
	stack := []span{{0, len(r) - 1}}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		maxD, idx := -1.0, -1
		for i := s.a + 1; i < s.b; i++ {
			if d := segmentDistance(r[i], r[s.a], r[s.b]); d > maxD {
				maxD, idx = d, i
			}
		}
		if idx >= 0 && maxD > tol {
			keep[idx] = true
			stack = append(stack, span{s.a, idx}, span{idx, s.b})
		}
	}
	out := make(ring, 0, len(r)/4+4)
	for i, k := range keep {
		if !k {
			continue
		}
		p := point{roundCoord(r[i][0]), roundCoord(r[i][1])}
		if len(out) > 0 && out[len(out)-1] == p {
			continue
		}
		out = append(out, p)
	}
	return out
}

// segmentDistance is the planar distance of p to the segment a-b; for a
// degenerate segment (a closed ring's first chord) the distance to a.
func segmentDistance(p, a, b point) float64 {
	dx, dy := b[0]-a[0], b[1]-a[1]
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return math.Hypot(p[0]-a[0], p[1]-a[1])
	}
	t := ((p[0]-a[0])*dx + (p[1]-a[1])*dy) / l2
	t = math.Max(0, math.Min(1, t))
	return math.Hypot(p[0]-(a[0]+t*dx), p[1]-(a[1]+t*dy))
}

func roundCoord(v float64) float64 { return math.Round(v*coordScale) / coordScale }

// simplifyStats counts what simplify dropped or retried.
type simplifyStats struct {
	Dropped int // rings that collapsed
	Retried int // rings simplified again at a smaller tolerance
}

// simplify simplifies every ring of m. A polygon whose outer ring collapses
// is dropped with its holes; a collapsing hole is dropped alone.
func simplify(m multiPolygon, tol float64) (multiPolygon, simplifyStats, error) {
	var out multiPolygon
	var st simplifyStats
	for _, poly := range m {
		if len(poly) == 0 {
			continue
		}
		outer, retries, err := simplifyRing(poly[0], tol)
		if err != nil {
			return nil, st, err
		}
		if retries > 0 {
			st.Retried++
		}
		if outer == nil {
			st.Dropped += len(poly)
			continue
		}
		p := polygon{outer}
		for _, h := range poly[1:] {
			s, retries, err := simplifyRing(h, tol)
			if err != nil {
				return nil, st, err
			}
			if retries > 0 {
				st.Retried++
			}
			if s == nil {
				st.Dropped++
				continue
			}
			p = append(p, s)
		}
		out = append(out, p)
	}
	return out, st, nil
}

// ringArea is the absolute planar area of r in square degrees (shoelace).
func ringArea(r ring) float64 {
	var s float64
	for i := 0; i+1 < len(r); i++ {
		s += r[i][0]*r[i+1][1] - r[i+1][0]*r[i][1]
	}
	return math.Abs(s) / 2
}

// polygonArea is the outer ring's area minus the holes' areas.
func polygonArea(p polygon) float64 {
	if len(p) == 0 {
		return 0
	}
	a := ringArea(p[0])
	for _, h := range p[1:] {
		a -= ringArea(h)
	}
	return math.Max(a, 0)
}

// emptyBBox is the identity element of extend.
var emptyBBox = bbox{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}

func (b bbox) extendRing(r ring) bbox {
	for _, p := range r {
		b[0] = math.Min(b[0], p[0])
		b[1] = math.Min(b[1], p[1])
		b[2] = math.Max(b[2], p[0])
		b[3] = math.Max(b[3], p[1])
	}
	return b
}

func polygonBBox(p polygon) bbox {
	if len(p) == 0 {
		return emptyBBox
	}
	return emptyBBox.extendRing(p[0])
}

func (b bbox) union(o bbox) bbox {
	return bbox{math.Min(b[0], o[0]), math.Min(b[1], o[1]), math.Max(b[2], o[2]), math.Max(b[3], o[3])}
}

func (b bbox) width() float64 { return b[2] - b[0] }

func (b bbox) intersects(o bbox) bool {
	return b[0] <= o[2] && o[0] <= b[2] && b[1] <= o[3] && o[1] <= b[3]
}

// outward rounds b outward to three decimals.
func (b bbox) outward() bbox {
	return bbox{
		math.Floor(b[0]*bboxScale) / bboxScale,
		math.Floor(b[1]*bboxScale) / bboxScale,
		math.Ceil(b[2]*bboxScale) / bboxScale,
		math.Ceil(b[3]*bboxScale) / bboxScale,
	}
}

// bboxResult is the bbox of an entry and the polygon parts left out of it.
type bboxResult struct {
	BBox    bbox
	Dropped []bbox // bboxes of the parts outside BBox (antimeridian)
}

// entryBBox derives the bbox of m. When the parts span more than 180° of
// longitude (parts on both sides of the antimeridian), only the parts on the
// side with the larger polygon area count: a part belongs to the west side
// when its centre longitude is negative. A single part spanning the whole
// circle (a polar cap) keeps its width; the caller decides about it.
func entryBBox(m multiPolygon) bboxResult {
	all := emptyBBox
	for _, p := range m {
		all = all.union(polygonBBox(p))
	}
	if all.width() <= 180 || len(m) < 2 {
		return bboxResult{BBox: all.outward()}
	}
	west, east := emptyBBox, emptyBBox
	var westArea, eastArea float64
	var westParts, eastParts []bbox
	for _, p := range m {
		pb := polygonBBox(p)
		if (pb[0]+pb[2])/2 < 0 {
			west, westArea = west.union(pb), westArea+polygonArea(p)
			westParts = append(westParts, pb.outward())
		} else {
			east, eastArea = east.union(pb), eastArea+polygonArea(p)
			eastParts = append(eastParts, pb.outward())
		}
	}
	if westArea >= eastArea {
		return bboxResult{BBox: west.outward(), Dropped: eastParts}
	}
	return bboxResult{BBox: east.outward(), Dropped: westParts}
}

// insideRing reports whether p lies inside r (ray casting).
func insideRing(p point, r ring) bool {
	in := false
	for i, j := 0, len(r)-1; i < len(r); j, i = i, i+1 {
		a, b := r[i], r[j]
		if (a[1] > p[1]) != (b[1] > p[1]) &&
			p[0] < (b[0]-a[0])*(p[1]-a[1])/(b[1]-a[1])+a[0] {
			in = !in
		}
	}
	return in
}

// contains reports whether p lies inside m (inside an outer ring and outside
// its holes).
func (m multiPolygon) contains(p point) bool {
	for _, poly := range m {
		if len(poly) == 0 || !insideRing(p, poly[0]) {
			continue
		}
		inHole := false
		for _, h := range poly[1:] {
			if insideRing(p, h) {
				inHole = true
				break
			}
		}
		if !inHole {
			return true
		}
	}
	return false
}

// samplePoints returns grid points inside m, refining the grid until at least
// minSamples points fall inside (or the grid reaches maxGrid per side).
func samplePoints(m multiPolygon) []point {
	const minSamples, startGrid, maxGrid = 200, 40, 640
	b := emptyBBox
	for _, p := range m {
		b = b.union(polygonBBox(p))
	}
	var pts []point
	for n := startGrid; n <= maxGrid; n *= 2 {
		pts = pts[:0]
		dx, dy := b.width()/float64(n), (b[3]-b[1])/float64(n)
		for i := range n {
			for j := range n {
				p := point{b[0] + (float64(i)+0.5)*dx, b[1] + (float64(j)+0.5)*dy}
				if m.contains(p) {
					pts = append(pts, p)
				}
			}
		}
		if len(pts) >= minSamples {
			break
		}
	}
	return pts
}

// coveredShare is the share of samples (points inside some polygon B) that
// lie inside outer, whose bbox is outerBox.
func coveredShare(samples []point, outer multiPolygon, outerBox bbox) float64 {
	if len(samples) == 0 {
		return 0
	}
	in := 0
	for _, p := range samples {
		if p[0] < outerBox[0] || p[0] > outerBox[2] || p[1] < outerBox[1] || p[1] > outerBox[3] {
			continue
		}
		if outer.contains(p) {
			in++
		}
	}
	return float64(in) / float64(len(samples))
}

// ipoint is a rounded point in units of 10^-coordDecimals degrees, so the
// validity tests below are exact.
type ipoint [2]int64

func toInt(p point) ipoint {
	return ipoint{int64(math.Round(p[0] * coordScale)), int64(math.Round(p[1] * coordScale))}
}

// ringValid reports whether r (rounded to coordDecimals) is a simple closed
// ring: at least four points, closed, no repeated consecutive point, a
// non-zero area, and no two segments that touch or cross apart from the
// shared end point of neighbours (which must not fold back onto each other).
func ringValid(fr ring) bool {
	r := make([]ipoint, len(fr))
	for i, p := range fr {
		r[i] = toInt(p)
	}
	n := len(r) - 1 // segments
	if n < 3 || r[0] != r[n] {
		return false
	}
	var area2 int64
	for i := range n {
		if r[i] == r[i+1] {
			return false
		}
		area2 += r[i][0]*r[i+1][1] - r[i+1][0]*r[i][1]
	}
	if area2 == 0 {
		return false
	}
	type seg struct {
		i                      int
		minX, maxX, minY, maxY int64
	}
	segs := make([]seg, n)
	for i := range n {
		a, b := r[i], r[i+1]
		segs[i] = seg{i, min(a[0], b[0]), max(a[0], b[0]), min(a[1], b[1]), max(a[1], b[1])}
	}
	sort.Slice(segs, func(x, y int) bool { return segs[x].minX < segs[y].minX })
	for x := range segs {
		s := segs[x]
		for y := x + 1; y < len(segs) && segs[y].minX <= s.maxX; y++ {
			t := segs[y]
			if t.minY > s.maxY || t.maxY < s.minY {
				continue
			}
			i, j := min(s.i, t.i), max(s.i, t.i)
			a, b, c, d := r[i], r[i+1], r[j], r[j+1]
			switch {
			case j == i+1:
				// Neighbours share b == c; they must not fold back.
				if foldsBack(a, b, d) {
					return false
				}
			case i == 0 && j == n-1:
				// First and last segment share a == d.
				if foldsBack(c, a, b) {
					return false
				}
			default:
				if segmentsTouch(a, b, c, d) {
					return false
				}
			}
		}
	}
	return true
}

// cross is the z component of (b-a) x (c-a).
func cross(a, b, c ipoint) int64 {
	return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0])
}

// foldsBack reports whether the path a-b-c turns back onto itself (collinear,
// with a and c on the same side of b).
func foldsBack(a, b, c ipoint) bool {
	if cross(a, b, c) != 0 {
		return false
	}
	return (a[0]-b[0])*(c[0]-b[0])+(a[1]-b[1])*(c[1]-b[1]) > 0
}

// onSegment reports whether p, collinear with a-b, lies on the segment.
func onSegment(a, b, p ipoint) bool {
	return min(a[0], b[0]) <= p[0] && p[0] <= max(a[0], b[0]) &&
		min(a[1], b[1]) <= p[1] && p[1] <= max(a[1], b[1])
}

// segmentsTouch reports whether the segments a-b and c-d share a point.
func segmentsTouch(a, b, c, d ipoint) bool {
	d1, d2 := cross(c, d, a), cross(c, d, b)
	d3, d4 := cross(a, b, c), cross(a, b, d)
	if ((d1 > 0 && d2 < 0) || (d1 < 0 && d2 > 0)) && ((d3 > 0 && d4 < 0) || (d3 < 0 && d4 > 0)) {
		return true
	}
	return (d1 == 0 && onSegment(c, d, a)) || (d2 == 0 && onSegment(c, d, b)) ||
		(d3 == 0 && onSegment(a, b, c)) || (d4 == 0 && onSegment(a, b, d))
}

// repairShells makes the polygons of m a valid multipolygon or fails. The
// index may list a polygon that lies inside another one of the same entry
// (an island drawn again inside the outline around it); such a nested shell
// adds no area to the union and is dropped. It fails when two rings of m
// (shells or holes, of one polygon or of two) touch or cross, when a hole
// lies outside its shell or inside another hole, and when a nested shell
// contains a hole of the polygon around it (the union is then not one of
// the two). nested counts the dropped polygons; m is not changed.
func repairShells(m multiPolygon) (out multiPolygon, nested int, err error) {
	for i, p := range m {
		for a := range p {
			for b := a + 1; b < len(p); b++ {
				if ringsTouch(p[a], p[b]) {
					return nil, 0, fmt.Errorf("rings %d and %d of polygon %d touch or cross", a, b, i)
				}
			}
			if a == 0 {
				continue
			}
			if !insideRing(p[a][0], p[0]) {
				return nil, 0, fmt.Errorf("hole %d of polygon %d lies outside its shell", a, i)
			}
			for b := 1; b < len(p); b++ {
				if b != a && insideRing(p[a][0], p[b]) {
					return nil, 0, fmt.Errorf("hole %d of polygon %d lies inside hole %d", a, i, b)
				}
			}
		}
	}
	boxes := make([]bbox, len(m))
	for i, p := range m {
		boxes[i] = polygonBBox(p)
	}
	drop := make([]bool, len(m))
	for i := range m {
		for j := i + 1; j < len(m); j++ {
			if !boxes[i].intersects(boxes[j]) {
				continue
			}
			for _, ri := range m[i] {
				for _, rj := range m[j] {
					if ringsTouch(ri, rj) {
						return nil, 0, fmt.Errorf("polygons %d and %d touch or overlap", i, j)
					}
				}
			}
		}
	}
	// No two boundaries meet: each pair is disjoint, or one polygon lies in
	// the other's shell (in its area or in one of its holes).
	for i := range m {
		for j := range m {
			if i == j || !boxes[j].intersects(boxes[i]) || !insideRing(m[i][0][0], m[j][0]) {
				continue
			}
			inHole := false
			for _, h := range m[j][1:] {
				if insideRing(m[i][0][0], h) {
					inHole = true
					break
				}
			}
			if inHole {
				// An island in a lake: a valid separate part.
				continue
			}
			for _, h := range m[j][1:] {
				if insideRing(h[0], m[i][0]) {
					return nil, 0, fmt.Errorf("polygon %d inside polygon %d covers one of its holes", i, j)
				}
			}
			drop[i] = true
		}
	}
	for i, p := range m {
		if drop[i] {
			nested++
			continue
		}
		out = append(out, p)
	}
	return out, nested, nil
}

// ringsTouch reports whether two rings (rounded to coordDecimals) share a
// point.
func ringsTouch(fa, fb ring) bool {
	ba, bb := emptyBBox.extendRing(fa), emptyBBox.extendRing(fb)
	if !ba.intersects(bb) {
		return false
	}
	a, b := make([]ipoint, len(fa)), make([]ipoint, len(fb))
	for i, p := range fa {
		a[i] = toInt(p)
	}
	for i, p := range fb {
		b[i] = toInt(p)
	}
	for i := 0; i+1 < len(a); i++ {
		p, q := a[i], a[i+1]
		for k := 0; k+1 < len(b); k++ {
			r, s := b[k], b[k+1]
			if max(p[0], q[0]) < min(r[0], s[0]) || max(r[0], s[0]) < min(p[0], q[0]) ||
				max(p[1], q[1]) < min(r[1], s[1]) || max(r[1], s[1]) < min(p[1], q[1]) {
				continue
			}
			if segmentsTouch(p, q, r, s) {
				return true
			}
		}
	}
	return false
}
