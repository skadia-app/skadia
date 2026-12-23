package importer

import (
	"math"
	"slices"

	"github.com/paulmach/orb"
)

// routeCoverageMaxQueryPoints caps the number of query points per direction.
// Matches the subsampling of GPSOverlapPercent so the per-pair cost stays in
// the same range; only the target side is evaluated at full resolution.
// Part of Tier2CompareVersion.
const routeCoverageMaxQueryPoints = 300

// routeCoverageMaxSegmentM is the longest gap between two consecutive track
// points that still counts as a travelled line. A longer step is a signal loss
// or a recording pause: the straight connection between its endpoints was never
// travelled, so it must not "cover" a different route it happens to cross. Only
// its endpoints count. 500 m is well above regular sampling (1–10 s even at
// 100 km/h stays below 280 m) and well below the gaps that cut across terrain.
//
// Known limit: a recording whose regular point spacing exceeds 500 m (very
// sparse sampling at high speed) degrades to a point-to-point comparison, i.e.
// the behaviour of GPSOverlapPercent; it never scores lower than that.
// Part of Tier2CompareVersion.
const routeCoverageMaxSegmentM = 500.0

// routeCoverageMinCellM is the smallest grid cell edge. Cells must be at least
// the query radius for the 3×3 neighbourhood lookup to be complete; the lower
// bound keeps the number of cells per segment (memory, runtime) small for
// small radii.
const routeCoverageMinCellM = 50.0

// routeCoverageRefSamples caps the number of coordinates used to pick the
// projection's reference point. Part of Tier2CompareVersion.
const routeCoverageRefSamples = 1001

// gpsRoute contains valid coordinates in recording order. breaks lists the
// indices of the first points of subsequent legs, which must not be joined
// to the preceding leg even when the gap is shorter than 500 m.
type gpsRoute struct {
	points []LatLng
	breaks []int
}

// GPSRouteCoverage measures how much of each track runs along the other.
// Up to 300 points of A, subsampled by index, are tested against the full track
// B as a polyline (point-to-segment distance) and vice versa; a point counts as
// covered within radiusM metres. aInB is the share (0–100) of A covered by B,
// bInA the share of B covered by A.
//
// Only the target side is independent of point density. The query side is
// subsampled by index, so it is weighted by recording time: a stop recorded
// as many points weighs more than the same distance ridden.
//
// Unlike GPSOverlapPercent, which compares subsampled points with subsampled
// points, the result does not drop for long tracks where 300 target points lie
// several hundred metres apart. It is meant for fusion candidate search (two
// devices recording the same trip). It must not replace GPSOverlapPercent in
// the import identity check: a polyline distance with a small radius would also
// match a second device on a good GPS fix.
//
// Distances are computed in a local equirectangular projection around the
// tracks (metres). Its scale error is relative (~Δlat·tan(lat)), so for the
// metre-scale distances compared here it stays far below the GPS noise even for
// tracks spanning a few hundred kilometres.
//
// Points with non-finite or out-of-range coordinates are dropped first.
//
// Stored fusion candidates depend on every rule in this file. Changed results
// need a new Tier2CompareVersion.
func GPSRouteCoverage(a, b []LatLng, radiusM float64) (aInB, bInA float64) {
	return routeCoverage(gpsRoute{points: validLatLngs(a)}, gpsRoute{points: validLatLngs(b)}, radiusM)
}

// routeCoverage is GPSRouteCoverage for routes with legs. Changed results need a
// new Tier2CompareVersion; that includes the limits, the projection and the
// segment grid it uses.
func routeCoverage(a, b gpsRoute, radiusM float64) (aInB, bInA float64) {
	if len(a.points) < 2 || len(b.points) < 2 {
		return 0, 0
	}
	if radiusM <= 0 {
		radiusM = 50
	}

	proj := newLocalProjection(a.points, b.points)
	pa := proj.projectAll(a.points)
	pb := proj.projectAll(b.points)

	return routeCoverageDirection(pa, pb, b.breaks, radiusM), routeCoverageDirection(pb, pa, a.breaks, radiusM)
}

// GPSRouteCoveragePercent returns max(A→B, B→A) of GPSRouteCoverage, the same
// asymmetric semantics as GPSOverlapPercent: high when either track lies on
// the other, including a short track inside a long one.
func GPSRouteCoveragePercent(a, b []LatLng, radiusM float64) float64 {
	aInB, bInA := GPSRouteCoverage(a, b, radiusM)
	return math.Max(aInB, bInA)
}

// validLatLngs returns pts without points that cannot be projected: NaN or
// infinite coordinates and values outside |lat| <= 90, |lng| <= 180. The input
// is returned unchanged when every point is valid. Part of Tier2CompareVersion.
func validLatLngs(pts []LatLng) []LatLng {
	valid := func(p LatLng) bool {
		return !math.IsNaN(p.Lat) && !math.IsNaN(p.Lng) &&
			math.Abs(p.Lat) <= 90 && math.Abs(p.Lng) <= 180
	}
	i := slices.IndexFunc(pts, func(p LatLng) bool { return !valid(p) })
	if i < 0 {
		return pts
	}
	out := make([]LatLng, i, len(pts))
	copy(out, pts[:i])
	for _, p := range pts[i+1:] {
		if valid(p) {
			out = append(out, p)
		}
	}
	return out
}

// localProjection maps WGS84 coordinates to a planar metre grid around a
// reference point (equirectangular, x scaled by cos of the reference latitude).
type localProjection struct {
	lat0, lng0 float64
	kx, ky     float64 // metres per degree
}

// newLocalProjection centres the projection on the median latitude and
// longitude of an evenly spaced sample of both tracks. The median keeps single
// outliers (e.g. a stray (0, 0) fix) from shifting the reference latitude and
// with it the east-west scale.
func newLocalProjection(a, b []LatLng) localProjection {
	n := len(a) + len(b)
	step := max(1, n/routeCoverageRefSamples)
	lats := make([]float64, 0, n/step+1)
	lngs := make([]float64, 0, n/step+1)
	for i := 0; i < n; i += step {
		var p LatLng
		if i < len(a) {
			p = a[i]
		} else {
			p = b[i-len(a)]
		}
		lats = append(lats, p.Lat)
		lngs = append(lngs, p.Lng)
	}
	slices.Sort(lats)
	slices.Sort(lngs)
	lat0 := lats[len(lats)/2]
	ky := orb.EarthRadius * math.Pi / 180
	return localProjection{
		lat0: lat0,
		// Longitudes are taken relative to a track point and wrapped into
		// (-180, 180], so tracks crossing the antimeridian stay contiguous.
		lng0: lngs[len(lngs)/2],
		kx:   ky * math.Cos(lat0*math.Pi/180),
		ky:   ky,
	}
}

func (p localProjection) projectAll(pts []LatLng) []orb.Point {
	out := make([]orb.Point, len(pts))
	for i, q := range pts {
		dLng := q.Lng - p.lng0
		if dLng > 180 {
			dLng -= 360
		} else if dLng <= -180 {
			dLng += 360
		}
		out[i] = orb.Point{dLng * p.kx, (q.Lat - p.lat0) * p.ky}
	}
	return out
}

// segmentGrid is a uniform grid over projected segments. The cell size is at
// least the query radius (see routeCoverageMinCellM), so every segment within the radius of a query point
// has its bounding box in one of the 3×3 cells around that point.
type segmentGrid struct {
	cell  float64
	segs  [][2]orb.Point
	cells map[uint64][]int32
}

func cellKey(ix, iy int64) uint64 {
	return uint64(uint32(int32(ix)))<<32 | uint64(uint32(int32(iy)))
}

func newSegmentGrid(track []orb.Point, cell float64, breaks ...int) *segmentGrid {
	g := &segmentGrid{
		cell:  cell,
		segs:  make([][2]orb.Point, 0, len(track)),
		cells: make(map[uint64][]int32, len(track)/4+1),
	}
	maxSegSq := routeCoverageMaxSegmentM * routeCoverageMaxSegmentM
	n := len(track)
	for i := range n {
		p := track[i]
		if len(breaks) > 0 && breaks[0] == i+1 {
			breaks = breaks[1:]
		} else if i+1 < n {
			q := track[i+1]
			dx, dy := q[0]-p[0], q[1]-p[1]
			if dx*dx+dy*dy <= maxSegSq {
				g.add(p, q)
				continue
			}
		}
		// Last point or the start of a gap: keep the point itself. A point
		// at the end of a gap is added again as the start of its next segment.
		if !g.lastEndsAt(p) {
			g.add(p, p)
		}
	}
	return g
}

// lastEndsAt reports whether the previously added segment already ends at p,
// so the point itself does not need a degenerate segment of its own.
func (g *segmentGrid) lastEndsAt(p orb.Point) bool {
	if len(g.segs) == 0 {
		return false
	}
	return g.segs[len(g.segs)-1][1] == p
}

func (g *segmentGrid) add(p, q orb.Point) {
	idx := int32(len(g.segs))
	g.segs = append(g.segs, [2]orb.Point{p, q})
	x0, x1 := g.index(min(p[0], q[0])), g.index(max(p[0], q[0]))
	y0, y1 := g.index(min(p[1], q[1])), g.index(max(p[1], q[1]))
	for ix := x0; ix <= x1; ix++ {
		for iy := y0; iy <= y1; iy++ {
			k := cellKey(ix, iy)
			g.cells[k] = append(g.cells[k], idx)
		}
	}
}

func (g *segmentGrid) index(v float64) int64 {
	return int64(math.Floor(v / g.cell))
}

// within reports whether any indexed segment lies within radius of p.
func (g *segmentGrid) within(p orb.Point, radius float64) bool {
	rSq := radius * radius
	cx, cy := g.index(p[0]), g.index(p[1])
	for ix := cx - 1; ix <= cx+1; ix++ {
		for iy := cy - 1; iy <= cy+1; iy++ {
			for _, si := range g.cells[cellKey(ix, iy)] {
				s := g.segs[si]
				if pointSegmentDistSq(p, s[0], s[1]) <= rSq {
					return true
				}
			}
		}
	}
	return false
}

func pointSegmentDistSq(p, a, b orb.Point) float64 {
	dx, dy := b[0]-a[0], b[1]-a[1]
	px, py := p[0]-a[0], p[1]-a[1]
	if l := dx*dx + dy*dy; l > 0 {
		t := max(0, min(1, (px*dx+py*dy)/l))
		px -= t * dx
		py -= t * dy
	}
	return px*px + py*py
}

// routeCoverageDirection returns the share (0–100) of up to 300 points of from,
// subsampled by index, that lie within radius of the polyline to.
func routeCoverageDirection(from, to []orb.Point, breaks []int, radius float64) float64 {
	g := newSegmentGrid(to, max(radius, routeCoverageMinCellM), breaks...)
	query := from
	if len(query) > routeCoverageMaxQueryPoints {
		step := float64(len(from)) / routeCoverageMaxQueryPoints
		query = make([]orb.Point, routeCoverageMaxQueryPoints)
		for i := range query {
			query[i] = from[int(float64(i)*step)]
		}
	}
	covered := 0
	for _, p := range query {
		if g.within(p, radius) {
			covered++
		}
	}
	return float64(covered) / float64(len(query)) * 100
}
