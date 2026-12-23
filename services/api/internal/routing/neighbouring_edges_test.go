package routing

import (
	"context"
	"testing"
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
