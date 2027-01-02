package routing

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// routeBothWays returns the result of Route and checks that RouteVia agrees.
func routeBothWays(t *testing.T, r *UnifiedRouter, from, to [2]float64, cfg *CostConfig) (*RouteResult, error) {
	t.Helper()
	route, err := r.Route(t.Context(), RouteRequest{FromLat: from[0], FromLon: from[1], ToLat: to[0], ToLon: to[1]}, cfg)
	via, errVia := r.RouteVia(t.Context(), []LatLon{{Lat: from[0], Lon: from[1]}, {Lat: to[0], Lon: to[1]}}, cfg)
	if (err == nil) != (errVia == nil) || err == nil && route.Cost != via.Cost {
		t.Fatalf("Route: %+v, %v; RouteVia: %+v, %v", route, err, via, errVia)
	}
	return route, err
}

// Pass 0 does not see the hill on the short way, so its budget is too low for it.
// The destination is at the near end of a costly road. Its far end is within the
// budget, but not together with the way back from there.
func TestRoute_TheLastPartCountsAgainstTheBudget(t *testing.T) {
	path, road := int(graph.HighwayPath), int(graph.HighwayPrimary)
	g := makeTestGraph([][3]float64{{46.99991, 11, 0}, {47, 11, 0}, {47.0018, 11, 0}, {47.0018, 11.00132, 0}},
		[][4]int{
			{0, 1, 1000, path}, {1, 0, 1000, path}, {1, 2, 20_000, path}, {2, 1, 20_000, path},
			{1, 3, 39_000, path}, {3, 1, 39_000, path}, {2, 3, 10_000, road}, {3, 2, 10_000, road},
		})
	addHills(g, func(cm uint32) int32 { return map[uint32]int32{20_000: 100}[cm] })
	cfg := steepConfig(t)
	from, to := [2]float64{46.99999, 11}, [2]float64{47.0018, 11.00001}
	r := newTestRouter(g)
	got, err := routeBothWays(t, r, from, to, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := routeWithoutLimit(t, r, from, to, cfg); got.Cost != want.Cost || got.DistanceM > 250 {
		t.Errorf("%.0f m for %v, want the short way for %v", got.DistanceM, got.Cost, want.Cost)
	}
}

// The same with a second way over a hill, which the landmarks overrate. Without them,
// the first pass would find the best route and the budget would be high enough.
func TestRoute_OverratedByTheLandmarks(t *testing.T) {
	path, road := int(graph.HighwayPath), int(graph.HighwayPrimary)
	var edges [][4]int
	for _, e := range [][4]int{
		{5, 0, 1000, path}, {0, 1, 3000, path}, {1, 3, 17_000, path}, {0, 2, 23_000, path},
		{2, 3, 3000, path}, {0, 4, 39_000, path}, {3, 4, 10_000, road},
	} {
		edges = append(edges, e, [4]int{e[1], e[0], e[2], e[3]})
	}
	g := makeTestGraph([][3]float64{
		{47, 11, 0}, {47.00027, 11, 0}, {47.0017, 10.9998, 0}, {47.0018, 11, 0}, {47.0018, 11.00132, 0}, {46.99991, 11, 0},
	}, edges)
	addHills(g, func(cm uint32) int32 { return map[uint32]int32{17_000: 100, 23_000: 80}[cm] })
	g.LandmarkMeta = &graph.LandmarkMetaData{LandmarkCount: 1, UphillThreshold: 7, DownhillThreshold: 7}
	cfg := steepConfig(t)
	// The distances to node 3 if the way from 2 to 3 was still closed.
	r := NewUnifiedRouter(&wrongLandmarks{&SingleGraphReader{G: g}, []float32{200, 170, 430, 0, 500, 210}}, 1, 1, nil)
	from, to := [2]float64{46.99999, 11}, [2]float64{47.0018, 11.00001}
	got, err := routeBothWays(t, r, from, to, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := routeWithoutLimit(t, r, from, to, cfg); got.Cost != want.Cost || !slices.Equal(got.EdgeHandles, want.EdgeHandles) {
		t.Errorf("%.0f m for %v, want %.0f m for %v", got.DistanceM, got.Cost, want.DistanceM, want.Cost)
	}
}

// steepConfig makes climbs and main roads costly and turns free.
func steepConfig(t *testing.T) *CostConfig {
	t.Helper()
	cfg, err := BuildCostConfig(ProfileConfig{
		Profile: "mtb", TurnCost: new(float32(0)), PrimaryCost: new(float32(10)),
		UphillCost: new(float32(100)), UphillCutoffPct: new(float32(0)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// addHills gives each edge a hill in its middle, with a height in dm that follows
// from its length. All nodes are at sea level.
func addHills(g *graph.Graph, heightDm func(cm uint32) int32) {
	for edge, cm := range g.EdgeDist {
		half := uint16(cm / 2)
		g.EdgeElevProf = append(g.EdgeElevProf, 0, heightDm(cm), 0)
		g.EdgeElevSegDist = append(g.EdgeElevSegDist, half, half)
		g.EdgeElevOff[edge+1] = uint32(len(g.EdgeElevProf))
	}
}

// routeWithoutLimit looks for the cheapest route without any estimate.
func routeWithoutLimit(t *testing.T, r *UnifiedRouter, from, to [2]float64, cfg *CostConfig) *RouteResult {
	t.Helper()
	src, err := r.snapToEdge(from[0], from[1], cfg)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := r.snapToEdge(to[0], to[1], cfg)
	if err != nil {
		t.Fatal(err)
	}
	found, err := findRouteUnified(t.Context(), r.reader, src, dst, 0, 0, cfg, 0, 0, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return retrackUnified(r.reader, found.state, found.bestDstNode, src, dst, cfg)
}

// wrongLandmarks has one landmark with any distances.
type wrongLandmarks struct {
	*SingleGraphReader
	distances []float32
}

func (r *wrongLandmarks) LandmarkDists(_ LandmarkSetID, node uint64) []float32 {
	dists := make([]float32, LandmarksPerSet)
	dists[0] = r.distances[node]
	return dists
}

func (r *wrongLandmarks) LandmarkDistsInto(set LandmarkSetID, node uint64, _ []float32, _ []byte) []float32 {
	return r.LandmarkDists(set, node)
}

func (r *wrongLandmarks) LandmarkDistsPageInto(LandmarkSetID, uint32, uint32, uint32, []float32, []byte) []float32 {
	return nil
}
