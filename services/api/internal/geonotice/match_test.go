package geonotice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/paulmach/orb"
)

// at places metres east and north of an invented origin on the map.
func at(x, y float64) orb.Point {
	f := flatAt(orb.Point{9, 47})
	return orb.Point{9 + x/f.kx, 47 + y/metresPerDegree}
}

// path is a line through points in metres: x1, y1, x2, y2, …
func path(xy ...float64) orb.LineString {
	line := make(orb.LineString, len(xy)/2)
	for i := range line {
		line[i] = at(xy[2*i], xy[2*i+1])
	}
	return line
}

func wavy(line orb.LineString, metres float64) orb.LineString {
	random := rand.New(rand.NewPCG(1, 2))
	f := flatAt(line[0])
	var out orb.LineString
	for _, p := range chop(f.line(line), false) {
		m := p.middle()
		out = append(out, orb.Point{line[0][0] + (m[0]+(random.Float64()*2-1)*metres)/f.kx, line[0][1] + (m[1]+(random.Float64()*2-1)*metres)/metresPerDegree})
	}
	return out
}

// spansOf compares a route with one closure among the ways.
func spansOf(t *testing.T, c candidate, ways map[int64]orb.LineString, lines ...orb.LineString) []Stretch {
	t.Helper()
	parts, boxes, err := Route{Lines: lines}.parts()
	if err != nil {
		t.Fatal(err)
	}
	known := surroundings{ways, map[int64][]int64{}}
	for i := range boxes {
		n := int64(i + 1)
		c.boxes = append(c.boxes, n)
		known.near[n] = slices.Collect(maps.Keys(ways))
	}
	stretches, err := c.stretches(t.Context(), parts, boxes, known)
	if err != nil {
		t.Fatal(err)
	}
	return stretches
}

func TestRouteOnAClosure(t *testing.T) {
	trail := path(0, 0, 1000, 0)
	type ways = map[int64]orb.LineString
	named := func(start, end float64) candidate {
		return candidate{areas: []orb.Geometry{path(1000*start, 0, 1000*end, 0)}, sections: []wayShare{{1, start, end}}}
	}
	lines := func(l ...orb.LineString) []orb.Geometry { return []orb.Geometry{orb.MultiLineString(l)} }
	square := orb.Polygon{orb.Ring(path(200, -100, 600, -100, 600, 100, 200, 100, 200, -100))}
	oneWay := func(c candidate) candidate { c.oneWay = true; return c }
	for _, c := range []struct {
		name  string
		c     candidate
		ways  ways
		route []orb.LineString
		want  [][2]float64 // from and to in metres, a sample more or less
	}{
		{"along a closed section", named(.2, .5), ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 500}}},
		{"against its direction", named(.2, .5), ways{1: trail}, []orb.LineString{path(1000, 0, 0, 0)}, [][2]float64{{500, 800}}},
		{"a start behind the end", named(.5, .2), ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 500}}},
		{"the open rest of the same way", named(.2, .5), ways{1: trail}, []orb.LineString{path(520, 0, 1000, 0)}, nil},
		{"there and back", named(.2, .5), ways{1: trail}, []orb.LineString{path(0, 0, 600, 0, 0, 0)}, [][2]float64{{200, 500}, {700, 1000}}},
		{"back at once within it", named(.2, .5), ways{1: trail}, []orb.LineString{path(0, 0, 400, 0, 0, 0)}, [][2]float64{{200, 600}}},
		{"named twice", candidate{areas: lines(trail), sections: []wayShare{{1, .2, .5}, {1, .2, .5}}}, ways{1: trail}, []orb.LineString{path(200, 0, 500, 0)}, [][2]float64{{0, 300}}},

		{"only a crossing", named(0, 1), ways{1: trail, 2: path(500, -300, 500, 300)}, []orb.LineString{path(500, -300, 500, 300)}, nil},
		{"a crossing at a sharp angle", named(0, 1), ways{1: trail, 2: path(0, -200, 1000, 200)}, []orb.LineString{path(0, -200, 1000, 200)}, nil},
		{"ends just behind the start of the closure", named(.2, .5), ways{1: trail}, []orb.LineString{path(0, 0, 222, 0)}, nil},
		{"goes further", named(.2, .5), ways{1: trail}, []orb.LineString{path(0, 0, 245, 0)}, [][2]float64{{200, 245}}},
		{"a parallel way 5 m beside", named(0, 1), ways{1: trail, 2: path(0, 5, 1000, 5)}, []orb.LineString{path(0, 5, 1000, 5)}, nil},
		{"a parallel way 12 m beside", named(0, 1), ways{1: trail, 2: path(0, 12, 1000, 12)}, []orb.LineString{path(0, 12, 1000, 12)}, nil},
		{"a recorded line beside the closed one of two parallel ways", named(0, 1), ways{1: trail, 2: path(0, 12, 1000, 12)}, []orb.LineString{path(0, 3, 1000, 3)}, [][2]float64{{0, 1000}}},
		{"beside the way, but no other is there", named(0, 1), ways{1: trail}, []orb.LineString{path(0, 14, 1000, 14)}, [][2]float64{{0, 1000}}},
		{"too far beside", named(0, 1), ways{1: trail}, []orb.LineString{path(0, 17, 1000, 17)}, nil},
		{"a straight line across the closure", named(0, 1), ways{1: trail}, []orb.LineString{path(300, -400, 500, 400)}, nil},
		{"two sharp bends side by side", candidate{areas: lines(path(0, 0, 200, 0)), sections: []wayShare{{1, 0, 1}}},
			ways{1: path(0, 0, 200, 0), 2: path(200, 0, 0, 20), 3: path(0, 20, 200, 40)},
			[]orb.LineString{path(200, 0, 0, 20, 200, 40)}, nil},

		{"an inaccurate recording", named(.2, .5), ways{1: trail}, []orb.LineString{wavy(trail, 3)}, [][2]float64{{200, 500}}},
		{"a gap of a short bridge", candidate{areas: lines(path(0, 0, 400, 0), path(425, 0, 1000, 0)), sections: []wayShare{{1, 0, .4}, {1, .425, 1}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{0, 1000}}},
		{"a longer gap", candidate{areas: lines(path(0, 0, 400, 0), path(450, 0, 1000, 0)), sections: []wayShare{{1, 0, .4}, {1, .45, 1}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{0, 400}, {450, 1000}}},
		{"a closed bridge of 20 m", named(.5, .52), ways{1: trail}, []orb.LineString{trail}, [][2]float64{{500, 520}}},
		{"a short closure named three times", candidate{areas: lines(path(500, 0, 520, 0)), sections: []wayShare{{1, .5, .52}, {1, .5, .52}, {1, .52, .5}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{500, 520}}},
		{"less than half of it", named(.5, .54), ways{1: trail}, []orb.LineString{path(0, 0, 512, 0)}, nil},

		{"the published line lies beside the way", candidate{areas: lines(path(0, 40, 1000, 40)), sections: []wayShare{{1, 0, 1}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{0, 1000}}},
		{"the way has moved since", candidate{areas: lines(path(0, 200, 1000, 200)), sections: []wayShare{{1, 0, 1}}}, ways{1: trail, 2: path(0, 205, 1000, 205)}, []orb.LineString{trail}, nil},
		{"and the line counts instead", candidate{areas: lines(path(0, 200, 1000, 200)), sections: []wayShare{{1, 0, 1}}}, ways{1: trail, 2: path(0, 205, 1000, 205)}, []orb.LineString{path(0, 205, 1000, 205)}, [][2]float64{{0, 1000}}},
		// The line counts from where it is further than sameWay from the way that is left.
		{"one of two ways is missing", candidate{areas: lines(path(0, 0, 2000, 0)), sections: []wayShare{{1, 0, 1}, {9, 0, 1}}}, ways{1: trail, 3: path(1000, 0, 2000, 0)}, []orb.LineString{path(0, 0, 2000, 0)}, [][2]float64{{0, 1000}, {1050, 2000}}},
		{"a section without length", candidate{areas: lines(path(200, 0, 500, 0)), sections: []wayShare{{1, .3, .3}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 500}}},
		{"no ways named, the line 20 m beside", candidate{areas: lines(path(200, 20, 500, 20))}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 500}}},
		{"no ways named, the line on the neighbour", candidate{areas: lines(path(200, 12, 500, 12))}, ways{1: trail, 2: path(0, 12, 1000, 12)}, []orb.LineString{trail}, nil},
		{"no ways in the database", named(.2, .5), nil, []orb.LineString{path(0, 10, 1000, 10)}, [][2]float64{{200, 500}}},

		{"one way, along it", oneWay(named(.2, .5)), ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 500}}},
		{"one way, against it", oneWay(named(.2, .5)), ways{1: trail}, []orb.LineString{path(1000, 0, 0, 0)}, nil},
		{"one way against the nodes, along the nodes", oneWay(named(.5, .2)), ways{1: trail}, []orb.LineString{trail}, nil},
		{"one way against the nodes, along the closure", oneWay(named(.5, .2)), ways{1: trail}, []orb.LineString{path(1000, 0, 0, 0)}, [][2]float64{{500, 800}}},
		{"one way without a section", candidate{oneWay: true, areas: lines(path(200, 0, 500, 0))}, ways{1: trail}, []orb.LineString{path(1000, 0, 0, 0)}, [][2]float64{{500, 800}}},

		{"through an area", candidate{areas: []orb.Geometry{square}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 600}}},
		{"on an open road through an area with named ways", candidate{areas: []orb.Geometry{square}, sections: []wayShare{{2, 0, 1}}}, ways{1: trail, 2: path(300, 50, 500, 50)}, []orb.LineString{trail}, nil},
		{"on the named way in the area", candidate{areas: []orb.Geometry{square}, sections: []wayShare{{2, 0, 1}, {9, 0, 1}}}, ways{1: trail, 2: path(300, 50, 500, 50)}, []orb.LineString{path(300, 50, 500, 50)}, [][2]float64{{0, 200}}},
		{"an area whose ways are all missing", candidate{areas: []orb.Geometry{square}, sections: []wayShare{{9, 0, 1}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{200, 600}}},
		{"past an area", candidate{areas: []orb.Geometry{square}}, ways{1: trail}, []orb.LineString{path(0, 105, 1000, 105)}, nil},

		{"past a point", candidate{areas: []orb.Geometry{at(500, 12)}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{500, 500}}},
		{"past a point there and back", candidate{areas: []orb.Geometry{at(500, 12)}}, ways{1: trail}, []orb.LineString{path(0, 0, 700, 0, 0, 0)}, [][2]float64{{500, 500}, {900, 900}}},
		{"a point further away", candidate{areas: []orb.Geometry{at(500, 18)}}, ways{1: trail}, []orb.LineString{trail}, nil},
		{"a point that closes a whole way", candidate{areas: []orb.Geometry{at(500, 5)}, sections: []wayShare{{1, 0, 1}}}, ways{1: trail}, []orb.LineString{path(0, 0, 300, 0)}, [][2]float64{{0, 300}}},
		{"a point and a line that closes a part of the way", candidate{areas: append(lines(path(0, 0, 300, 0)), at(100, 5)), sections: []wayShare{{1, 0, 1}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{0, 350}}},
		{"a line on one way and a point on another", candidate{areas: append(lines(path(0, 500, 300, 500)), at(100, 5)), sections: []wayShare{{2, 0, 1}, {1, 0, 1}}}, ways{1: trail, 2: path(0, 500, 300, 500)}, []orb.LineString{trail}, [][2]float64{{0, 1000}}},
		{"a point whose way is missing", candidate{areas: []orb.Geometry{at(500, 5)}, sections: []wayShare{{9, 0, 1}}}, ways{1: trail}, []orb.LineString{trail}, [][2]float64{{500, 500}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := spansOf(t, c.c, c.ways, c.route...)
			ok := len(got) == len(c.want)
			for i := 0; ok && i < len(got); i++ {
				ok = math.Abs(got[i].FromM-c.want[i][0]) <= 11 && math.Abs(got[i].ToM-c.want[i][1]) <= 11
			}
			if !ok {
				t.Errorf("got %s, want %v", summary(got), c.want)
			}
		})
	}
}

func summary(stretches []Stretch) (out string) {
	for _, s := range stretches {
		out += fmt.Sprintf("[%d: %.0f–%.0f, %d points] ", s.Line, s.FromM, s.ToM, len(s.Path))
	}
	return out
}

// The part between two lines of a route is not known, so nothing is drawn or
// found there.
func TestLinesOfARouteStayApart(t *testing.T) {
	trail := path(0, 0, 1000, 0)
	c := candidate{areas: []orb.Geometry{trail}, sections: []wayShare{{1, 0, 1}}}
	ways := map[int64]orb.LineString{1: trail}
	if got := spansOf(t, c, ways, path(300, -500, 300, 0), path(700, 0, 700, 500)); len(got) != 0 {
		t.Errorf("in the gap: %s", summary(got))
	}
	got := spansOf(t, c, ways, path(0, 0, 200, 0), path(700, 0, 900, 0, 900, 300))
	if len(got) != 2 || got[0].Line != 0 || got[1].Line != 1 || got[1].FromM != 0 || math.Abs(got[1].ToM-200) > 11 {
		t.Errorf("on both sides of the gap: %s", summary(got))
	}
}

func TestComparingStopsInTime(t *testing.T) {
	parts, boxes, err := Route{Lines: []orb.LineString{path(0, 0, 1000, 0)}}.parts()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := candidate{boxes: []int64{1}, areas: []orb.Geometry{path(0, 0, 1000, 0)}}
	if got, err := c.stretches(ctx, parts, boxes, surroundings{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %s, %v", summary(got), err)
	}
}

func TestStretchFollowsTheRoute(t *testing.T) {
	route := path(0, 0, 300, 0, 300, 400, 900, 400)
	c := candidate{areas: []orb.Geometry{path(300, 0, 300, 400)}}
	got := spansOf(t, c, nil, route)
	if len(got) != 1 {
		t.Fatalf("got %s", summary(got))
	}
	line, at := route, lengthsAlong(route, metresBetween)
	if want := cut(line, at, got[0].FromM, got[0].ToM); len(got[0].Path) != len(want) || len(want) < 2 {
		t.Errorf("the path has %d points, want %d", len(got[0].Path), len(want))
	}
	if p := cut(line, at, 500, 500); len(p) != 1 {
		t.Errorf("a place has %d points", len(p))
	}
}

func TestRouteLimits(t *testing.T) {
	many := make(orb.LineString, MaxRoutePoints+1)
	for i := range many {
		many[i] = orb.Point{9, 47}
	}
	for name, lines := range map[string][]orb.LineString{
		"nothing":            nil,
		"one point":          {{{9, 47}}},
		"off the map":        {{{9, 47}, {9, 89}}},
		"around the world":   {{{179.9, 0}, {-179.9, 0}}},
		"across the earth":   {{{-120, 10}, {30, 40}}},
		"too many points":    {many},
		"too long in pieces": {{{0, 0}, {6, 0}}, {{0, 1}, {6, 1}}},
	} {
		if _, _, err := (Route{Lines: lines}).parts(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if parts, boxes, err := (Route{Lines: []orb.LineString{{{9, 47}, {9, 47}}}}).parts(); err != nil || len(parts) != 1 || len(boxes) != 0 {
		t.Errorf("a route without length: %d parts, %d boxes, %v", len(parts), len(boxes), err)
	}
}
