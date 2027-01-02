package routing

import (
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

var (
	testStreet = &graph.RawTags{Highway: "residential", Surface: "asphalt"}
	testFerry  = &graph.RawTags{Highway: "ferry"}
)

const (
	riverLat   = 47.5
	westPier   = 11.5
	eastPier   = 11.504 // 300 m of water
	metresPerN = 111_195.0
)

// riverBetween returns two towns on both sides of a river. A ferry with the given
// number of parts joins their piers, and a bridge is that far up the river. Each
// town has a street of 300 m from the pier inland.
func riverBetween(t *testing.T, bridgeM float64, ferry *graph.RawTags, parts int) *UnifiedRouter {
	t.Helper()
	bridge := riverLat + bridgeM/metresPerN
	nodes := [][2]float64{{riverLat, westPier - 0.004}, {riverLat, westPier}, {riverLat, eastPier}, {riverLat, eastPier + 0.004}, {bridge, westPier}, {bridge, eastPier}}
	ways := []testWay{
		{from: 0, to: 1, tags: testStreet}, {from: 2, to: 3, tags: testStreet},
		{from: 1, to: 4, tags: testStreet}, {from: 4, to: 5, tags: testStreet}, {from: 5, to: 2, tags: testStreet},
	}
	last := 1
	for i := 1; i < parts; i++ {
		nodes = append(nodes, [2]float64{riverLat, westPier + (eastPier-westPier)*float64(i)/float64(parts)})
		ways = append(ways, testWay{from: last, to: len(nodes) - 1, tags: ferry})
		last = len(nodes) - 1
	}
	ways = append(ways, testWay{from: last, to: 2, tags: ferry})
	return newTestRouter(makeWays(nodes, ways))
}

func builtCosts(t *testing.T, p ProfileConfig) *CostConfig {
	t.Helper()
	cfg, err := BuildCostConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func ferryM(route *RouteResult) (metres float64) {
	for _, s := range route.Segments {
		if s.Highway == "ferry" {
			metres += s.ToDistM - s.FromDistM
		}
	}
	return metres
}

var westTown, eastTown = [2]float64{riverLat, westPier - 0.003}, [2]float64{riverLat, eastPier + 0.003}

func TestRoute_FerryHasToSaveAClearDetour(t *testing.T) {
	for _, profile := range ValidProfileNames {
		for _, tc := range []struct {
			name    string
			bridgeM float64
			allow   *bool
			ferry   bool
		}{
			{"bridge nearby", 500, nil, false},
			{"bridge far away", 8000, nil, true},
			{"switched on", 8000, new(true), true},
			{"switched off", 8000, new(false), false},
		} {
			t.Run(profile+"/"+tc.name, func(t *testing.T) {
				cfg := builtCosts(t, ProfileConfig{Profile: profile, AllowFerries: tc.allow})
				r := riverBetween(t, tc.bridgeM, testFerry, 1)
				for _, ends := range [][2][2]float64{{westTown, eastTown}, {eastTown, westTown}} {
					route, err := routeBothWays(t, r, ends[0], ends[1], cfg)
					if err != nil {
						t.Fatal(err)
					}
					if onBoard := ferryM(route); (onBoard > 0) != tc.ferry {
						t.Errorf("%.0f m, %.0f m of them on a ferry, want a ferry: %v", route.DistanceM, onBoard, tc.ferry)
					}
				}
			})
		}
	}
}

// Half of boarding is due at each end of a ferry, but not where the ferries only go
// on over the water, whichever way led there. So all searches charge the same.
func TestFerryPrice(t *testing.T) {
	// A street, a ferry in two parts from node 1 over node 2 to node 3, a street.
	nodes := [][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 11.504}, {47.5, 11.508}, {47.5, 11.513}, {47.502, 11.504}}
	onTheWater := float64(ferryCostPerMetre) * 601
	for _, tc := range []struct {
		name      string
		at2       *graph.RawTags // a way from node 2 to node 5
		boardings float64
	}{
		{"split on the water", nil, 1},
		{"junction with another ferry", testFerry, 1},
		{"junction with a closed way", &graph.RawTags{Highway: "residential", Access: "private"}, 1},
		{"stop at a pier with a street", testStreet, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ways := []testWay{{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testFerry}, {from: 2, to: 3, tags: testFerry}, {from: 3, to: 4, tags: testStreet}}
			if tc.at2 != nil {
				ways = append(ways, testWay{from: 2, to: 5, tags: tc.at2})
			}
			cfg := builtCosts(t, ProfileConfig{Profile: "hiking", TurnCost: new(float32(0))})
			r := newTestRouter(makeWays(nodes, ways))
			assertCrossing(t, r, nodes[1], nodes[3], cfg, tc.boardings*float64(ferryBoardingCost)+onTheWater)
		})
	}
}

// The only way to the eastern pier may lead there in one direction. Nobody gets away
// from it on land, but the crossing still ends there.
func TestFerryPrice_OneWayStepsToAPier(t *testing.T) {
	steps := &graph.RawTags{Highway: "steps", Oneway: true, OnewayBicycle: true, SingleDirection: true}
	nodes := [][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 11.504}, {47.5, 11.508}, {47.5, 11.513}}
	r := newTestRouter(makeWays(nodes, []testWay{
		{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testFerry}, {from: 2, to: 3, tags: testFerry}, {from: 4, to: 3, tags: steps, oneway: true},
	}))
	cfg := builtCosts(t, ProfileConfig{Profile: "hiking", TurnCost: new(float32(0))})
	assertCrossing(t, r, nodes[1], nodes[3], cfg, float64(ferryBoardingCost)+float64(ferryCostPerMetre)*601)
}

// A climb right before the pier is paid for on land, however many parts the data
// splits the ferry into.
func TestFerryPrice_AfterAClimb(t *testing.T) {
	var whole float64
	for _, parts := range []int{1, 8} {
		nodes, ways := [][2]float64{{47.5, 11.495}, {47.5, 11.49933}, {47.5, 11.5}}, []testWay{{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testStreet}}
		for i := range parts {
			nodes = append(nodes, [2]float64{47.5, 11.5 + 0.004*float64(i+1)/float64(parts)})
			ways = append(ways, testWay{from: i + 2, to: i + 3, tags: testFerry})
		}
		nodes = append(nodes, [2]float64{47.5, 11.51})
		g := makeWays(nodes, append(ways, testWay{from: parts + 2, to: parts + 3, tags: testStreet}))
		for edge, tags1 := range g.EdgeTags1 {
			if graph.IsFerry(tags1) {
				g.EdgeDist[edge] = uint32(30_080 / parts) // without the rounding of each part
			}
		}
		g.NodeEle[2], g.NodeEle[3] = 4880, 4880
		addSlopes(g, 0)
		r := newTestRouter(g)
		cfg := builtCosts(t, ProfileConfig{Profile: "hiking"})
		route, err := routeBothWays(t, r, [2]float64{47.5, 11.497}, [2]float64{47.5, 11.507}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if parts == 1 {
			whole = route.Cost
		}
		assertInDelta(t, whole, route.Cost, 0.1, "cost of a ferry in parts")
	}
}

// Each tile knows the whole ferry, but only the street on its own side.
func TestFerryPrice_StreetInTheNextTile(t *testing.T) {
	nodes := [][2]float64{{47.5, 11.965}, {47.5, 11.97}, {47.5, 12.03}, {47.5, 12.035}, {47.6, 12.001}, {47.6, 12.002}}
	west := makeWays(nodes, []testWay{{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testFerry}})
	east := makeWays(nodes, []testWay{{from: 1, to: 2, tags: testFerry}, {from: 2, to: 3, tags: testStreet}, {from: 4, to: 5, tags: testStreet}})
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{graph.TileIDFromCoord(47.5, 11.97): west, graph.TileIDFromCoord(47.5, 12.03): east})
	cfg := builtCosts(t, ProfileConfig{Profile: "hiking", TurnCost: new(float32(0))})
	assertCrossing(t, r, nodes[1], nodes[2], cfg, float64(ferryBoardingCost)+float64(ferryCostPerMetre)*4512.4)
}

// assertCrossing checks what each of the searches charges between two piers, in
// both directions. Near a border, a pier has a node in each tile.
func assertCrossing(t *testing.T, r *UnifiedRouter, from, to [2]float64, cfg *CostConfig, want float64) {
	t.Helper()
	for range 2 {
		start, _, _ := r.reader.NearestNode(from[0], from[1])
		goal, _, _ := r.reader.NearestNode(to[0], to[1])
		for _, coefficient := range []float32{cfg.Pass0Coefficient, 0} {
			res, err := findRouteUnified(t.Context(), r.reader, nil, nil, start, goal, cfg, coefficient, 0, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			assertInDelta(t, want, float64(res.totalCost), 10, "route")
		}
		rs, err := findReachable(t.Context(), r.reader, start, cfg, reachBudget{limit: 1e6}, maxExpansions)
		if err != nil {
			t.Fatal(err)
		}
		reached := map[uint64]float32{}
		for node, front := range rs.fronts {
			for _, id := range front.activeIDs {
				if cost := rs.slab.states[id].cost; reached[node] == 0 || cost < reached[node] {
					reached[node] = cost
				}
			}
		}
		assertInDelta(t, want, cheapestAt(r, goal, reached), 10, "search around a place")
		legacy, _ := findReachableLegacy(t.Context(), r.reader, start, cfg, 1e6, maxExpansions)
		clear(reached)
		for node, state := range legacy {
			reached[node] = state.Cost
		}
		assertInDelta(t, want, cheapestAt(r, goal, reached), 10, "older search around a place")
		bound := RunBackwardSearch(r.reader, goal, goal, 0, 0, cfg, 1e6)
		assertInDelta(t, want, cheapestAt(r, start, bound.LowerBound), 10, "search from the destination")
		from, to = to, from
	}
}

func cheapestAt(r *UnifiedRouter, node uint64, costs map[uint64]float32) float64 {
	lat, lon, _ := r.reader.NodeCoord(node)
	cheapest := math.Inf(1)
	for other, cost := range costs {
		if otherLat, otherLon, _ := r.reader.NodeCoord(other); otherLat == lat && otherLon == lon {
			cheapest = min(cheapest, float64(cost))
		}
	}
	return cheapest
}

// A place at a pier on the way, or a route worked out in parts, changes nothing.
func TestFerryPrice_PlaceAtAPier(t *testing.T) {
	r := riverBetween(t, 80_000, testFerry, 2)
	cfg := builtCosts(t, ProfileConfig{Profile: "hiking", TurnCost: new(float32(0))})
	from, to := LatLon{Lat: westTown[0], Lon: westTown[1]}, LatLon{Lat: eastTown[0], Lon: eastTown[1]}
	whole, err := r.RouteVia(t.Context(), []LatLon{from, to}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, lon := range []float64{westPier, eastPier} {
		via, err := r.RouteVia(t.Context(), []LatLon{from, {Lat: riverLat, Lon: lon}, to}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		assertInDelta(t, whole.Cost, via.Cost, 5, "cost over a place at a pier")
	}
	waterM := float64(ferryCostPerMetre) * ferryM(whole)
	if onLand := whole.Cost - float64(ferryBoardingCost) - waterM; onLand < 300 || onLand > 1500 {
		t.Errorf("cost %.0f with %.0f m of water leaves %.0f for 450 m of street", whole.Cost, ferryM(whole), onLand)
	}
	for _, seg := range []bool{true, false} {
		old := routingValleSeg
		routingValleSeg = seg
		route, err := routeBothWays(t, r, westTown, eastTown, cfg)
		routingValleSeg = old
		if err != nil {
			t.Fatal(err)
		}
		assertInDelta(t, whole.Cost, route.Cost, 5, "cost of the route in parts")
	}
}

// The piers of a crossing can have different heights in the terrain model. Nobody
// climbs on board.
func TestRoute_NoClimbBetweenPiers(t *testing.T) {
	g := makeWays([][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 11.504}, {47.5, 11.51}}, []testWay{
		{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testFerry}, {from: 2, to: 3, tags: testStreet},
	})
	level := newTestRouter(g)
	cfg := builtCosts(t, ProfileConfig{Profile: "hiking"})
	from, to := [2]float64{47.5, 11.497}, [2]float64{47.5, 11.507}
	want, err := routeBothWays(t, level, from, to, cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.NodeEle[4], g.NodeEle[5] = 5300, 5300
	addSlopes(g, 0)
	r := newTestRouter(g)
	for range 2 {
		route, err := routeBothWays(t, r, from, to, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if ferryM(route) == 0 || route.AscentM != 0 || route.DescentM != 0 || route.AscentSum != 0 {
			t.Errorf("%.0f m on board, climb %.1f m, descent %.1f m, sum %.1f", ferryM(route), route.AscentM, route.DescentM, route.AscentSum)
		}
		assertInDelta(t, want.Cost, route.Cost, 5, "cost with a higher pier")
		from, to = to, from
	}
}

func TestFerryCost(t *testing.T) {
	enriched := graph.EncodeEnrichmentTags(&graph.RawEnrichment{ForestPct: 5, NoiseScore: 90, TrafficClass: 6, ProtectedArea: 3, IsCycleroute: true, IsHikeroute: true})
	for _, profile := range ValidProfileNames {
		p := ProfileConfig{Profile: profile, SurfaceTendency: "trails", WetWeather: new(true), CyclerouteBoost: new(float32(1)), HikerouteBoost: new(float32(1))}
		cost := costsOf(t, p)
		for _, tags2 := range []uint64{0, enriched} {
			if got, want := cost(graph.EncodeOSMTags(testFerry), tags2), (EdgeCostFactors{Flat: ferryCostPerMetre, WayClass: wayClassFerry}); got != want {
				t.Errorf("%s: %+v, want %+v", profile, got, want)
			}
		}
		p.AllowFerries = new(false)
		if got := costsOf(t, p)(graph.EncodeOSMTags(testFerry), enriched); !got.Blocked() {
			t.Errorf("%s: %+v with ferries switched off", profile, got)
		}
	}
}

// The distances to the landmarks can come from a time when ferries were closed. Then
// they rate the far shore as if the way led over the bridge.
func TestRoute_FindsAFerryTheLandmarksDoNotKnow(t *testing.T) {
	r := riverBetween(t, 8000, testFerry, 1)
	g := r.reader.(*SingleGraphReader).G
	g.LandmarkMeta = &graph.LandmarkMetaData{LandmarkCount: 1, UphillThreshold: 7, DownhillThreshold: 7}
	// One landmark in the eastern town: two nodes far off, then the six of the towns.
	distances := []float32{0, 0, 17_000, 16_700, 300, 0, 8700, 8300}
	r = NewUnifiedRouter(&wrongLandmarks{&SingleGraphReader{G: g}, distances}, 1, 1, nil)
	cfg := builtCosts(t, ProfileConfig{Profile: "trekking"})
	for _, ends := range [][2][2]float64{{westTown, eastTown}, {eastTown, westTown}} {
		route, err := routeBothWays(t, r, ends[0], ends[1], cfg)
		if err != nil {
			t.Fatal(err)
		}
		if ferryM(route) == 0 {
			t.Errorf("%.0f m without the ferry", route.DistanceM)
		}
	}
}

// The distances to the landmarks must not exceed what a route costs, so a higher
// pier may not count as a climb there either.
func TestLandmarks_FerryBetweenPiersOfDifferentHeight(t *testing.T) {
	nodes := [][2]float64{{47.5, 11.5}, {47.5, 11.504}}
	g := makeWays(nodes, []testWay{{from: 0, to: 1, tags: testFerry}})
	g.NodeEle[3] = 8000
	tile := graph.TileIDFromCoord(47.5, 11.5)
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{tile: g})
	csr, dense, _, err := graph.BuildUnifiedCSR(t.Context(), r.reader.(*TiledGraphReader).tileDir, BuildLandmarkEdgeCostClosureCSR(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer csr.Close()
	denseAt := func(lon float64) uint32 {
		node, _, _ := r.reader.NearestNode(47.5, lon)
		_, local := SplitGlobalNodeID(node)
		return dense[tile][local]
	}
	for _, set := range LandmarkCostConfigs {
		costs := landmarkDijkstraUnified(t.Context(), csr, denseAt(nodes[0][1]), BuildLandmarkCostConfig(set, BuildLandmarkEdgeCostClosure()))
		assertInDelta(t, float64(ferryCostPerMetre)*300.5, float64(costs[denseAt(nodes[1][1])]), 5, "distance over the water")
	}
}

// islandRouter returns a shore and an island that only a ferry of about 7.5 km
// reaches. The terrain model has a hill in the middle of the water.
func islandRouter() *UnifiedRouter {
	g := makeWays([][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 11.6}, {47.5, 11.605}}, []testWay{
		{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testFerry}, {from: 2, to: 3, tags: testStreet},
	})
	for edge, tags1 := range g.EdgeTags1 {
		hill := int32(5000)
		if graph.DecodeHighway(tags1) == graph.HighwayFerry {
			hill = 42_000
		}
		half := uint16(min(65_535, g.EdgeDist[edge]/2))
		g.EdgeElevProf = append(g.EdgeElevProf, 5000, hill, 5000)
		g.EdgeElevSegDist = append(g.EdgeElevSegDist, half, half)
		g.EdgeElevOff[edge+1] = uint32(len(g.EdgeElevProf))
	}
	return newTestRouter(g)
}

func TestRoute_FerryIsLevel(t *testing.T) {
	cfg := builtCosts(t, ProfileConfig{Profile: "hiking"})
	route, err := routeBothWays(t, islandRouter(), [2]float64{47.5, 11.497}, [2]float64{47.5, 11.603}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if route.AscentM != 0 || route.DescentM != 0 || route.AscentSum != 0 {
		t.Errorf("climb %.1f m, descent %.1f m", route.AscentM, route.DescentM)
	}
	for _, p := range *route.ElevationProfile {
		if p.EleM == nil || *p.EleM != 500 {
			t.Fatalf("elevation %v at %.0f m, want 500", p.EleM, p.DistM)
		}
	}
	for _, s := range route.segmentsWithPace() {
		if onBoard := s.Highway == "ferry"; onBoard != (s.WalkingMinPerKm == 0 && s.AscentMPerKm == nil) {
			t.Errorf("%s: walking pace %v, climb %v", s.Highway, s.WalkingMinPerKm, s.AscentMPerKm)
		}
	}
	// The stored distances end at 655 m, the profile reaches the other shore.
	profile := *route.ElevationProfile
	assertInDelta(t, route.DistanceM, profile[len(profile)-1].DistM, 5, "length of the profile")
	assertInDelta(t, 7512, ferryM(route), 20, "length of the crossing")
	wantCost := float64(ferryBoardingCost) + float64(ferryCostPerMetre)*ferryM(route)
	if onLand := route.Cost - wantCost; onLand < 0 || onLand > 1500 {
		t.Errorf("cost %.0f, want %.0f and the streets", route.Cost, wantCost)
	}
}

func TestBetweenPiers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to int32
		cm       uint32
		want     []int32
	}{
		{"short", 100, 90, 30_000, []int32{100, 90}},
		{"no length", 100, 100, 0, []int32{100, 100}},
		{"one metre beyond a part", 100, 120, 65_635, []int32{100, 110, 120}},
	} {
		elevs, distances := betweenPiers(tc.from, tc.to, tc.cm)
		var sum uint32
		for _, d := range distances {
			sum += uint32(d)
		}
		if !slices.Equal(elevs, tc.want) || sum != tc.cm || len(distances) != len(elevs)-1 {
			t.Errorf("%s: %v over %v, want %v over %d", tc.name, elevs, distances, tc.want, tc.cm)
		}
	}
}

// A place in the middle of the water belongs on the nearest street.
func TestPlacesAreNeverOnAFerry(t *testing.T) {
	cfg := builtCosts(t, ProfileConfig{Profile: "hiking"})
	r := riverBetween(t, 8000, testFerry, 4)
	for _, lon := range []float64{westPier + 0.0012, eastPier - 0.0012} {
		ve, err := r.snapToEdge(riverLat, lon, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if hw := graph.DecodeHighway(ve.Proj.EdgeTags1); hw != graph.HighwayResidential {
			t.Errorf("place at %.4f is on a way of kind %d", lon, hw)
		}
		node, _, ok := r.snapToNode(riverLat, lon, cfg)
		if !ok {
			t.Fatal("no node")
		}
		if _, at, _ := r.reader.NodeCoord(node); float64(at)/1e7 > westPier+0.0001 && float64(at)/1e7 < eastPier-0.0001 {
			t.Errorf("search starts in the water at %d", at)
		}
	}
}

func TestIsochrone_StaysOnThisSideOfTheWater(t *testing.T) {
	m := &GraphManager{unifiedRouter: riverBetween(t, 80_000, testFerry, 1)}
	iso, err := m.Isochrone(t.Context(), IsochroneRequest{Lat: riverLat, Lon: westPier, Profile: "trekking", Minutes: []int{60}})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range iso.Reachable {
		if node.Lat < riverLat+0.01 && node.Lon > eastPier-0.001 {
			t.Errorf("reached %.4f, %.4f over the water", node.Lat, node.Lon)
		}
	}
}

// Tiles store an unknown kind of way like a ferry. So the import must not pass on
// any kind that has no value of its own.
func TestEveryImportedWayHasAKind(t *testing.T) {
	source, err := os.ReadFile("../osm/skadia-osm.lua")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?s)local routable_highways = \{(.*?)\}`).FindStringSubmatch(string(source))
	if list == nil {
		t.Fatal("no list of imported ways")
	}
	var kinds []string
	for _, m := range regexp.MustCompile(`(\w+)=true`).FindAllStringSubmatch(list[1], -1) {
		kinds = append(kinds, m[1])
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*highway\s*=\s*'(\w+)'`).FindAllStringSubmatch(string(source), -1) {
		kinds = append(kinds, m[1])
	}
	if len(kinds) < 23 || !slices.Contains(kinds, "ferry") || !slices.Contains(kinds, "via_ferrata") {
		t.Fatalf("not the list to test: %s", strings.Join(kinds, ", "))
	}
	for _, kind := range kinds {
		value := graph.DecodeHighway(graph.EncodeOSMTags(&graph.RawTags{Highway: kind}))
		if graph.HighwayName(value) != kind {
			t.Errorf("%s is stored as %q", kind, graph.HighwayName(value))
		}
	}
}

// The ferry can lie in a tile without elevations, between two with some. The
// difference between the shores is no climb there either.
func TestLineWays_ClimbGoesOnAfterAFerry(t *testing.T) {
	street, ferry := graph.EncodeOSMTags(testStreet), graph.EncodeOSMTags(testFerry)
	w := lineWays{tags1: []uint64{street, ferry, ferry, street}, fromM: []float64{0, 100, 200, 300}, toM: []float64{100, 200, 300, 400}}
	at := func(distM, eleM float64) ElevationPoint { return ElevationPoint{DistM: distM, EleM: &eleM} }
	for _, tc := range []struct {
		name         string
		onBoard      []ElevationPoint
		ascent, fall float64
	}{
		{"elevations of the piers", []ElevationPoint{at(200, 515), at(300, 530)}, 15, 2},
		{"no elevations on board", nil, 13, 2},
	} {
		profile := slices.Concat([]ElevationPoint{at(0, 490), at(50, 500), at(100, 498)}, tc.onBoard, []ElevationPoint{at(350, 532), at(400, 535)})
		if ascent, fall := w.climbOf(profile); ascent != tc.ascent || fall != tc.fall {
			t.Errorf("%s: ascent %v, descent %v, want %v and %v", tc.name, ascent, fall, tc.ascent, tc.fall)
		}
	}
}

// Without a terrain model, tiles have offsets of elevations but no elevations.
func TestRoute_TilesWithoutElevations(t *testing.T) {
	g := makeWays([][2]float64{{47.5, 11.495}, {47.5, 11.5}, {47.5, 11.504}, {47.5, 11.51}}, []testWay{
		{from: 0, to: 1, tags: testStreet}, {from: 1, to: 2, tags: testFerry}, {from: 2, to: 3, tags: testStreet},
	})
	g.EdgeElevOff = slices.Clone(g.EdgeGeomOff)
	clear(g.NodeEle)
	route, err := routeBothWays(t, newTestRouter(g), [2]float64{47.5, 11.497}, [2]float64{47.5, 11.507}, builtCosts(t, ProfileConfig{Profile: "hiking"}))
	if err != nil {
		t.Fatal(err)
	}
	if ferryM(route) == 0 || route.AscentM != 0 || route.DescentM != 0 {
		t.Errorf("%.0f m on board, climb %.1f m, descent %.1f m", ferryM(route), route.AscentM, route.DescentM)
	}
}
