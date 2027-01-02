package routing

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The nearest node to the place is node 1, but the nearest way is the one
// between nodes 2 and 3, which the path 1-2-3-0 uses from west to east. The
// search takes handle 0 for no edge, so node 0 is the end of the path.
//
//	   1
//	  /
//	 /   place
//	2------------3------0
func wayBelowNearestNode() (*UnifiedRouter, LatLon) {
	g := makeTestGraph(
		[][3]float64{{47.002, 11.01, 5000}, {47.0045, 11.0, 5000}, {47.002, 10.995, 5000}, {47.002, 11.005, 5000}},
		[][4]int{
			{0, 3, 37915, 16}, {3, 0, 37915, 16},
			{1, 2, 47100, 16}, {2, 1, 47100, 16},
			{2, 3, 75830, 16}, {3, 2, 75830, 16},
		},
	)
	return newTestRouter(g), LatLon{Lat: 47.003, Lon: 11.0}
}

func pathFrom(t *testing.T, r *UnifiedRouter, place LatLon, toLat, toLon float64) (*reachableState, uint32) {
	t.Helper()
	nodes, rs, _, err := r.FindReachableWithCoords(context.Background(), place.Lat, place.Lon, simpleCostConfig(), 1e6)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		if math.Abs(node.Lat-toLat)+math.Abs(node.Lon-toLon) < 1e-6 {
			return rs, node.StateSlabIDs[0]
		}
	}
	t.Fatal("target not reachable")
	return nil, 0
}

func TestReconstructFromPlace_DoesNotGoBackAndForth(t *testing.T) {
	r, place := wayBelowNearestNode()
	rs, target := pathFrom(t, r, place, 47.002, 11.01)

	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	lengthM := haversineSum([]LatLonEle{{Lat: 47.002, Lon: 11.0}, {Lat: 47.002, Lon: 11.01}})
	assertInDelta(t, lengthM, haversineSum(route.Coordinates), 2, "line")
	assertInDelta(t, lengthM, route.DistanceM, 2, "distance")
	assertInDelta(t, lengthM+haversineSum(route.ApproachFrom), route.TotalDistanceM, 2, "total")
	for i := 1; i < len(route.Coordinates); i++ {
		if route.Coordinates[i].Lon < route.Coordinates[i-1].Lon-1e-7 {
			t.Fatalf("line goes back at %d", i)
		}
	}
	assertWaysCoverLine(t, route)
}

// assertWaysCoverLine checks that the way details cover the line once, from its
// start to its end.
func assertWaysCoverLine(t *testing.T, route *RouteResult) {
	t.Helper()
	var endIdx int
	var endM float64
	for _, s := range route.Segments {
		if s.FromIdx != endIdx {
			t.Fatalf("way details continue at %d, want %d", s.FromIdx, endIdx)
		}
		assertInDelta(t, endM, s.FromDistM, 1, "start of the way")
		endIdx, endM = s.ToIdx, s.ToDistM
	}
	assertInDelta(t, haversineSum(route.Coordinates), endM, 2, "end of the ways")
	if endIdx != len(route.Coordinates)-1 || len(route.EdgeCoordStart) != len(route.EdgeTags1) || route.EdgeCoordStart[0] != 0 {
		t.Fatalf("ways end at %d of %d points, edges start at %v", endIdx, len(route.Coordinates), route.EdgeCoordStart)
	}
}

// A foreign way passes 6 m from the node where the first part ends. It is only
// connected at its far end.
func TestReconstructFromPlace_EndsAtTheNodeItself(t *testing.T) {
	g := makeTestGraph(
		[][3]float64{
			{47.002, 11.02, 5000}, {47.002, 11.0, 5000}, {47.002, 11.01, 5000},
			{47.00205, 11.00995, 5000}, {47.00205, 11.0106, 5000}, {47.012, 11.0106, 5000}, {47.012, 11.02, 5000},
		},
		[][4]int{
			{0, 2, 75800, 16}, {2, 0, 75800, 16}, {1, 2, 75800, 16}, {2, 1, 75800, 16},
			{3, 4, 4930, 16}, {4, 3, 4930, 16}, {4, 5, 110600, 16}, {5, 4, 110600, 16},
			{5, 6, 71200, 16}, {6, 5, 71200, 16}, {6, 0, 111200, 16}, {0, 6, 111200, 16},
		},
	)
	r, place := newTestRouter(g), LatLon{Lat: 47.0035, Lon: 11.003}
	rs, target := pathFrom(t, r, place, 47.002, 11.02)
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	lengthM := haversineSum([]LatLonEle{{Lat: 47.002, Lon: 11.003}, {Lat: 47.002, Lon: 11.02}})
	assertInDelta(t, lengthM, haversineSum(route.Coordinates), 2, "line")
	assertInDelta(t, lengthM, route.DistanceM, 2, "distance")
	assertWaysCoverLine(t, route)
	for _, s := range route.Segments {
		if s.FromIdx == s.ToIdx {
			t.Errorf("way without length: %+v", s)
		}
	}
}

func TestReconstructFromPlace_BetweenTwoNodes(t *testing.T) {
	r, _ := wayBelowNearestNode()
	for name, tc := range map[string]struct {
		place  LatLon
		target [2]float64
	}{
		"path begins with the rest of the way":     {LatLon{Lat: 47.002, Lon: 10.998}, [2]float64{47.002, 11.01}},
		"path begins away from the way":            {LatLon{Lat: 47.002, Lon: 10.998}, [2]float64{47.0045, 11.0}},
		"path is only the rest of the way":         {LatLon{Lat: 47.002, Lon: 11.006}, [2]float64{47.002, 11.01}},
		"beside the way, close enough to be on it": {LatLon{Lat: 47.0015, Lon: 10.998}, [2]float64{47.002, 11.01}},
	} {
		t.Run(name, func(t *testing.T) {
			rs, target := pathFrom(t, r, tc.place, tc.target[0], tc.target[1])
			route, err := r.ReconstructFromPlace(context.Background(), rs, target, tc.place, simpleCostConfig())
			if err != nil || route == nil {
				t.Fatalf("route %v, err %v", route, err)
			}
			direct, err := r.RouteVia(context.Background(), []LatLon{tc.place, {Lat: tc.target[0], Lon: tc.target[1]}}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			assertInDelta(t, tc.place.Lon, route.Coordinates[0].Lon, 1e-5, "start of the line")
			assertInDelta(t, direct.DistanceM, haversineSum(route.Coordinates), 2, "line")
			assertInDelta(t, direct.DistanceM, route.DistanceM, 2, "distance")
			if len(route.EdgeHandles) > 1 {
				assertInDelta(t, 1, float64(route.AvgFlat()), 0.05, "quality of the ways")
			}
			if route.Segments[0].Highway != "path" {
				t.Errorf("first way is %q, want path", route.Segments[0].Highway)
			}
			assertWaysCoverLine(t, route)
		})
	}
}

func TestReconstructFromPlace_AtNodeKeepsThePath(t *testing.T) {
	r, _ := wayBelowNearestNode()
	for name, place := range map[string]LatLon{
		"at the node":                      {Lat: 47.0045, Lon: 11.0},
		"beside it, close enough to be it": {Lat: 47.005, Lon: 11.0},
	} {
		rs, target := pathFrom(t, r, place, 47.002, 11.01)
		route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
		if route != nil || err != nil {
			t.Fatalf("%s: route %v, err %v, want neither", name, route, err)
		}
	}
}

// A way that is not connected there passes 6 m from the node. Snapping may pick
// it, but the place is the node.
func TestReconstructFromPlace_AtNodeBesideAnotherWay(t *testing.T) {
	r := newTestRouter(makeTestGraph(
		[][3]float64{{47.00195, 10.985, 5000}, {47.00195, 11.0015, 5000}, {47.002, 11.0, 5000}, {47.002, 11.02, 5000}},
		[][4]int{{0, 1, 125100, 16}, {1, 0, 125100, 16}, {2, 3, 151600, 16}, {3, 2, 151600, 16}},
	))
	place := LatLon{Lat: 47.002, Lon: 11.0}
	rs, target := pathFrom(t, r, place, 47.002, 11.02)
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if route != nil || err != nil {
		t.Fatalf("route %v, err %v, want neither", route, err)
	}
}

// The loop turns at the node the search started from.
func TestReconstructFromPlace_EmptyPath(t *testing.T) {
	r, _ := wayBelowNearestNode()
	place := LatLon{Lat: 47.002, Lon: 10.998}
	rs, target := pathFrom(t, r, place, 47.002, 10.995)
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if err != nil || route == nil {
		t.Fatalf("route %v, err %v", route, err)
	}
	assertInDelta(t, 227.5, route.DistanceM, 2, "distance")
	assertInDelta(t, 10.998, route.Coordinates[0].Lon, 1e-6, "start of the line")
	assertInDelta(t, 10.995, route.Coordinates[len(route.Coordinates)-1].Lon, 1e-6, "end of the line")
	assertWaysCoverLine(t, route)
}

func TestSharedWayBackM(t *testing.T) {
	mPerDeg := haversineSum([]LatLonEle{{}, {Lon: 1}})
	line := func(meters ...float64) (out []LatLonEle) {
		for _, m := range meters {
			out = append(out, LatLonEle{Lon: m / mPerDeg})
		}
		return out
	}
	aside := func(m, asideM float64) LatLonEle { return LatLonEle{Lon: m / mPerDeg, Lat: asideM / mPerDeg} }
	for name, tc := range map[string]struct {
		line, next []LatLonEle
		want       float64
	}{
		"straight on":                 {line(0, 1000), line(1000, 2000), 0},
		"back over the whole way":     {line(0, 1000), line(1000, 0), 1000},
		"back over a part of a way":   {line(400, 1000), line(1000, 0), 600},
		"copy that drifts 0.7 m away": {line(0, 1000), []LatLonEle{aside(1000, 0), aside(0, 0.7)}, 714},
		"back 10 m, then aside":       {line(0, 1000), append(line(1000, 990), aside(990, 300)), 10},
		"back 49 m, then aside":       {line(0, 1000), append(line(1000, 951), aside(951, 300)), 49},
		"shorter than the comparison": {line(980, 1000), line(1000, 0), 20},
		"other points on the way":     {line(0, 300, 1000), line(1000, 900, 700, 0), 1000},
		"repeated point at the end":   {line(0, 1000, 1000), line(1000, 0), 1000},
		"small bend at the start":     {line(0, 1000), append(line(1000), aside(999, 2), aside(990, 110)), 0},
		"to the side":                 {line(0, 1000), append(line(1000), aside(1000, 1000)), 0},
		"no line":                     {nil, line(1000, 0), 0},
		"single point":                {line(1000), line(1000, 0), 0},
	} {
		if got := sharedWayBackM(slices.Concat(tc.line, tc.next), len(tc.line)); math.Abs(got-tc.want) > 0.6 {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestReturnsOnWayOut(t *testing.T) {
	mPerDeg := haversineSum([]LatLonEle{{}, {Lon: 1}})
	line := func(meters ...float64) (out []LatLonEle) {
		for _, m := range meters {
			out = append(out, LatLonEle{Lon: m / mPerDeg})
		}
		return out
	}
	other := LatLonEle{Lon: 500 / mPerDeg, Lat: 100 / mPerDeg}
	for name, tc := range map[string]struct {
		out, back []LatLonEle
		want      bool
	}{
		"back on itself":                {line(0, 400, 1000), line(1000, 400, 0), true},
		"ends beside the first node":    {line(0, 400, 1000), line(1000, 400, 0, 1.5), true},
		"begins beside the last node":   {line(0.3, 0, 400, 1000), line(1000, 400, 0), true},
		"ends before the first node":    {line(0, 400, 1000), line(1000, 400, 1.5), true},
		"other points on the way":       {line(0, 700, 1000), line(1000, 300, 0), true},
		"another way back":              {line(0, 1000), []LatLonEle{line(1000)[0], other, line(0)[0]}, false},
		"another way for the last part": {line(0, 400, 1000), append(line(1000, 400), LatLonEle{Lon: 200 / mPerDeg, Lat: 50 / mPerDeg}, LatLonEle{}), false},
		"goes on past the start":        {line(400, 1000), line(1000, 400, 0), false},
		"no way out":                    {nil, line(1000, 0), false},
		"no way back":                   {line(0, 1000), nil, false},
	} {
		back := &RouteResult{Coordinates: tc.back}
		if got := MergeLegs([]*RouteResult{{Coordinates: tc.out}, back}).ReturnsOnWayOut(back); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// testWay is a way of a test graph, with the points between its two nodes.
type testWay struct {
	from, to int
	between  [][2]float64
	oneway   bool
	tags     *graph.RawTags // a path without them
}

// makeWays builds a graph whose ways have the length of their lines. The search
// takes handle 0 for no edge, so a way far away from the others comes first.
func makeWays(nodes [][2]float64, ways []testWay) *graph.Graph {
	all := [][3]float64{{46.5, 11.5, 5000}, {46.5, 11.501, 5000}}
	for _, n := range nodes {
		all = append(all, [3]float64{n[0], n[1], 5000})
	}
	edges, lines := [][4]int{{0, 1, 7650, 16}, {1, 0, 7650, 16}}, map[[3]int][][][2]float64{}
	for _, w := range ways {
		line := slices.Concat([][2]float64{nodes[w.from]}, w.between, [][2]float64{nodes[w.to]})
		cm, from, to := lengthCm(line), w.from+2, w.to+2
		tags1 := uint64(graph.HighwayPath)
		if w.tags != nil {
			tags1 = graph.EncodeOSMTags(w.tags)
		}
		edges = append(edges, [4]int{from, to, cm, int(tags1)})
		lines[[3]int{from, to, cm}] = append(lines[[3]int{from, to, cm}], line)
		if !w.oneway {
			edges = append(edges, [4]int{to, from, cm, int(graph.OppositeDirection(tags1))})
			back := slices.Clone(line)
			slices.Reverse(back)
			lines[[3]int{to, from, cm}] = append(lines[[3]int{to, from, cm}], back)
		}
	}
	g := makeTestGraph(all, edges)
	for node := range g.NodeCount {
		for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
			// Ways of equal length between two nodes keep their order.
			key := [3]int{int(node), int(g.Targets[edge]), int(g.EdgeDist[edge])}
			var line [][2]float64
			if len(lines[key]) > 0 {
				line, lines[key] = lines[key][0], lines[key][1:]
			}
			for _, p := range line {
				g.EdgeGeomLat = append(g.EdgeGeomLat, int32(math.Round(p[0]*1e7)))
				g.EdgeGeomLon = append(g.EdgeGeomLon, int32(math.Round(p[1]*1e7)))
			}
			g.EdgeGeomOff[edge+1] = uint32(len(g.EdgeGeomLat))
		}
	}
	g.Grid = graph.BuildSpatialIndex(g, 0.01)
	return g
}

func lengthCm(line [][2]float64) int {
	coords := make([]LatLonEle, len(line))
	for i, p := range line {
		coords[i] = LatLonEle{Lat: p[0], Lon: p[1]}
	}
	return int(math.Round(haversineSum(coords) * 100))
}

// pathOver returns the search result for a path over the given nodes. Between
// two nodes it takes the first way.
func pathOver(t *testing.T, r *UnifiedRouter, nodes ...int) (*reachableState, uint32) {
	t.Helper()
	rs := &reachableState{fronts: map[uint64]*paretoFront{}}
	id := func(node int) uint64 { return uint64(node + 2) }
	last, _ := rs.tryInsert(id(nodes[0]), paretoState{parentStateID: rootStateID})
	for i := 1; i < len(nodes); i++ {
		state, found := rs.slab.states[last], false
		r.reader.ForEachEdge(id(nodes[i-1]), func(ev EdgeView) {
			if ev.Target == id(nodes[i]) && !found {
				found = true
				state.dist += float32(ev.Dist) / 100
				state.handle = ev.ElevHandle
			}
		})
		if !found {
			t.Fatalf("no way from node %d to node %d", nodes[i-1], nodes[i])
		}
		state.parentStateID, state.cost = last, state.dist
		last = uint32(len(rs.slab.states))
		state.nodeID = id(nodes[i])
		rs.slab.states = append(rs.slab.states, state)
	}
	return rs, last
}

// assertLine checks that a route leads over the given points, and nowhere else.
func assertLine(t *testing.T, route *RouteResult, want ...[2]float64) {
	t.Helper()
	if route == nil {
		t.Fatal("no route")
	}
	lengthM := float64(lengthCm(want)) / 100
	assertInDelta(t, lengthM, haversineSum(route.Coordinates), 2, "line")
	assertInDelta(t, lengthM, route.DistanceM, 2, "distance")
	next := 0
	for _, c := range route.Coordinates {
		if next < len(want) && math.Abs(c.Lat-want[next][0])+math.Abs(c.Lon-want[next][1]) < 2e-6 {
			next++
		}
	}
	if next < len(want) {
		t.Errorf("line does not lead over %v: %v", want[next], route.Coordinates)
	}
	assertWaysCoverLine(t, route)
	for _, s := range route.Segments {
		if s.FromDistM == s.ToDistM {
			t.Errorf("way without length: %+v", s)
		}
	}
}

func TestReconstructFromPlace_WhereThePathMeetsTheWay(t *testing.T) {
	// The place is on the way from A (0) to B (1).
	a, b := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}
	place := [2]float64{47.0, 11.003}
	north, east := [2]float64{47.02, 11.005}, [2]float64{47.0, 11.03}
	near := [2]float64{47.0015, 11.003} // not connected with the place directly
	arc := [2]float64{47.005, 11.005}
	detour := [2]float64{47.03, 11.0}
	split := [2]float64{47.0, 10.99987}         // 10 m from A
	copied := [][2]float64{{47.000004, 11.003}} // on another copy of the way, 0.4 m beside the place

	for name, tc := range map[string]struct {
		nodes [][2]float64
		ways  []testWay
		path  []int
		want  [][2]float64 // no points: the path keeps its start
	}{
		"over the end near the search start": {
			[][2]float64{a, b, north}, []testWay{{from: 0, to: 1}, {from: 0, to: 2}},
			[]int{0, 2}, [][2]float64{place, a, north},
		},
		"over the way": {
			[][2]float64{a, b, east}, []testWay{{from: 0, to: 1}, {from: 1, to: 2}},
			[]int{0, 1, 2}, [][2]float64{place, b, east},
		},
		"over the way in the other direction": {
			[][2]float64{a, b, north}, []testWay{{from: 0, to: 1}, {from: 0, to: 2}},
			[]int{1, 0, 2}, [][2]float64{place, a, north},
		},
		"over one end and much later the other": {
			[][2]float64{a, b, north, east}, []testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 2, to: 1}, {from: 1, to: 3}},
			[]int{0, 2, 1, 3}, [][2]float64{place, a, north, b, east},
		},
		"over another way between the same ends": {
			[][2]float64{a, b, east}, []testWay{{from: 0, to: 1, between: [][2]float64{arc}}, {from: 0, to: 1}, {from: 1, to: 2}},
			[]int{0, 1, 2}, [][2]float64{place, a, arc, b, east},
		},
		"over the way, with another one between the same ends": {
			[][2]float64{a, b, east}, []testWay{{from: 0, to: 1}, {from: 0, to: 1, between: [][2]float64{arc}}, {from: 1, to: 2}},
			[]int{0, 1, 2}, [][2]float64{place, b, east},
		},
		"over a way in its only direction": {
			[][2]float64{a, b, east}, []testWay{{from: 0, to: 1, oneway: true}, {from: 1, to: 2}},
			[]int{0, 1, 2}, [][2]float64{place, b, east},
		},
		"first over a short piece to the way": {
			[][2]float64{a, b, east, near}, []testWay{{from: 0, to: 1}, {from: 3, to: 0}, {from: 1, to: 2}},
			[]int{3, 0, 1, 2}, [][2]float64{place, b, east},
		},
		"first over a long piece to the way": {
			[][2]float64{a, b, east, near, detour}, []testWay{{from: 0, to: 1}, {from: 3, to: 4}, {from: 4, to: 0}, {from: 1, to: 2}},
			[]int{3, 4, 0, 1, 2}, nil,
		},
		"far away on the ways, close by air": {
			[][2]float64{a, b, near, {47.004, 11.003}, detour}, []testWay{{from: 0, to: 1}, {from: 2, to: 3}, {from: 3, to: 4}, {from: 4, to: 0}},
			[]int{2, 3}, nil,
		},
		"a little farther away than the path is long": {
			[][2]float64{a, b, near, {47.03, 11.003}, {47.03, 10.9995}}, []testWay{{from: 0, to: 1}, {from: 2, to: 3}, {from: 3, to: 4}, {from: 4, to: 0}},
			[]int{2, 3}, nil,
		},
		"over the way after a turn around a block": {
			[][2]float64{a, b, {47.0, 10.995}, {47.001, 10.994}, {46.999, 10.994}, east},
			[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 2, to: 3}, {from: 3, to: 4}, {from: 4, to: 2}, {from: 1, to: 5}},
			[]int{0, 2, 3, 4, 2, 0, 1, 5}, nil,
		},
		"back over a copy of the way with other nodes": {
			[][2]float64{a, b, {47.0, 11.015}, {47.0, 10.9}}, []testWay{{from: 0, to: 1}, {from: 1, to: 2}, {from: 2, to: 3, between: copied}},
			[]int{1, 2, 3}, nil,
		},
		"back over a copy of the way after a turn around a block": {
			[][2]float64{a, b, {47.0, 10.995}, {47.001, 10.994}, {46.999, 10.994}, east},
			[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 2, to: 3}, {from: 3, to: 4}, {from: 4, to: 2}, {from: 2, to: 5, between: copied}},
			[]int{0, 2, 3, 4, 2, 5}, nil,
		},
		"back over a part of the way after a turn around a block": {
			[][2]float64{a, b, {47.001, 10.999}, {46.999, 10.999}, {47.0, 11.001}, {47.02, 11.001}},
			[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 2, to: 3}, {from: 3, to: 0}, {from: 0, to: 4}, {from: 4, to: 5}},
			[]int{0, 2, 3, 0, 4, 5}, nil,
		},
		"around a block and on over a side way": {
			[][2]float64{a, b, {47.001, 10.999}, {46.999, 10.999}, north},
			[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 2, to: 3}, {from: 3, to: 0}, {from: 0, to: 4}},
			[]int{0, 2, 3, 0, 4}, [][2]float64{place, a, {47.001, 10.999}, {46.999, 10.999}, a, north},
		},
		"over the way after a detour that goes back": {
			[][2]float64{a, b, north, east}, []testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 1, to: 3}},
			[]int{0, 2, 0, 1, 3}, nil,
		},
		"not over the way, first piece turns back shortly": {
			[][2]float64{a, b, near, split, north, {47.002, 10.99987}},
			[]testWay{{from: 0, to: 1}, {from: 0, to: 3}, {from: 2, to: 5}, {from: 5, to: 3}, {from: 5, to: 4}},
			[]int{2, 5, 4}, [][2]float64{place, a, split, {47.002, 10.99987}, north},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestRouter(makeWays(tc.nodes, tc.ways))
			rs, target := pathOver(t, r, tc.path...)
			route, err := r.ReconstructFromPlace(context.Background(), rs, target, LatLon{Lat: place[0], Lon: place[1]}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if route != nil {
					t.Fatalf("path lost its first part: %v", route.Coordinates)
				}
				return
			}
			assertLine(t, route, tc.want...)
		})
	}
}

// Two ways join A and B, and the path takes the first one. It is only left out
// up to the place when the place is on it.
func TestReconstructFromPlace_BesideAnotherWayBetweenTheSameEnds(t *testing.T) {
	a, b, east := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}, [2]float64{47.0, 11.03}
	north, south, onSouth := [2]float64{47.005, 11.005}, [2]float64{46.995, 11.005}, [2]float64{46.997, 11.003}
	onWay := [2]float64{47.0, 11.003}
	for name, tc := range map[string]struct {
		first, second [][2]float64
		place         [2]float64
		want          [][2]float64
	}{
		"equally long ways":                {[][2]float64{north}, [][2]float64{south}, onSouth, [][2]float64{onSouth, a, north, b, east}},
		"ways with the same first section": {[][2]float64{{47.0, 11.0015}, north}, nil, onWay, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestRouter(makeWays([][2]float64{a, b, east},
				[]testWay{{from: 0, to: 1, between: tc.first}, {from: 0, to: 1, between: tc.second}, {from: 1, to: 2}}))
			rs, target := pathOver(t, r, 0, 1, 2)
			route, err := r.ReconstructFromPlace(context.Background(), rs, target, LatLon{Lat: tc.place[0], Lon: tc.place[1]}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if route != nil {
					t.Fatalf("path lost its first part: %v", route.Coordinates)
				}
				return
			}
			assertLine(t, route, tc.want...)
		})
	}
}

// The search starts at the node north of the place. The path from there to the
// way is shorter than the one over the place only with the 99 m between the
// place and the way.
func TestReconstructFromPlace_WayToThePlaceCounts(t *testing.T) {
	a, b, north := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}, [2]float64{47.00225, 11.003}
	west := [2]float64{47.0, 10.98}
	r := newTestRouter(makeWays([][2]float64{a, b, north, west},
		[]testWay{{from: 0, to: 1}, {from: 2, to: 0, between: [][2]float64{{47.00198, 11.0005}}}, {from: 0, to: 3}}))
	rs, target := pathOver(t, r, 2, 0, 3)
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, LatLon{Lat: 47.00089, Lon: 11.003}, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	assertLine(t, route, [2]float64{47.0, 11.003}, a, west)
}

// Every route begins at the nearer end of a way, also of a way that only leads
// away from there.
func TestReconstructFromPlace_OnewayLikeOtherRoutes(t *testing.T) {
	a, b, north := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}, [2]float64{47.02, 11.005}
	r := newTestRouter(makeWays([][2]float64{a, b, north}, []testWay{{from: 0, to: 1, oneway: true}, {from: 0, to: 2}, {from: 1, to: 2}}))
	rs, target := pathOver(t, r, 0, 2)
	place := LatLon{Lat: 47.0, Lon: 11.0003}
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.RouteVia(context.Background(), []LatLon{place, {Lat: north[0], Lon: north[1]}}, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	assertLine(t, route, [2]float64{place.Lat, place.Lon}, a, north)
	assertInDelta(t, other.DistanceM, route.DistanceM, 1, "distance of another route")
}

// The path does not touch the way at the place, 150 m away.
func TestReconstructFromPlace_ApproachBeforeAnotherWayToThePath(t *testing.T) {
	a, b, far := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}, [2]float64{47.0, 10.98}
	near, join, north := [2]float64{47.003, 11.003}, [2]float64{47.003, 11.0}, [2]float64{47.03, 11.0}
	r := newTestRouter(makeWays([][2]float64{a, b, far, near, join, north},
		[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 3, to: 4}, {from: 0, to: 4}, {from: 4, to: 5}}))
	rs, target := pathOver(t, r, 3, 4, 5)
	place := LatLon{Lat: 47.00135, Lon: 11.003}
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	assertLine(t, route, [2]float64{47.0, 11.003}, a, join, north)
	if len(route.ApproachFrom) < 2 || !samePoint(route.ApproachFrom[0], place) {
		t.Fatalf("approach %v does not begin at the place", route.ApproachFrom)
	}
	assertInDelta(t, route.DistanceM+150, route.TotalDistanceM, 2, "total")
}

func samePoint(c LatLonEle, p LatLon) bool {
	return math.Abs(c.Lat-p.Lat)+math.Abs(c.Lon-p.Lon) < 2e-7
}

// The path goes 30 m of the first piece back, before it turns off.
func TestReconstructFromPlace_DoesNotGoBackShortly(t *testing.T) {
	a, b, turn := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}, [2]float64{47.0, 10.99}
	stub, near, north := [2]float64{47.0, 10.9896}, [2]float64{47.0015, 11.003}, [2]float64{47.03, 10.99}
	r := newTestRouter(makeWays(
		[][2]float64{a, b, turn, stub, near, north},
		[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 2, to: 3}, {from: 4, to: 3}, {from: 2, to: 5}},
	))
	rs, target := pathOver(t, r, 4, 3, 2, 5)
	place := LatLon{Lat: 47.0, Lon: 11.003}
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	assertLine(t, route, [2]float64{47.0, 11.003}, a, turn, north)
}

// The nearest point of the ways is a junction, away from the place.
func TestReconstructFromPlace_BeginsAtAJunctionOfTheWay(t *testing.T) {
	a, b, west := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.01}, [2]float64{47.0, 10.98}
	r := newTestRouter(makeWays(
		[][2]float64{a, b, west},
		[]testWay{{from: 0, to: 1}, {from: 0, to: 2, between: [][2]float64{{46.999, 10.999}}}},
	))
	for name, tc := range map[string]struct {
		path []int
		want [][2]float64
	}{
		"path over the way":   {[]int{0, 1}, [][2]float64{a, b}},
		"path away from it":   {[]int{0, 2}, [][2]float64{a, {46.999, 10.999}, west}},
		"path over both ways": {[]int{1, 0, 2}, [][2]float64{a, {46.999, 10.999}, west}},
	} {
		t.Run(name, func(t *testing.T) {
			rs, target := pathOver(t, r, tc.path...)
			route, err := r.ReconstructFromPlace(context.Background(), rs, target, LatLon{Lat: 47.0009, Lon: 11.0}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			assertLine(t, route, tc.want...)
		})
	}
}

// newTestRouterWithTiles splits a graph at the border between two tiles. Each
// tile has all ways that touch it or its surroundings.
func newTestRouterWithTiles(t *testing.T, g *graph.Graph, tiles ...uint32) *UnifiedRouter {
	t.Helper()
	graphs := map[uint32]*graph.Graph{}
	for _, tileID := range tiles {
		graphs[tileID] = g
	}
	return newTestRouterWithTileGraphs(t, graphs)
}

// newTestRouterWithTileGraphs cuts each tile out of its own graph, so that two
// tiles can split a way at different nodes.
func newTestRouterWithTileGraphs(t *testing.T, graphs map[uint32]*graph.Graph) *UnifiedRouter {
	t.Helper()
	dir := t.TempDir()
	for tileID, g := range graphs {
		box := graph.TileBBoxExpanded(tileID, graph.BorderBuffer)
		inside := func(node uint32) bool {
			lat, lon := float64(g.NodeLat[node])/1e7, float64(g.NodeLon[node])/1e7
			return lat >= box[0] && lat <= box[2] && lon >= box[1] && lon <= box[3]
		}
		var nodes [][3]float64
		var edges [][4]int
		local := map[uint32]int{}
		add := func(node uint32) int {
			if _, ok := local[node]; !ok {
				local[node] = len(nodes)
				nodes = append(nodes, [3]float64{(float64(g.NodeLat[node]) + 0.5) / 1e7, (float64(g.NodeLon[node]) + 0.5) / 1e7, float64(g.NodeEle[node])})
			}
			return local[node]
		}
		for node := range g.NodeCount {
			for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
				if to := g.Targets[edge]; inside(node) || inside(to) {
					edges = append(edges, [4]int{add(node), add(to), int(g.EdgeDist[edge]), int(g.EdgeTags1[edge])})
				}
			}
		}
		tile := makeTestGraph(nodes, edges)
		if slices.Min(tile.NodeEle) < slices.Max(tile.NodeEle) {
			addSlopes(tile, 0)
		}
		tile.TileID, tile.Version = tileID, graph.FormatVersion
		border := graph.IdentifyBorderNodes(tileID, tile.NodeLat, tile.NodeLon, graph.BorderBuffer)
		tile.BorderIndex = graph.BuildBorderNodeIndex(border, tile.NodeLat, tile.NodeLon)
		tile.IsBorder = make([]bool, tile.NodeCount)
		for _, node := range border {
			tile.IsBorder[node] = true
		}
		if err := graph.Serialize(tile, filepath.Join(dir, tileName(tileID))); err != nil {
			t.Fatal(err)
		}
	}
	return NewUnifiedRouter(NewTiledGraphReader(dir, 100_000_000), 4, 2, nil)
}

// Every tile has its own IDs for the nodes and ways near a border. A path can
// change between them at any node.
func TestReconstructFromPlace_NearATileBorder(t *testing.T) {
	south, north := graph.TileIDFromCoord(46.5, 11.5), graph.TileIDFromCoord(47.5, 11.5)
	// The nearest node (4) is not on the nearest way, between 0 and 1.
	whole := makeWays(
		[][2]float64{{47.0005, 11.495}, {47.0005, 11.505}, {47.0005, 11.51}, {46.999, 11.505}, {47.003, 11.5}},
		[]testWay{{from: 4, to: 0}, {from: 0, to: 1}, {from: 1, to: 2}, {from: 1, to: 3}},
	)
	r := newTestRouterWithTiles(t, whole, south, north)
	cfg := simpleCostConfig()

	var checked, changes int
	for _, place := range []LatLon{{Lat: 47.0014, Lon: 11.5}, {Lat: 47.0014, Lon: 11.4995}, {Lat: 47.0002, Lon: 11.503}, {Lat: 46.9995, Lon: 11.505}} {
		nodes, rs, _, err := r.FindReachableWithCoords(context.Background(), place.Lat, place.Lon, cfg, 1e5)
		if err != nil {
			t.Fatal(err)
		}
		ve, err := r.snapToEdge(place.Lat, place.Lon, cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, node := range nodes {
			for _, id := range node.StateSlabIDs {
				_, path, _, err := reconstructPathWithNodes(rs, id)
				if err != nil {
					t.Fatal(err)
				}
				if len(path) == 1 {
					continue // It ends where the search started, beside the way.
				}
				seen, twice := map[int64]bool{}, false
				for _, node := range path {
					key := nodeKey(r.reader, node)
					twice = twice || seen[key]
					seen[key] = true
				}
				if twice {
					continue // The path itself goes back, to the other ID of a node.
				}
				if i, end := firstEndOnPath(r.reader, ve, path); i >= 0 && path[i] != end {
					changes++
				}
				route, err := r.ReconstructFromPlace(context.Background(), rs, id, place, cfg)
				if err != nil {
					t.Fatal(err)
				}
				if route == nil {
					t.Fatal("path does not begin at the place")
				}
				checked++
				assertInDelta(t, haversineSum(route.Coordinates), route.DistanceM, 2, "distance")
				assertWaysCoverLine(t, route)
				if goesBackAndForth(route.Coordinates) {
					t.Errorf("line goes back and forth: %v", route.Coordinates)
				}
			}
		}
	}
	if checked == 0 || changes == 0 {
		t.Fatalf("%d paths, %d with the ID of the other tile: not the case to test", checked, changes)
	}
}

// The tile north of the border splits the way between A and B at N, where a side
// way begins. The tile south of it does not know N, and its copy of the way is
// nearer to the place. Ways from there to N lead over A or B and past the place.
func TestReconstructFromPlace_WaySplitDifferentlyInTwoTiles(t *testing.T) {
	a, b := [2]float64{47.002, 11.49}, [2]float64{47.002, 11.51}
	n, near, side := [2]float64{47.002005, 11.5}, [2]float64{47.004, 11.5}, [2]float64{47.03, 11.5}
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{
		graph.TileIDFromCoord(46.5, 11.5): makeWays([][2]float64{a, b}, []testWay{{from: 0, to: 1}}),
		graph.TileIDFromCoord(47.5, 11.5): makeWays([][2]float64{a, b, n, near, side},
			[]testWay{{from: 0, to: 2}, {from: 2, to: 1}, {from: 2, to: 3}, {from: 3, to: 4}}),
	})
	place, cfg := LatLon{Lat: 47.00199, Lon: 11.5002}, simpleCostConfig()
	ve, err := r.snapToEdge(place.Lat, place.Lon, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ve.Proj.EdgeDistM < 1500 {
		t.Fatalf("place is on a way of %.0f m, not on the whole one: not the case to test", ve.Proj.EdgeDistM)
	}
	for name, tc := range map[string]struct {
		target [2]float64
		begins bool
	}{
		"path over the side way": {side, false},
		"path over the way":      {b, true},
	} {
		t.Run(name, func(t *testing.T) {
			rs, target := pathFrom(t, r, place, tc.target[0], tc.target[1])
			route, err := r.ReconstructFromPlace(context.Background(), rs, target, place, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if (route != nil) != tc.begins {
				t.Fatalf("path begins at the place: %v, want %v: %+v", route != nil, tc.begins, route)
			}
			if route != nil && goesBackAndForth(route.Coordinates) {
				t.Errorf("line goes back and forth: %v", route.Coordinates)
			}
		})
	}
}

// The search for a way to an unreachable node ends near the place, not at the
// end of the network.
func TestRouteToNode_GivesUpWithinTheBudget(t *testing.T) {
	nodes, ways := [][2]float64{{46.9, 11.0}, {46.9, 11.01}}, []testWay{{from: 0, to: 1}}
	for i := range 200 { // a long way of 200 pieces
		nodes = append(nodes, [2]float64{47.0, 11.0 + float64(i)*0.001})
		if i > 0 {
			ways = append(ways, testWay{from: i + 1, to: i + 2})
		}
	}
	r := newTestRouter(makeWays(nodes, ways))
	ve, err := r.snapToEdge(47.0, 11.0005, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	reader := &countingReader{GraphReader: r.reader}
	r.reader = reader
	if _, err := r.routeToNode(context.Background(), ve, 2, simpleCostConfig(), 500); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("err = %v, want ErrNoRoute", err)
	}
	if reader.expanded == 0 || reader.expanded > 20 {
		t.Errorf("search visited %d nodes, want at most 20", reader.expanded)
	}
}

// The path is not connected with the long way at the place. The search for a way
// to it costs no more than the path.
func TestReconstructFromPlace_SearchesOnlyNearby(t *testing.T) {
	nodes, ways := [][2]float64{{47.003, 11.003}, {47.006, 11.003}}, []testWay{{from: 0, to: 1}}
	for i := range 200 {
		nodes = append(nodes, [2]float64{47.0, 11.0 + float64(i)*0.001})
		if i > 0 {
			ways = append(ways, testWay{from: i + 1, to: i + 2})
		}
	}
	r := newTestRouter(makeWays(nodes, ways))
	rs, target := pathOver(t, r, 0, 1)
	reader := &countingReader{GraphReader: r.reader}
	r.reader = reader
	route, err := r.ReconstructFromPlace(context.Background(), rs, target, LatLon{Lat: 47.001, Lon: 11.0025}, simpleCostConfig())
	if route != nil || err != nil {
		t.Fatalf("route %v, err %v, want neither", route, err)
	}
	if reader.expanded == 0 || reader.expanded > 20 {
		t.Errorf("search visited %d nodes, want at most 20", reader.expanded)
	}
}

func TestGoesBackAndForth(t *testing.T) {
	line := func(lons ...float64) (out []LatLonEle) {
		for _, lon := range lons {
			out = append(out, LatLonEle{Lat: 47, Lon: lon})
		}
		return out
	}
	for name, tc := range map[string]struct {
		line []LatLonEle
		want bool
	}{
		"straight on": {line(11, 11.01, 11.02), false},
		"back 10 m":   {append(line(11, 11.01, 11.00987), LatLonEle{Lat: 47.01, Lon: 11.00987}), true},
		"back 4 m":    {append(line(11, 11.01, 11.00995), LatLonEle{Lat: 47.01, Lon: 11.00995}), true},
		"back 1 m":    {append(line(11, 11.01, 11.009985), LatLonEle{Lat: 47.01, Lon: 11.009985}), false},
		"no line":     {nil, false},
	} {
		if got := goesBackAndForth(tc.line); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

type countingReader struct {
	GraphReader
	expanded int
}

func (c *countingReader) ForEachEdge(nodeID uint64, fn func(EdgeView)) {
	c.expanded++
	c.GraphReader.ForEachEdge(nodeID, fn)
}

// A node near a border has an ID in both tiles. The way to it ends there,
// whichever ID the caller knows.
func TestRouteToNode_AnyIDOfTheNode(t *testing.T) {
	a, b, west := [2]float64{47.002, 11.5}, [2]float64{47.002, 11.51}, [2]float64{47.002, 11.49}
	south, north := graph.TileIDFromCoord(46.5, 11.5), graph.TileIDFromCoord(47.5, 11.5)
	r := newTestRouterWithTiles(t, makeWays([][2]float64{a, b, west}, []testWay{{from: 0, to: 1}, {from: 0, to: 2}}), south, north)
	cfg := simpleCostConfig()
	ve, err := r.snapToEdge(47.002, 11.502, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := float64(lengthCm([][2]float64{{47.002, 11.502}, a})) / 100
	var checked int
	for _, tileID := range []uint32{south, north} {
		for local := range r.reader.GraphAt(float64(tileID/360)-90+0.5, 11.5).NodeCount {
			node := MakeGlobalNodeID(tileID, local)
			if !isAtNode(r.reader, LatLon{Lat: a[0], Lon: a[1]}, node) {
				continue
			}
			checked++
			route, err := r.routeToNode(context.Background(), ve, node, cfg, 1e4)
			if err != nil {
				t.Fatal(err)
			}
			assertInDelta(t, want, haversineSum(route.Coordinates), 2, "way to the node")
		}
	}
	if checked != 2 {
		t.Fatalf("node has %d IDs, want 2", checked)
	}
}
