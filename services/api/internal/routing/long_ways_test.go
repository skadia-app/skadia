package routing

import (
	"context"
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// A way without crossings can end deep inside another tile, or beyond the next
// one. Every tile it touches has a copy of it.
func TestRouteVia_LongWayEndsInsideAnotherTile(t *testing.T) {
	for _, east := range []float64{12.5, 14.5} {
		// Two short ways at each end of a long one.
		g := makeWays([][2]float64{{47.5, 11.49}, {47.5, 11.495}, {47.5, 11.5}, {47.5, east}, {47.5, east + 0.005}, {47.5, east + 0.01}},
			[]testWay{{from: 0, to: 1}, {from: 1, to: 2}, {from: 2, to: 3}, {from: 3, to: 4}, {from: 4, to: 5}})
		r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{
			graph.TileIDFromCoord(47.5, 11.5): g,
			graph.TileIDFromCoord(47.5, east): g,
		})
		west, far := LatLon{Lat: 47.5, Lon: 11.492}, LatLon{Lat: 47.5, Lon: east + 0.008}
		for name, places := range map[string][]LatLon{"to the east": {west, far}, "to the west": {far, west}} {
			t.Run(fmt.Sprintf("%.1f/%s", east, name), func(t *testing.T) {
				route, err := r.RouteVia(context.Background(), places, simpleCostConfig())
				if err != nil {
					t.Fatal(err)
				}
				want := haversineSum([]LatLonEle{{Lat: 47.5, Lon: 11.492}, {Lat: 47.5, Lon: 11.5}, {Lat: 47.5, Lon: east}, {Lat: 47.5, Lon: east + 0.008}})
				assertInDelta(t, want, route.DistanceM, 2, "distance")
			})
		}
	}
}

// The tile at the end of a long way may know neither the way nor any other node
// near its border.
func TestRouteVia_LongWayEndsInATileWithoutBorderNodes(t *testing.T) {
	nodes := [][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 12.5}, {47.5, 12.505}, {47.5, 12.51}}
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{
		graph.TileIDFromCoord(47.5, 11.5): makeWays(nodes, []testWay{{from: 0, to: 1}, {from: 1, to: 2}}),
		graph.TileIDFromCoord(47.5, 12.5): makeWays(nodes, []testWay{{from: 2, to: 3}, {from: 3, to: 4}}),
	})
	route, err := r.RouteVia(t.Context(), []LatLon{{Lat: 47.5, Lon: 11.497}, {Lat: 47.5, Lon: 12.508}}, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	want := haversineSum([]LatLonEle{{Lat: 47.5, Lon: 11.497}, {Lat: 47.5, Lon: 12.508}})
	assertInDelta(t, want, route.DistanceM, 30, "distance")
}

// The distances to the landmarks follow the same ways. Otherwise, the far end
// would seem to be as far away as the next way around.
func TestBuildUnifiedCSR_LongWayEndsInsideAnotherTile(t *testing.T) {
	g := makeWays([][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 14.5}, {47.5, 14.505}},
		[]testWay{{from: 0, to: 1}, {from: 1, to: 2}, {from: 2, to: 3}})
	west, east := graph.TileIDFromCoord(47.5, 11.5), graph.TileIDFromCoord(47.5, 14.5)
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{west: g, east: g})
	csr, dense, _, err := graph.BuildUnifiedCSR(t.Context(), r.reader.(*TiledGraphReader).tileDir, BuildLandmarkEdgeCostClosureCSR(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer csr.Close()
	denseAt := func(lon float64) uint32 {
		node, _, ok := r.reader.NearestNode(47.5, lon)
		if !ok {
			t.Fatalf("no node at %.3f", lon)
		}
		tileID, localID := SplitGlobalNodeID(node)
		return dense[tileID][localID]
	}
	setD := BuildLandmarkCostConfig(LandmarkCostConfigs[LandmarkSetD], BuildLandmarkEdgeCostClosure())
	costs := landmarkDijkstraUnified(t.Context(), csr, denseAt(11.495), setD)
	wholeM := haversineSum([]LatLonEle{{Lat: 47.5, Lon: 11.495}, {Lat: 47.5, Lon: 14.505}})
	if got := float64(costs[denseAt(14.505)]); got < wholeM || got > 3*wholeM {
		t.Errorf("distance to the far end = %.0f, want that of a way of %.0f m", got, wholeM)
	}
}

// The search from the destination follows the same ways.
func TestRunBackwardSearch_LongWayEndsInsideAnotherTile(t *testing.T) {
	g := makeWays([][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 12.5}, {47.5, 12.505}},
		[]testWay{{from: 0, to: 1}, {from: 1, to: 2, oneway: true}, {from: 2, to: 3}})
	west, east := graph.TileIDFromCoord(47.5, 11.5), graph.TileIDFromCoord(47.5, 12.5)
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{west: g, east: g})
	goal, _, ok := r.reader.NearestNode(47.5, 12.505)
	if !ok {
		t.Fatal("no node at the destination")
	}
	start, _, ok := r.reader.NearestNode(47.5, 11.495)
	if !ok {
		t.Fatal("no node at the start")
	}
	startKey, reached := nodeKey(r.reader, start), false
	seen, queue := map[uint64]bool{goal: true}, []uint64{goal}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		reached = reached || nodeKey(r.reader, node) == startKey
		r.reader.ForEachInEdge(node, func(ev EdgeView) {
			if !seen[ev.Target] {
				seen[ev.Target] = true
				queue = append(queue, ev.Target)
			}
		})
	}
	if !reached {
		t.Error("the start is not reached against the direction of travel")
	}
}
