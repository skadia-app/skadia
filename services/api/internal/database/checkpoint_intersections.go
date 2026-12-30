package database

import (
	"cmp"
	"context"
	"math"
	"slices"
)

type checkpointSide uint8

const (
	checkpointBorder checkpointSide = iota
	checkpointOutside
	checkpointInside
)

// Each span has positive length in time. Isolated contacts have no span.
type checkpointSpan struct {
	from, to float64
	side     checkpointSide
}

// These tolerances absorb floating point error near a boundary (about a
// tenth of a micrometre). They are not an extension of the hit radius.
const (
	checkpointMeterEpsilon  = 1e-7
	checkpointDegreeEpsilon = 1e-12
)

// Express the target unit vector in the local east, north, radial frame
// at a. The difference form retains precision even for very short edges.
func checkpointLocal(a checkpointFix, lat, lng float64) (east, north, radial float64) {
	delta := checkpointRadians(lng - a.Lng)
	sa, ca := math.Sincos(checkpointRadians(a.Lat))
	c := math.Cos(checkpointRadians(lat))
	h := math.Sin(delta / 2)
	north = math.Sin(checkpointRadians(lat-a.Lat)) + 2*sa*c*h*h
	radial = math.Cos(checkpointRadians(lat-a.Lat)) - 2*ca*c*h*h
	return c * math.Sin(delta), north, radial
}

// On the great circle, cos(distance) = cos(cross track) * cos(along track).
// Solve around the closest point, using a sine product instead of subtracting
// near-equal cosines for small radii. Only the short arc [0,length] counts.
func (g checkpointEffectiveGeometry) circleSpans(a, b checkpointFix, dst []checkpointSpan) []checkpointSpan {
	d := checkpointDistanceM(a.Lat, a.Lng, g.lat, g.lng)
	if d > g.radiusM+b.meters+checkpointMeterEpsilon {
		return append(dst, checkpointSpan{0, 1, checkpointOutside})
	}
	if d < g.radiusM-b.meters-checkpointMeterEpsilon {
		return append(dst, checkpointSpan{0, 1, checkpointInside})
	}
	if b.meters == 0 {
		return append(dst, checkpointSpan{0, 1, checkpointBorder})
	}
	e, n, _ := checkpointLocal(a, b.Lat, b.Lng)
	scale := math.Hypot(e, n)
	e, n = e/scale, n/scale
	x, y, z := checkpointLocal(a, g.lat, g.lng)
	along := x*e + y*n
	cross := math.Atan2(math.Abs(x*n-y*e), math.Hypot(along, z))
	center := math.Atan2(along, z)
	r := g.radiusM / checkpointEarthRadiusM
	eps := checkpointMeterEpsilon / checkpointEarthRadiusM
	if math.Abs(cross-math.Pi/2) <= eps && math.Abs(r-math.Pi/2) <= eps {
		return append(dst, checkpointSpan{0, 1, checkpointBorder})
	}
	if r <= cross+eps {
		return append(dst, checkpointSpan{0, 1, checkpointOutside})
	}
	if r >= math.Pi-cross-eps {
		return append(dst, checkpointSpan{0, 1, checkpointInside})
	}
	width := math.Atan2(math.Sqrt(math.Sin(r+cross)*math.Sin(r-cross)), math.Cos(r))
	length := b.meters / checkpointEarthRadiusM
	var cuts [4]float64
	t := append(cuts[:0], 0.0, 1.0)
	for _, angle := range [...]float64{center - width, center + width} {
		offset := math.Remainder(angle, 2*math.Pi)
		if offset > eps && offset < length-eps {
			t = append(t, offset/length)
		}
	}
	slices.Sort(t)
	for i, from := range t[:len(t)-1] {
		to := t[i+1]
		mid := length * (from + to) / 2
		side := checkpointOutside
		if math.Abs(math.Remainder(mid-center, 2*math.Pi)) < width {
			side = checkpointInside
		}
		dst = append(dst, checkpointSpan{from, to, side})
	}
	return dst
}

type checkpointLine struct {
	x, y, dx, dy, length float64
}

// A crossing toggles the interior of a polygon (including its holes).
// Collinear edges instead open and close boundary intervals.
type checkpointCut struct {
	at      float64
	polygon int
	border  int
}

func (l checkpointLine) ringCuts(ctx context.Context, cuts []checkpointCut, polygon int, ring [][]float64) ([]checkpointCut, error) {
	var prevDist, prevAlong float64
	for i, v := range ring {
		if i%256 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		x, y := v[0]-l.x, v[1]-l.y
		dist := (l.dx*y - l.dy*x) / l.length
		along := (l.dx*x + l.dy*y) / (l.length * l.length)
		if math.Abs(dist) <= checkpointDegreeEpsilon {
			dist = 0
		}
		if i > 0 {
			switch {
			case dist == 0 && prevDist == 0:
				cuts = append(cuts, checkpointCut{min(prevAlong, along), polygon, 1}, checkpointCut{max(prevAlong, along), polygon, -1})
			case (dist > 0) != (prevDist > 0):
				// Half-open crossings count a vertex once and a tangent
				// twice or not at all. Retain cuts before the edge to
				// establish the initial state from outside the polygon.
				f := prevAlong + (along-prevAlong)*prevDist/(prevDist-dist)
				if dist == 0 {
					f = along
				}
				cuts = append(cuts, checkpointCut{f, polygon, 0})
			}
		}
		prevDist, prevAlong = dist, along
	}
	return cuts, nil
}

type checkpointCoverage struct {
	inside, border int
	members        []checkpointMember
}

type checkpointMember struct {
	inside  bool
	borders int
}

func (c *checkpointCoverage) apply(cut checkpointCut) {
	m := &c.members[cut.polygon]
	if m.inside && m.borders == 0 {
		c.inside--
	}
	if cut.border == 0 {
		m.inside = !m.inside
	}
	m.borders += cut.border
	c.border += cut.border
	if m.inside && m.borders == 0 {
		c.inside++
	}
}

func (c *checkpointCoverage) side() checkpointSide {
	if c.inside > 0 {
		return checkpointInside
	}
	if c.border > 0 {
		return checkpointBorder
	}
	return checkpointOutside
}

// Sweep once through sorted crossings. A boundary covered by another
// polygon is interior. Work is O(vertices + cuts log cuts) per edge.
func (area checkpointArea) spans(ctx context.Context, a, b checkpointFix, dst []checkpointSpan) ([]checkpointSpan, error) {
	const eps = checkpointDegreeEpsilon
	edge := checkpointBBox{min(a.Lng, b.Lng) - eps, min(a.Lat, b.Lat) - eps, max(a.Lng, b.Lng) + eps, max(a.Lat, b.Lat) + eps}
	if !checkpointBoundsOverlap(area.bounds, edge) {
		return append(dst, checkpointSpan{0, 1, checkpointOutside}), nil
	}
	l := checkpointLine{x: a.Lng, y: a.Lat, dx: b.Lng - a.Lng, dy: b.Lat - a.Lat}
	l.length = math.Hypot(l.dx, l.dy)
	if l.length == 0 {
		return area.stationary(ctx, l, dst)
	}
	var cuts []checkpointCut
	for i, poly := range area.polygons {
		for _, ring := range poly {
			var err error
			cuts, err = l.ringCuts(ctx, cuts, i, ring)
			if err != nil {
				return nil, err
			}
		}
	}
	slices.SortFunc(cuts, func(a, b checkpointCut) int { return cmp.Compare(a.at, b.at) })
	c := checkpointCoverage{members: make([]checkpointMember, len(area.polygons))}
	from := 0.0
	for i, cut := range cuts {
		if i%256 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if (1-cut.at)*l.length <= eps {
			break
		}
		if (cut.at-from)*l.length > eps {
			dst = append(dst, checkpointSpan{from, cut.at, c.side()})
			from = cut.at
		}
		c.apply(cut)
	}
	return append(dst, checkpointSpan{from, 1, c.side()}), nil
}

func (area checkpointArea) stationary(ctx context.Context, l checkpointLine, dst []checkpointSpan) ([]checkpointSpan, error) {
	side := checkpointOutside
	for _, poly := range area.polygons {
		border := false
		for _, ring := range poly {
			for i, v := range ring[1:] {
				if i%256 == 0 && ctx.Err() != nil {
					return nil, ctx.Err()
				}
				p := ring[i]
				dx, dy := v[0]-p[0], v[1]-p[1]
				const eps = checkpointDegreeEpsilon
				if l.x >= min(v[0], p[0])-eps && l.x <= max(v[0], p[0])+eps &&
					l.y >= min(v[1], p[1])-eps && l.y <= max(v[1], p[1])+eps &&
					math.Abs((l.x-p[0])*dy-(l.y-p[1])*dx) <= eps*math.Hypot(dx, dy) {
					border = true
				}
			}
		}
		if border {
			side = checkpointBorder
		} else if checkpointPointInPolygon(l.x, l.y, poly) {
			side = checkpointInside
			break
		}
	}
	return append(dst, checkpointSpan{0, 1, side}), nil
}
