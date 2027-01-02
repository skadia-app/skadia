package routing

import (
	"math"
	"math/rand/v2"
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

// A rebuilt tile may hold a direction that the landmark distances do not know
// yet, which makes them overrate the rest of the way. Whatever they say, the
// route stays the cheapest one.
func TestRoute_LandmarksOlderThanTheWays(t *testing.T) {
	const nodes = 14
	rng := rand.New(rand.NewPCG(1, 2))
	cfg, err := BuildCostConfig(ProfileConfig{Profile: "hiking"})
	if err != nil {
		t.Fatal(err)
	}
	overrated := 0
	for range 150 {
		places := make([][3]float64, nodes)
		for i := range places {
			places[i] = [3]float64{47 + rng.Float64()*0.01, 11 + rng.Float64()*0.015, 0}
		}
		meters := func(a, b int) int {
			lat, lng := places[a][0]-places[b][0], (places[a][1]-places[b][1])*math.Cos(47*math.Pi/180)
			return int(111_195*math.Hypot(lat, lng)) + 1
		}
		var before, now [][4]int // before, every third way had one direction only
		for a := range nodes {
			for _, b := range []int{(a + 1) % nodes, rng.IntN(nodes)} {
				if a == b {
					continue
				}
				there := [4]int{a, b, meters(a, b) * 100, int(graph.HighwayPath)}
				back := [4]int{b, a, there[2], there[3]}
				now = append(now, there, back)
				before = append(before, there)
				if rng.IntN(3) > 0 {
					before = append(before, back)
				}
			}
		}
		from, to := 0, nodes/2
		g := makeTestGraph(places, now)
		g.LandmarkMeta = &graph.LandmarkMetaData{LandmarkCount: 1, UphillThreshold: 7, DownhillThreshold: 7}
		stale, current := distancesFrom(nodes, 3, before), distancesFrom(nodes, from, now)
		if math.Abs(float64(stale[from]-stale[to])) > float64(current[to])+1 {
			overrated++
		}
		r := NewUnifiedRouter(&wrongLandmarks{&SingleGraphReader{G: g}, stale}, 1, 1, nil)
		start, end := [2]float64{places[from][0], places[from][1]}, [2]float64{places[to][0], places[to][1]}
		got, err := routeBothWays(t, r, start, end, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if want := routeWithoutLimit(t, r, start, end, cfg); got.Cost > want.Cost*1.0001 {
			t.Errorf("%.0f m for %v, want %.0f m for %v", got.DistanceM, got.Cost, want.DistanceM, want.Cost)
		}
	}
	if overrated < 10 {
		t.Errorf("only %d cases with overrated distances, want more to compare", overrated)
	}
}

// distancesFrom returns the shortest distances in metres from a node.
func distancesFrom(nodes, from int, edges [][4]int) []float32 {
	dist := make([]float32, nodes)
	for i := range dist {
		dist[i] = math.MaxFloat32
	}
	dist[from] = 0
	for range nodes {
		for _, e := range edges {
			if d := dist[e[0]] + float32(e[2])/100; dist[e[0]] < math.MaxFloat32 && d < dist[e[1]] {
				dist[e[1]] = d
			}
		}
	}
	return dist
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
