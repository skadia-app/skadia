package geonotice

import (
	"math"
	"slices"
	"sort"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"
)

// How a route is compared with a closed way. Lengths are metres.
const (
	sampleStep = 10
	// maxBeside is how far a route may lie beside a closed way it runs on.
	maxBeside = 15
	// closerWay is how much closer another way may be before the route counts
	// as running on that one.
	closerWay = 1
	// sameWay is how far a named way section may lie from the geometry of its
	// notice. Further away the way was moved since the notice was written.
	sameWay = 50
	// maxSnap is how far the line of a notice is moved onto a way.
	maxSnap = 25
	// minStretch is the shortest stretch that counts, and the longest gap
	// within one. Of a closure shorter than twice that, half is enough.
	minStretch = 30
)

// sameDirection is the cosine of the largest angle, 35 degrees, between two
// lines that run along each other.
var sameDirection = math.Cos(35 * math.Pi / 180)

const metresPerDegree = 111_195

// flat projects places near an origin to metres. Distances of some metres
// stay accurate as far as one notice reaches.
type flat struct {
	origin orb.Point
	kx     float64
}

func flatAt(origin orb.Point) flat {
	return flat{origin, metresPerDegree * math.Cos(origin.Lat()*math.Pi/180)}
}

func (f flat) point(p orb.Point) orb.Point {
	return orb.Point{(p[0] - f.origin[0]) * f.kx, (p[1] - f.origin[1]) * metresPerDegree}
}

func (f flat) line(points []orb.Point) orb.LineString {
	line := make(orb.LineString, len(points))
	for i, p := range points {
		line[i] = f.point(p)
	}
	return line
}

// piece is a short straight part of a line.
type piece struct {
	a, b    orb.Point
	forward bool // applies only in the direction from a to b
}

func (p piece) length() float64 { return planar.Distance(p.a, p.b) }
func (p piece) middle() orb.Point {
	return orb.Point{(p.a[0] + p.b[0]) / 2, (p.a[1] + p.b[1]) / 2}
}

// along reports whether q runs along p, in the direction of p if p applies
// only in that one.
func (p piece) along(q piece) bool {
	cos := (p.b[0]-p.a[0])*(q.b[0]-q.a[0]) + (p.b[1]-p.a[1])*(q.b[1]-q.a[1])
	if !p.forward {
		cos = math.Abs(cos)
	}
	return cos >= sameDirection*p.length()*q.length() && cos != 0
}

// nearest returns the point of the piece that is nearest to p.
func (p piece) nearest(q orb.Point) orb.Point {
	dx, dy := p.b[0]-p.a[0], p.b[1]-p.a[1]
	square := dx*dx + dy*dy
	if square == 0 {
		return p.a
	}
	t := min(max(((q[0]-p.a[0])*dx+(q[1]-p.a[1])*dy)/square, 0), 1)
	return orb.Point{p.a[0] + t*dx, p.a[1] + t*dy}
}

// pieces is an index of pieces by their place.
type pieces map[[2]int32][]piece

const cellSize = 30

func cellOf(p orb.Point) [2]int32 {
	return [2]int32{int32(math.Floor(p[0] / cellSize)), int32(math.Floor(p[1] / cellSize))}
}

// add indexes the piece in every cell its bounds touch, long ones in parts.
func (ps pieces) add(p piece) {
	n := max(1, int(math.Ceil(p.length()/cellSize)))
	for i := range n {
		from, to := float64(i)/float64(n), float64(i+1)/float64(n)
		dx, dy := p.b[0]-p.a[0], p.b[1]-p.a[1]
		part := piece{orb.Point{p.a[0] + dx*from, p.a[1] + dy*from}, orb.Point{p.a[0] + dx*to, p.a[1] + dy*to}, p.forward}
		lo := cellOf(orb.Point{min(part.a[0], part.b[0]), min(part.a[1], part.b[1])})
		hi := cellOf(orb.Point{max(part.a[0], part.b[0]), max(part.a[1], part.b[1])})
		for x := lo[0]; x <= hi[0]; x++ {
			for y := lo[1]; y <= hi[1]; y++ {
				ps[[2]int32{x, y}] = append(ps[[2]int32{x, y}], part)
			}
		}
	}
}

func (ps pieces) addLine(line orb.LineString) {
	for i := 1; i < len(line); i++ {
		if line[i] != line[i-1] {
			ps.add(piece{a: line[i-1], b: line[i]})
		}
	}
}

// near returns the piece nearest to the middle of q, up to a distance, and how
// far it is. With direction only pieces that q runs along count.
func (ps pieces) near(q piece, limit float64, direction bool) (best piece, distance float64, ok bool) {
	m := q.middle()
	lo, hi := cellOf(orb.Point{m[0] - limit, m[1] - limit}), cellOf(orb.Point{m[0] + limit, m[1] + limit})
	distance = limit
	for x := lo[0]; x <= hi[0]; x++ {
		for y := lo[1]; y <= hi[1]; y++ {
			for _, p := range ps[[2]int32{x, y}] {
				if direction && !p.along(q) {
					continue
				}
				if d := planar.Distance(p.nearest(m), m); d < distance || d == distance && !ok {
					best, distance, ok = p, d, true
				}
			}
		}
	}
	return best, distance, ok
}

// lengthsAlong returns the length of the line up to each of its points.
func lengthsAlong(line []orb.Point, distance func(a, b orb.Point) float64) []float64 {
	at := make([]float64, len(line))
	for i := 1; i < len(line); i++ {
		at[i] = at[i-1] + distance(line[i-1], line[i])
	}
	return at
}

// pointAt returns the point at a length along a line and the number of the
// first point of the line that is not before it.
func pointAt(line []orb.Point, at []float64, length float64) (orb.Point, int) {
	i := min(max(sort.SearchFloat64s(at, length), 1), len(line)-1)
	a, b, f := line[i-1], line[i], 0.0
	if at[i] > at[i-1] {
		f = min(max((length-at[i-1])/(at[i]-at[i-1]), 0), 1)
	}
	return orb.Point{a[0] + (b[0]-a[0])*f, a[1] + (b[1]-a[1])*f}, i
}

// cut returns the part of a line between two lengths along it.
func cut(line []orb.Point, at []float64, from, to float64) orb.LineString {
	start, i := pointAt(line, at, from)
	end, j := pointAt(line, at, to)
	out := append(orb.LineString{start}, line[i:max(i, j)]...)
	return slices.Compact(append(out, end))
}

// sample is a short part of a line, with its place along it in metres.
type sample struct {
	a, b     orb.Point
	from, to float64
}

// divide cuts a line into samples of about sampleStep. at are the lengths
// along the line up to each point.
func divide(line []orb.Point, at []float64) []sample {
	if len(line) < 2 || at[len(at)-1] == 0 {
		return nil
	}
	total := at[len(at)-1]
	n := max(1, int(math.Round(total/sampleStep)))
	samples := make([]sample, n)
	s := sample{b: line[0]}
	for k := range samples {
		s = sample{a: s.b, from: s.to, to: total * float64(k+1) / float64(n)}
		s.b, _ = pointAt(line, at, s.to)
		samples[k] = s
	}
	return samples
}

// chop cuts a line in metres into pieces.
func chop(line orb.LineString, forward bool) []piece {
	samples := divide(line, lengthsAlong(line, planar.Distance))
	out := make([]piece, len(samples))
	for i, s := range samples {
		out[i] = piece{s.a, s.b, forward}
	}
	return out
}

// section is a section of a way as it lies today.
type section struct {
	line       orb.LineString
	start, end float64
}

// published is the geometry of a notice, in metres around an origin.
type published struct {
	lines    []orb.LineString
	polygons []orb.Polygon
	points   []orb.Point
}

func (f flat) published(areas []orb.Geometry) (g published) {
	for _, area := range areas {
		switch a := area.(type) {
		case orb.Point:
			g.points = append(g.points, f.point(a))
		case orb.LineString:
			g.lines = append(g.lines, f.line(a))
		case orb.MultiLineString:
			for _, l := range a {
				g.lines = append(g.lines, f.line(l))
			}
		case orb.Polygon:
			g.polygons = append(g.polygons, f.polygon(a))
		case orb.MultiPolygon:
			for _, p := range a {
				g.polygons = append(g.polygons, f.polygon(p))
			}
		}
	}
	return g
}

// closed is what one notice closes, in metres around an origin.
type closed struct {
	pieces   pieces
	length   float64 // of the pieces
	polygons []orb.Polygon
	points   []orb.Point
}

func (c *closed) add(p piece) {
	c.pieces.add(p)
	c.length += p.length()
}

// closedBy finds out what a notice closes. The named sections of ways are more
// accurate than the geometry of a notice, which may lie beside the way. They
// count as far as they lie at that geometry; where it has no section it counts
// itself, moved onto the way it runs along.
func closedBy(g published, sections []section, oneWay bool, ways pieces) closed {
	c := closed{pieces: pieces{}, polygons: g.polygons, points: g.points}
	named := pieces{}
	for _, p := range g.named(sections, oneWay) {
		named.add(p)
		c.add(p)
	}
	if len(named) > 0 {
		c.polygons, c.points = nil, nil
	}
	for _, l := range g.lines {
		for _, p := range chop(l, false) {
			if _, _, ok := named.near(p, sameWay, false); ok {
				continue
			}
			if way, _, ok := ways.near(p, maxSnap, true); ok {
				p = p.onto(way)
			}
			c.add(p)
		}
	}
	return c
}

// named returns the pieces of the sections that lie at the geometry. A point
// says nothing about the length: a section that only lies at one counts whole.
func (g published) named(sections []section, oneWay bool) (out []piece) {
	lines := pieces{}
	for _, l := range g.lines {
		lines.addLine(l)
	}
	atShape := func(p piece) bool {
		if _, _, ok := lines.near(p, sameWay, false); ok {
			return true
		}
		m := p.middle()
		return slices.ContainsFunc(g.polygons, func(a orb.Polygon) bool {
			return planar.PolygonContains(a, m) || planar.DistanceFrom(a, m) <= sameWay
		})
	}
	atPoint := func(p piece) bool {
		return slices.ContainsFunc(g.points, func(q orb.Point) bool { return planar.Distance(p.nearest(q), q) <= sameWay })
	}
	for _, s := range sections {
		section := chop(s.closed(), oneWay)
		found := len(out)
		for _, p := range section {
			if atShape(p) {
				out = append(out, p)
			}
		}
		if len(out) == found && slices.ContainsFunc(section, atPoint) {
			out = append(out, section...)
		}
	}
	return out
}

func (f flat) polygon(g orb.Polygon) orb.Polygon {
	out := make(orb.Polygon, len(g))
	for i, ring := range g {
		out[i] = orb.Ring(f.line(ring))
	}
	return out
}

// closed returns the closed part of the way, from its start to its end.
func (s section) closed() orb.LineString {
	at := lengthsAlong(s.line, planar.Distance)
	total := at[len(at)-1]
	if s.start == s.end || total == 0 {
		return nil
	}
	line := cut(s.line, at, min(s.start, s.end)*total, max(s.start, s.end)*total)
	if s.start > s.end {
		slices.Reverse(line)
	}
	return line
}

// onto moves a piece onto a way it runs along and turns it in its direction.
func (p piece) onto(way piece) piece {
	m, length, half := way.nearest(p.middle()), way.length(), p.length()/2
	dx, dy := (way.b[0]-way.a[0])/length*half, (way.b[1]-way.a[1])/length*half
	return piece{a: orb.Point{m[0] - dx, m[1] - dy}, b: orb.Point{m[0] + dx, m[1] + dy}}
}

// span is a part of a route between two lengths along it.
type span struct{ from, to float64 }

// spansOn returns where consecutive samples of a route run on what is closed.
// ways are all ways around: a route closer to another way runs on that one.
func (c closed) spansOn(f flat, samples []sample, ways pieces) []span {
	onLines := func(p piece) bool {
		_, distance, ok := c.pieces.near(p, maxBeside, true)
		if !ok {
			return false
		}
		_, other, found := ways.near(p, maxBeside, true)
		return !found || distance <= other+closerWay
	}
	inArea := func(p piece) bool {
		return slices.ContainsFunc(c.polygons, func(g orb.Polygon) bool { return planar.PolygonContains(g, p.middle()) })
	}
	least := float64(minStretch)
	if len(c.polygons) == 0 {
		least = min(least, c.length/2)
	}
	var spans []span
	var length float64 // on the closure, of the last span
	finish := func() {
		// Rounding of the samples must not lose a stretch of exactly that length.
		if len(spans) > 0 && length < least-.01 {
			spans = spans[:len(spans)-1]
		}
		length = 0
	}
	for _, s := range samples {
		p := piece{a: f.point(s.a), b: f.point(s.b)}
		if !onLines(p) && !inArea(p) {
			continue
		}
		if length == 0 || s.from-spans[len(spans)-1].to > minStretch {
			finish()
			spans = append(spans, span{from: s.from})
		}
		spans[len(spans)-1].to = s.to
		length += s.to - s.from
	}
	finish()
	for _, q := range c.points {
		spans = append(spans, passing(f, samples, q)...)
	}
	return spans
}

// passing returns where a route passes a point, each time once.
func passing(f flat, samples []sample, q orb.Point) (places []span) {
	best, last := math.Inf(1), math.Inf(-1)
	for _, s := range samples {
		p := piece{a: f.point(s.a), b: f.point(s.b)}
		n := p.nearest(q)
		d := planar.Distance(n, q)
		if d > maxBeside {
			continue
		}
		at := s.from
		if l := p.length(); l > 0 {
			at += (s.to - s.from) * planar.Distance(p.a, n) / l
		}
		switch {
		case s.from-last > minStretch:
			places, best = append(places, span{at, at}), d
		case d < best:
			places[len(places)-1], best = span{at, at}, d
		}
		last = s.to
	}
	return places
}
