package routing

import (
	"context"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestRouteVia_BetweenNeighbouringEdges(t *testing.T) {
	// Three nodes in a row, 556 m apart.
	g := makeTestGraph(
		[][3]float64{{47.0, 11.0, 5000}, {47.005, 11.0, 5000}, {47.01, 11.0, 5000}},
		[][4]int{{0, 1, 55600, 16}, {1, 0, 55600, 16}, {1, 2, 55600, 16}, {2, 1, 55600, 16}},
	)
	r := newTestRouter(g)
	const fromLat, metersPerDeg = 47.002, 111_195.0

	for name, toLat := range map[string]float64{
		"middle of the next edge": 47.0075,
		"node between the edges":  47.005,
		"end of the next edge":    47.01,
	} {
		t.Run(name, func(t *testing.T) {
			route, err := r.RouteVia(context.Background(), []LatLon{{Lat: fromLat, Lon: 11.0}, {Lat: toLat, Lon: 11.0}}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			assertInDelta(t, (toLat-fromLat)*metersPerDeg, route.DistanceM, 2, "distance")
			assertInDelta(t, fromLat, route.Coordinates[0].Lat, 1e-5, "start of the line")
			assertInDelta(t, toLat, route.Coordinates[len(route.Coordinates)-1].Lat, 1e-5, "end of the line")
		})
	}
}

// addSlopes gives every way an even slope between the elevations of its nodes,
// with a hill in the middle. Ways may be up to 1310 m long.
func addSlopes(g *graph.Graph, hillDm int32) {
	for node := range g.NodeCount {
		for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
			from, to, halfCm := g.NodeEle[node], g.NodeEle[g.Targets[edge]], uint16(g.EdgeDist[edge]/2)
			g.EdgeElevProf = append(g.EdgeElevProf, from, (from+to)/2+hillDm, to)
			g.EdgeElevSegDist = append(g.EdgeElevSegDist, halfCm, halfCm)
			g.EdgeElevOff[edge+1] = uint32(len(g.EdgeElevProf))
		}
	}
}

func TestRouteVia_ClimbIncludesPartialWays(t *testing.T) {
	// Four nodes in a row, 556 m apart, each 50 m higher than the one before.
	g := makeTestGraph(
		[][3]float64{{47.0, 11.0, 5000}, {47.005, 11.0, 5500}, {47.01, 11.0, 6000}, {47.015, 11.0, 6500}},
		[][4]int{{0, 1, 55600, 16}, {1, 0, 55600, 16}, {1, 2, 55600, 16}, {2, 1, 55600, 16}, {2, 3, 55600, 16}, {3, 2, 55600, 16}},
	)
	addSlopes(g, 0)
	r := newTestRouter(g)
	const climbPerDeg = 10_000.0

	for name, ends := range map[string][2]float64{
		"on one way":             {47.001, 47.004},
		"between neighbours":     {47.002, 47.0075},
		"over a whole way":       {47.002, 47.0125},
		"over a whole way, back": {47.0125, 47.002},
		"from node to node":      {47.0, 47.015},
	} {
		t.Run(name, func(t *testing.T) {
			route, err := r.RouteVia(context.Background(), []LatLon{{Lat: ends[0], Lon: 11.0}, {Lat: ends[1], Lon: 11.0}}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			climb := (ends[1] - ends[0]) * climbPerDeg
			assertInDelta(t, max(climb, 0), route.AscentM, 1, "ascent")
			assertInDelta(t, max(-climb, 0), route.DescentM, 1, "descent")
			ascent, descent := climbOf(*route.ElevationProfile)
			assertInDelta(t, ascent, route.AscentM, 0.5, "ascent of the profile")
			assertInDelta(t, descent, route.DescentM, 0.5, "descent of the profile")
		})
	}
}

func TestReconstruct_ClimbMatchesTheProfile(t *testing.T) {
	g := makeTestGraph(
		[][3]float64{{47.0, 11.0, 5000}, {47.005, 11.0, 5000}, {47.01, 11.0, 5000}},
		[][4]int{{0, 1, 55600, 16}, {1, 0, 55600, 16}, {1, 2, 55600, 16}, {2, 1, 55600, 16}},
	)
	addSlopes(g, 300)
	r := newTestRouter(g)
	nodes, rs, _, err := r.FindReachableWithCoords(context.Background(), 47.01, 11.0, simpleCostConfig(), 1e6, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(nodes, func(n ReachableNode) bool { return n.Lat < 47.001 })
	if i < 0 {
		t.Fatal("target not reachable")
	}
	target := nodes[i].StateSlabIDs[0]
	route, _, err := ReconstructAndBuildRoute(rs, target, r.reader)
	if err != nil {
		t.Fatal(err)
	}
	assertInDelta(t, 60, route.AscentM, 0.5, "ascent over two hills")
	assertInDelta(t, 60, route.DescentM, 0.5, "descent over two hills")
	assertInDelta(t, float64(rs.slab.states[target].ascent), route.WholeWaysAscentM, 0.01, "ascent for the comparison of loops")
}

func TestRouteVia_AtATileBorder(t *testing.T) {
	// A crossing just north of the border with ways to the north, south and east,
	// which rise to the south. Places on both sides of the border are looked up in
	// different tiles.
	const cross, metersPerDeg, climbPerDeg = 47.0002, 111_195.0, 25_000.0
	south, north := graph.TileIDFromCoord(46.5, 11.5), graph.TileIDFromCoord(47.5, 11.5)
	crossFirst := makeWays([][2]float64{{cross, 11.5}, {46.998, 11.5}, {47.002, 11.5}, {cross, 11.505}},
		[]testWay{{from: 0, to: 1}, {from: 0, to: 2}, {from: 0, to: 3}})
	southFirst := makeWays([][2]float64{{46.998, 11.5}, {cross, 11.5}, {47.002, 11.5}, {cross, 11.505}},
		[]testWay{{from: 0, to: 1}, {from: 1, to: 2}, {from: 1, to: 3}})
	for _, g := range []*graph.Graph{crossFirst, southFirst} {
		for node, lat := range g.NodeLat {
			g.NodeEle[node] = 5000 + int32((47.002-float64(lat)/1e7)*climbPerDeg*10)
		}
	}

	// The order of the nodes decides which direction of a way a tile uses, so the
	// copies of the way over the border have the same or opposite ones.
	for name, graphs := range map[string]map[uint32]*graph.Graph{
		"both from the crossing":  {south: crossFirst, north: crossFirst},
		"both to the crossing":    {south: southFirst, north: southFirst},
		"opposite directions":     {south: crossFirst, north: southFirst},
		"opposite directions (2)": {south: southFirst, north: crossFirst},
	} {
		r := newTestRouterWithTileGraphs(t, graphs)
		var fromCross []bool
		for _, lat := range []float64{46.999, 47.0001} {
			ve, err := r.snapToEdge(lat, 11.5, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			latA, _, _ := r.reader.NodeCoord(ve.GlobalA)
			fromCross = append(fromCross, latA > 470000000)
		}
		if opposite := fromCross[0] != fromCross[1]; opposite != (graphs[south] != graphs[north]) {
			t.Fatalf("%s: the copies start at the crossing: %v", name, fromCross)
		}
		for _, ends := range [][2]float64{
			{47.0005, 46.9995}, {46.9995, 47.0005}, // over the crossing
			{47.0001, 46.999}, {46.999, 47.0001}, // on the way over the border
			{cross, 46.998}, {46.998, cross}, // on that way, up to its ends
		} {
			t.Run(fmt.Sprintf("%s/%.4f to %.4f", name, ends[0], ends[1]), func(t *testing.T) {
				route, err := r.RouteVia(context.Background(), []LatLon{{Lat: ends[0], Lon: 11.5}, {Lat: ends[1], Lon: 11.5}}, simpleCostConfig())
				if err != nil {
					t.Fatal(err)
				}
				distM, climbM := math.Abs(ends[1]-ends[0])*metersPerDeg, (ends[0]-ends[1])*climbPerDeg
				assertInDelta(t, distM, route.DistanceM, 1, "distance")
				assertInDelta(t, distM, haversineSum(route.Coordinates), 1, "line")
				assertInDelta(t, ends[0], route.Coordinates[0].Lat, 1e-5, "start of the line")
				assertInDelta(t, ends[1], route.Coordinates[len(route.Coordinates)-1].Lat, 1e-5, "end of the line")
				assertInDelta(t, max(climbM, 0), route.AscentM, 0.5, "ascent")
				assertInDelta(t, max(-climbM, 0), route.DescentM, 0.5, "descent")
			})
		}
	}
}

func TestRouteVia_BetweenTheHalvesOfALoop(t *testing.T) {
	// Both halves join the same nodes and are equally long, so only their lines
	// tell on which of them a place is.
	start, turn := [2]float64{47.0, 11.0}, [2]float64{47.002, 11.0}
	west, east := [2]float64{47.0005, 10.9995}, [2]float64{47.0005, 11.0005}
	r := newTestRouter(makeWays([][2]float64{start, turn}, []testWay{
		{from: 0, to: 1, between: [][2]float64{{47.001, 10.999}}}, {from: 0, to: 1, between: [][2]float64{{47.001, 11.001}}},
	}))
	for _, ends := range [][2][2]float64{{west, east}, {east, west}} {
		route, err := r.RouteVia(context.Background(), []LatLon{{Lat: ends[0][0], Lon: ends[0][1]}, {Lat: ends[1][0], Lon: ends[1][1]}}, simpleCostConfig())
		if err != nil {
			t.Fatal(err)
		}
		assertLine(t, route, ends[0], start, ends[1])
	}
}

func TestRouteVia_ToTheFarEndOverAnotherWay(t *testing.T) {
	// The place is near B on a long bend from A to B. The short way from B leads
	// to A sooner than the bend does, and the destination lies behind A.
	a, b, behind := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.001}, [2]float64{47.0, 10.998}
	place, dest := [2]float64{47.0003, 11.001}, [2]float64{47.0, 10.999}
	r := newTestRouter(makeWays([][2]float64{a, b, behind}, []testWay{
		{from: 0, to: 1, between: [][2]float64{{47.003, 11.0}, {47.003, 11.001}}}, {from: 0, to: 1}, {from: 0, to: 2},
	}))
	for _, line := range [][][2]float64{{place, b, a, dest}, {dest, a, b, place}} {
		from, to := line[0], line[len(line)-1]
		route, err := r.RouteVia(context.Background(), []LatLon{{Lat: from[0], Lon: from[1]}, {Lat: to[0], Lon: to[1]}}, simpleCostConfig())
		if err != nil {
			t.Fatal(err)
		}
		assertLine(t, route, line...)
	}
}

func TestFindRoute_BothPlacesAtOneCrossing(t *testing.T) {
	// The crossing belongs to a long chain of ways that a search without a limit
	// would follow to its end.
	points, ways := [][2]float64{{47.001, 11.0}, {47.0, 11.0}}, []testWay{{from: 0, to: 1}}
	for i := 2; i < 500; i++ {
		points = append(points, [2]float64{47.0 - 0.001*float64(i-1), 11.0})
		ways = append(ways, testWay{from: i - 1, to: i})
	}
	r, cfg := newTestRouter(makeWays(points, ways)), simpleCostConfig()
	var ends []*VirtualEndpoint
	for _, lat := range []float64{47.0005, 46.9995} {
		ve, err := r.snapToEdge(lat, 11.0, cfg)
		if err != nil {
			t.Fatal(err)
		}
		// Move the place along its way to the crossing.
		ve.Proj.ProjLat, ve.Proj.FractionAB = 47.0, 0
		ve.CostA, ve.CostB = 0, 111
		if lat, _, _ := r.reader.NodeCoord(ve.GlobalA); lat != 470000000 {
			ve.Proj.FractionAB, ve.CostA, ve.CostB = 1, 111, 0
		}
		ve.StateA.BestCost, ve.StateA.EffectiveCost, ve.StateA.FrontierCost = ve.CostA, ve.CostA, ve.CostA
		ve.StateB.BestCost, ve.StateB.EffectiveCost, ve.StateB.FrontierCost = ve.CostB, ve.CostB, ve.CostB
		ends = append(ends, ve)
	}
	found, err := findRouteUnified(context.Background(), r.reader, ends[0], ends[1], 0, 0, cfg, 0, 0, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if found.totalCost != 0 || found.expansions > 5 {
		t.Errorf("cost %.1f after %d nodes, want 0 at once", found.totalCost, found.expansions)
	}
}

// The destination is near the far end of a long bend, and a short way joins both
// ends of the bend. The search reaches the bend at once and still has to find the
// short way.
func TestRouteVia_ToALongBendOverTheShortWay(t *testing.T) {
	a, b, before := [2]float64{47.0, 11.0}, [2]float64{47.0, 11.003}, [2]float64{47.0, 10.98}
	bend := testWay{from: 0, to: 1, between: [][2]float64{{47.004, 11.0}, {47.004, 11.003}}}
	for _, ways := range [][]testWay{
		{bend, {from: 0, to: 1}, {from: 0, to: 2}}, {{from: 0, to: 2}, {from: 0, to: 1}, bend},
	} {
		r := newTestRouter(makeWays([][2]float64{a, b, before}, ways))
		dest := [2]float64{47.0001, 11.003}
		for _, line := range [][][2]float64{{{47.0, 10.9999}, a, b, dest}, {{47.0, 10.999}, a, b, dest}} {
			route, err := r.RouteVia(t.Context(), []LatLon{{Lat: line[0][0], Lon: line[0][1]}, {Lat: dest[0], Lon: dest[1]}}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			assertLine(t, route, line...)
			assertInDelta(t, route.DistanceM, route.Cost, 0.5, "cost of the whole route")
		}
	}
}
