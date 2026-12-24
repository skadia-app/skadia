package routing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// threeWays is a straight line of three ways, 1.52 km each, with elevations and
// a different share of forest along each. The search takes handle 0 for no edge, so node 0
// is the end of the line.
//
//	11.00 ---track--- 11.02 ---path--- 11.04 ---residential--- 11.06
//	node 1            node 2           node 3                  node 0
func threeWays() *graph.Graph {
	nodes := [][3]float64{{47, 11.06, 5000}, {47, 11, 5000}, {47, 11.02, 5400}, {47, 11.04, 5800}}
	wayM := haversineSum([]LatLonEle{{Lat: 47, Lon: 11}, {Lat: 47, Lon: 11.02}})
	var edges [][4]int
	for _, way := range [][3]int{
		{1, 2, int(graph.HighwayTrack)}, {2, 3, int(graph.HighwayPath)}, {3, 0, int(graph.HighwayResidential)},
	} {
		edges = append(edges, [4]int{way[0], way[1], int(wayM * 100), way[2]}, [4]int{way[1], way[0], int(wayM * 100), way[2]})
	}
	g := makeTestGraph(nodes, edges)
	for node := range g.NodeCount {
		for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
			g.EdgeElevOff[edge] = uint32(len(g.EdgeElevProf))
			step := (g.NodeEle[g.Targets[edge]] - g.NodeEle[node]) / 4
			for k := range int32(5) {
				g.EdgeElevProf = append(g.EdgeElevProf, g.NodeEle[node]+k*step)
				if k > 0 {
					g.EdgeElevSegDist = append(g.EdgeElevSegDist, uint16(wayM*25))
				}
			}
			g.EdgeTags2[edge] = graph.EncodeEdgeTags2(&graph.RawTags{}, &graph.RawEnrichment{
				ForestPct: forestAlong[graph.DecodeHighway(g.EdgeTags1[edge])],
			})
			if g.Targets[edge] == (node+3)%4 { // against the way
				g.EdgeTags1[edge] |= 1 << 61
			}
		}
	}
	g.EdgeElevOff[g.EdgeCount] = uint32(len(g.EdgeElevProf))
	return g
}

var forestAlong = map[uint8]int{graph.HighwayTrack: 10, graph.HighwayPath: 100, graph.HighwayResidential: 30}

// way is a section of a route as far as these tests compare it.
type way struct {
	highway string
	lengthM float64
}

func waysOf(route *RouteResult) []way {
	var ways []way
	for _, s := range route.Segments {
		ways = append(ways, way{s.Highway, s.ToDistM - s.FromDistM})
	}
	return ways
}

func TestRoutes_DescribeEveryWay(t *testing.T) {
	r := newTestRouter(threeWays())
	const degM = 75830.0 // one degree of longitude at 47° north
	on := func(lon float64) LatLon { return LatLon{Lat: 47, Lon: lon} }
	for name, tc := range map[string]struct {
		points []LatLon
		want   []way
	}{
		"part of a way at the start": {
			[]LatLon{on(11.015), on(11.04)}, []way{{"track", 0.005 * degM}, {"path", 0.02 * degM}},
		},
		"part of a way at the end": {
			[]LatLon{on(11), on(11.03)}, []way{{"track", 0.02 * degM}, {"path", 0.01 * degM}},
		},
		"parts of ways at both ends": {
			[]LatLon{on(11.015), on(11.045)},
			[]way{{"track", 0.005 * degM}, {"path", 0.02 * degM}, {"residential", 0.005 * degM}},
		},
		"against the direction of the ways": {
			[]LatLon{on(11.035), on(11.005)}, []way{{"path", 0.015 * degM}, {"track", 0.015 * degM}},
		},
		"only parts of two ways": {
			[]LatLon{on(11.015), on(11.025)}, []way{{"track", 0.005 * degM}, {"path", 0.005 * degM}},
		},
		"part of a single way": {
			[]LatLon{on(11.025), on(11.035)}, []way{{"path", 0.01 * degM}},
		},
		"part of a single way backwards": {
			[]LatLon{on(11.035), on(11.025)}, []way{{"path", 0.01 * degM}},
		},
		"a few metres of a way": {
			[]LatLon{on(11.0199), on(11.03)}, []way{{"track", 0.0001 * degM}, {"path", 0.01 * degM}},
		},
		"a few metres of a single way": {
			[]LatLon{on(11.03), on(11.0301)}, []way{{"path", 0.0001 * degM}},
		},
		"whole ways": {
			[]LatLon{on(11), on(11.04)}, []way{{"track", 0.02 * degM}, {"path", 0.02 * degM}},
		},
		"several legs": {
			[]LatLon{on(11.01), on(11.03), on(11.035), on(11.05)},
			[]way{
				{"track", 0.01 * degM}, {"path", 0.01 * degM}, {"path", 0.005 * degM},
				{"path", 0.005 * degM}, {"residential", 0.01 * degM},
			},
		},
		"beside the ways": {
			[]LatLon{{Lat: 47.003, Lon: 11.015}, {Lat: 47.003, Lon: 11.045}},
			[]way{{"track", 0.005 * degM}, {"path", 0.02 * degM}, {"residential", 0.005 * degM}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			route, err := r.RouteVia(context.Background(), tc.points, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			assertWaysCoverLine(t, route)
			got := waysOf(route)
			if !slices.EqualFunc(got, tc.want, func(a, b way) bool {
				return a.highway == b.highway && math.Abs(a.lengthM-b.lengthM) < 3
			}) {
				t.Errorf("ways %v, want %v", got, tc.want)
			}
		})
	}
}

// The ways and the profile must count from the same point, also when the line is
// shorter than its ways or when a part of the route has no elevations.
func TestRoutes_WaysAndProfileShareTheirAxis(t *testing.T) {
	withoutElevations := func(highway uint8) func(*UnifiedRouter, *graph.Graph) {
		return func(r *UnifiedRouter, _ *graph.Graph) { r.reader = readerWithGap{r.reader, forestAlong[highway]} }
	}
	for name, change := range map[string]func(*UnifiedRouter, *graph.Graph){
		"elevations everywhere": func(*UnifiedRouter, *graph.Graph) {},
		"a line shorter than its ways": func(_ *UnifiedRouter, g *graph.Graph) {
			for i := range g.EdgeElevSegDist {
				g.EdgeElevSegDist[i] += g.EdgeElevSegDist[i] / 10
			}
		},
		"no elevations at the start": withoutElevations(graph.HighwayTrack),
		"no elevations between":      withoutElevations(graph.HighwayPath),
		"no elevations at the end":   withoutElevations(graph.HighwayResidential),
	} {
		t.Run(name, func(t *testing.T) {
			g := threeWays()
			r := newTestRouter(g)
			change(r, g)
			route, err := r.RouteVia(context.Background(),
				[]LatLon{{Lat: 47, Lon: 11.015}, {Lat: 47, Lon: 11.045}}, simpleCostConfig())
			if err != nil {
				t.Fatal(err)
			}
			profile := *route.ElevationProfile
			// The three ways climb, climb and descend: the last begins at the top.
			top := slices.MaxFunc(profile, func(a, b ElevationPoint) int { return cmp.Compare(eleOf(a), eleOf(b)) })
			assertInDelta(t, 580, *top.EleM, 0.01, "elevation of the top")
			assertInDelta(t, top.DistM, route.Segments[2].FromDistM, 0.01, "start of the last way")
			assertInDelta(t, 0, profile[0].DistM, 0, "start of the profile")
			assertInDelta(t, route.Segments[2].ToDistM, profile[len(profile)-1].DistM, 0.01, "end of the profile")
			if name != "a line shorter than its ways" { // There, points and profile differ.
				assertInDelta(t, 540, route.Coordinates[1].Ele, 0.5, "elevation of the first node")
				assertInDelta(t, 580, route.Coordinates[2].Ele, 0.5, "elevation of the second node")
			}
		})
	}
}

// The way there of a suggested loop comes from the search and not from RouteVia.
func TestBuildRouteResult_ProfileCoversWaysWithoutElevations(t *testing.T) {
	g := threeWays()
	var edges []EdgeHandle
	nodes := []uint64{1, 2, 3, 0}
	for i, node := range nodes[:3] {
		for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
			if uint64(g.Targets[edge]) == nodes[i+1] {
				edges = append(edges, EdgeHandle(edge))
			}
		}
	}
	for _, highway := range []uint8{graph.HighwayTrack, graph.HighwayPath, graph.HighwayResidential} {
		reader := readerWithGap{&SingleGraphReader{G: g}, forestAlong[highway]}
		route := BuildRouteResultFromEdges(edges, nodes, &paretoState{}, reader)
		profile := *route.ElevationProfile
		assertInDelta(t, 0, profile[0].DistM, 0, "start of the profile")
		assertInDelta(t, route.Segments[2].ToDistM, profile[len(profile)-1].DistM, 0.01, "end of the profile")
	}
}

// readerWithGap has no elevations for the way with the given share of forest, as
// for a way in a tile that was built without them.
type readerWithGap struct {
	GraphReader
	forestPct int
}

func (r readerWithGap) EdgeElevProfile(handle uint64) ([]int32, []uint16) {
	if int(graph.DecodeForestPct(r.EdgeTags2(handle))) == r.forestPct {
		return nil, nil
	}
	return r.GraphReader.EdgeElevProfile(handle)
}

func eleOf(p ElevationPoint) float64 {
	if p.EleM == nil {
		return 0
	}
	return *p.EleM
}

// The quality of a loop and its overlap compare the ways used from end to end,
// also when the route begins or ends at a node. Parts of ways only count when
// there is nothing else.
func TestRoutes_WaysForTheComparisonOfLoops(t *testing.T) {
	r := newTestRouter(threeWays())
	cfg := simpleCostConfig()
	flat := func(forest uint8, west bool) float64 {
		if west {
			return 100 + float64(forest)
		}
		return 1 + float64(forest)
	}
	cfg.EdgeCostRaw = func(tags1, tags2 uint64) EdgeCostFactors {
		return EdgeCostFactors{Flat: float32(flat(graph.DecodeForestPct(tags2), graph.DecodeIsReverse(tags1)))}
	}
	wayM := haversineSum([]LatLonEle{{Lat: 47, Lon: 11}, {Lat: 47, Lon: 11.02}})
	climbM := map[bool]map[uint8]float64{false: {10: 40, 100: 40}, true: {30: 80}} // by direction
	for _, tc := range []struct {
		from, to float64
		forest   []uint8
		counting []uint8
		part     float64 // of each way that counts
	}{
		{11.015, 11.045, []uint8{10, 100, 30}, []uint8{100}, 1},
		{11.045, 11.015, []uint8{30, 100, 10}, []uint8{100}, 1},
		{11, 11.045, []uint8{10, 100, 30}, []uint8{100, 10}, 1},
		{11.045, 11, []uint8{30, 100, 10}, []uint8{100, 10}, 1},
		{11.015, 11.06, []uint8{10, 100, 30}, []uint8{100, 30}, 1},
		{11.06, 11.015, []uint8{30, 100, 10}, []uint8{100, 30}, 1},
		{11, 11.02, []uint8{10}, []uint8{10}, 1},
		{11.02, 11, []uint8{10}, []uint8{10}, 1},
		{11.025, 11.035, []uint8{100}, []uint8{100}, 0.5},
		{11.035, 11.025, []uint8{100}, []uint8{100}, 0.5},
		{11.055, 11.045, []uint8{30}, []uint8{30}, 0.5},
		{11.015, 11.025, []uint8{10, 100}, []uint8{10, 100}, 0.25},
		{11.025, 11.015, []uint8{100, 10}, []uint8{100, 10}, 0.25},
		// Less than a metre beside a node.
		{11.000008, 11.045, []uint8{10, 100, 30}, []uint8{100, 10}, 1},
		{11.045, 11.000008, []uint8{30, 100, 10}, []uint8{100, 10}, 1},
		{11.000008, 11.019992, []uint8{10}, []uint8{10}, 1},
	} {
		route, err := r.RouteVia(context.Background(), []LatLon{{Lat: 47, Lon: tc.from}, {Lat: 47, Lon: tc.to}}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("%v to %v: ", tc.from, tc.to)
		forestOf := func(tags2 []uint64) (pcts []uint8) {
			for _, tags := range tags2 {
				pcts = append(pcts, graph.DecodeForestPct(tags))
			}
			return pcts
		}
		var counting []uint64
		for _, handle := range route.EdgeHandles {
			counting = append(counting, r.reader.EdgeTags2(handle))
		}
		if got := forestOf(route.EdgeTags2); !slices.Equal(got, tc.forest) || len(route.EdgeTags1) != len(got) {
			t.Errorf("%sforest %v, want %v", name, got, tc.forest)
		}
		if got := forestOf(counting); !slices.Equal(got, tc.counting) {
			t.Errorf("%sways with forest %v count, want %v", name, got, tc.counting)
			continue
		}
		var lengthM, quality, climb float64
		west := tc.from > tc.to
		for _, forest := range tc.counting {
			lengthM += tc.part * wayM
			quality += tc.part * wayM * flat(forest, west)
			climb += tc.part * climbM[west][forest]
		}
		assertInDelta(t, lengthM, float64(route.DistSum), 5, name+"length")
		assertInDelta(t, quality/lengthM, float64(route.QualitySum/route.DistSum), 0.5, name+"quality")
		assertInDelta(t, climb, route.WholeWaysAscentM, 0.2, name+"climb")
	}
}

// Two ways join two crossings, one of them a bit longer. The way back of a loop
// avoids the one of the way there, whichever of them the lookup finds first.
func TestRouteVia_PenaltyAppliesBetweenTwoCrossings(t *testing.T) {
	nodes := [][3]float64{{47, 11, 5000}, {47, 11.02, 5000}, {47.003, 11.01, 5000}}
	lineM := func(from, to int) int {
		return int(100 * haversineSum([]LatLonEle{{Lat: nodes[from][0], Lon: nodes[from][1]}, {Lat: nodes[to][0], Lon: nodes[to][1]}}))
	}
	direct := [][2]int{{0, 1}, {1, 0}}
	around := [][2]int{{0, 2}, {2, 0}, {2, 1}, {1, 2}}
	for name, order := range map[string][][2]int{"direct way first": slices.Concat(direct, around), "direct way last": slices.Concat(around, direct)} {
		t.Run(name, func(t *testing.T) {
			var edges [][4]int
			for _, e := range order {
				edges = append(edges, [4]int{e[0], e[1], lineM(e[0], e[1]), int(graph.HighwayTrack)})
			}
			g := makeTestGraph(nodes, edges)
			g.OSMIDPool = []int64{100, 200}
			for node := range uint32(len(nodes)) {
				for edge := g.Offsets[node]; edge < g.Offsets[node+1]; edge++ {
					if node == 2 || g.Targets[edge] == 2 {
						g.EdgeOSMIdx[edge] = 1
					}
				}
			}
			for _, tc := range []struct {
				penalties map[int64]float32
				want      int64
			}{{nil, 100}, {map[int64]float32{100: 1.3}, 200}, {map[int64]float32{100: 1.3, 200: 1.3}, 100}} {
				for _, lons := range [][2]float64{{11, 11.02}, {11.02, 11}, {11.000005, 11.019995}} {
					cfg := simpleCostConfig()
					cfg.WayPenalties = tc.penalties
					r := newTestRouter(g)
					from, to := LatLon{Lat: 47, Lon: lons[0]}, LatLon{Lat: 47, Lon: lons[1]}
					via, errVia := r.RouteVia(t.Context(), []LatLon{from, to}, cfg)
					route, err := r.Route(t.Context(), RouteRequest{FromLat: from.Lat, FromLon: from.Lon, ToLat: to.Lat, ToLon: to.Lon}, cfg)
					if err != nil || errVia != nil {
						t.Fatal(err, errVia)
					}
					for _, got := range []*RouteResult{via, route} {
						if ways := ExtractWayIDsFromHandles(got.EdgeHandles, r.reader); len(ways) != 1 || !ways[tc.want] {
							t.Errorf("%v with penalties %v: ways %v, want %d", lons, tc.penalties, ways, tc.want)
						}
					}
				}
			}
		})
	}
}

// The graph stores each way in both directions. A route that begins in the middle
// of a way and goes on along ways of the same kind is one section either way.
func TestRoutes_SameWayInBothDirectionsIsOneSection(t *testing.T) {
	g := threeWays()
	for edge := range g.EdgeTags1 {
		g.EdgeTags1[edge] = g.EdgeTags1[edge]&(1<<61) | uint64(graph.HighwayTrack)
	}
	r := newTestRouter(g)
	for _, ends := range [][2]float64{{11.015, 11.045}, {11.045, 11.015}} {
		route, err := r.RouteVia(context.Background(), []LatLon{{Lat: 47, Lon: ends[0]}, {Lat: 47, Lon: ends[1]}}, simpleCostConfig())
		if err != nil {
			t.Fatal(err)
		}
		assertWaysCoverLine(t, route)
		if len(route.Segments) != 1 {
			t.Errorf("%v: %d sections, want 1", ends, len(route.Segments))
		}
	}
}

// Both places lie closer to the same node than the shortest part of a way.
func TestRoutes_BetweenPlacesAtOneNodeHaveTwoPoints(t *testing.T) {
	route, err := newTestRouter(threeWays()).RouteVia(context.Background(),
		[]LatLon{{Lat: 47, Lon: 11.0199999}, {Lat: 47, Lon: 11.0200001}}, simpleCostConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(route.Coordinates) != 2 || len(route.Segments) != 0 {
		t.Errorf("%d points and %d ways, want 2 and none", len(route.Coordinates), len(route.Segments))
	}
}

// The way back of a loop can begin on another way, a few metres beside the turn.
func TestMergeLegs_KeepsTheStartOfALegBesideTheOneBefore(t *testing.T) {
	leg := func(tags uint64, lons ...float64) *RouteResult {
		r := &RouteResult{}
		for _, lon := range lons {
			r.Coordinates = append(r.Coordinates, LatLonEle{Lat: 47, Lon: lon})
		}
		r.DistanceM = haversineSum(r.Coordinates)
		r.describeWays(lineWays{firstPoint: []int{0}, tags1: []uint64{tags}, tags2: []uint64{0}, fromM: []float64{0}, toM: []float64{r.DistanceM}})
		return r
	}
	for name, tc := range map[string]struct {
		backFrom             float64
		points, ways, backAt int
	}{
		"at the turn":     {11.02, 3, 2, 1},
		"beside the turn": {11.0201, 4, 3, 2},
	} {
		t.Run(name, func(t *testing.T) {
			route := MergeLegs([]*RouteResult{leg(1, 11, 11.02), leg(2, tc.backFrom, 11.01)})
			if len(route.Coordinates) != tc.points || len(route.EdgeCoordStart) != tc.ways {
				t.Fatalf("%d points and ways from %v, want %d and %d", len(route.Coordinates), route.EdgeCoordStart, tc.points, tc.ways)
			}
			back := route.Segments[1]
			if back.FromIdx != tc.backAt || route.Coordinates[back.FromIdx].Lon != tc.backFrom || route.EdgeCoordStart[tc.ways-1] != tc.backAt {
				t.Errorf("way back from point %d of %v, ways from %v", back.FromIdx, route.Coordinates, route.EdgeCoordStart)
			}
		})
	}
}

// A hill between two nodes costs far more than their elevations tell. When there
// is no other way, the route leads over it.
func TestRouteVia_OverHillsBetweenNodes(t *testing.T) {
	g := threeWays()
	for node := range g.NodeEle {
		g.NodeEle[node] = 5000
	}
	for i := range g.EdgeElevProf {
		g.EdgeElevProf[i] = []int32{5000, 6000, 7000, 6000, 5000}[i%5]
	}
	cfg := simpleCostConfig()
	cfg.UphillCost = 3000
	for _, lons := range [][2]float64{{11, 11.02}, {11.06, 11}, {11.01, 11.05}, {11.055, 11.005}} {
		from, to := LatLon{Lat: 47, Lon: lons[0]}, LatLon{Lat: 47, Lon: lons[1]}
		via, err := newTestRouter(g).RouteVia(t.Context(), []LatLon{from, to}, cfg)
		if err != nil {
			t.Errorf("%v: %v", lons, err)
			continue
		}
		assertInDelta(t, geo.DistanceHaversine(from.Lat, from.Lon, to.Lat, to.Lon), via.DistanceM, 1, "length")
	}
	// A caller's limit counts in the search over the hills as well.
	r := newTestRouter(g)
	from, err := r.snapToEdge(47, 11.01, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if route, err := r.routeToNode(t.Context(), from, 0, cfg, 1e4); !errors.Is(err, ErrNoRoute) {
		t.Errorf("route %v, error %v within the limit, want ErrNoRoute", route, err)
	}
	if _, err := r.routeToNode(t.Context(), from, 0, cfg, 1e7); err != nil {
		t.Errorf("with a high limit: %v", err)
	}
}
