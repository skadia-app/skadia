package routing

import (
	"context"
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
