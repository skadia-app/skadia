package routing

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func costsOf(t *testing.T, p ProfileConfig) func(tags1, tags2 uint64) EdgeCostFactors {
	t.Helper()
	cfg, err := BuildCostConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.EdgeCost
}

// A profile that makes everything as cheap as possible must not open a way.
func TestEdgeCost_NoBonusOpensABlockedWay(t *testing.T) {
	cheap := ProfileConfig{
		Profile: "road", CyclewayCost: new(float32(0.5)), PrimaryCost: new(float32(0.5)),
		CyclerouteBoost: new(float32(1)), HikerouteBoost: new(float32(1)), ProtectedBonus: new(float32(1)),
	}
	tags2 := graph.EncodeEnrichmentTags(&graph.RawEnrichment{ProtectedArea: 3, IsCycleroute: true, IsHikeroute: true})
	cost := costsOf(t, cheap)
	for _, highway := range []string{"cycleway", "primary"} {
		for _, surface := range []string{"dirt", "earth", "ground", "mud", "grass", "sand", "snow", "ice"} {
			way := graph.RawTags{Highway: highway, Surface: surface, Foot: "no"}
			if got := cost(graph.EncodeOSMTags(&way), tags2); !got.Blocked() {
				t.Errorf("%s with surface %s: cost = %v, want blocked", highway, surface, got.Flat)
			}
		}
	}
}

// Trekking covers all these way types. Rated mountain bike trails are tested separately.
func TestWayAccess(t *testing.T) {
	const (
		open = iota
		destination
		pushing
		closed
	)
	names := [...]string{"open", "open to a destination", "pushing", "closed"}
	type use struct{ bike, foot int }
	for _, tc := range []struct {
		name string
		tags graph.RawTags
		want use
	}{
		{"no tags", graph.RawTags{Highway: "path"}, use{open, open}},
		{"access=yes", graph.RawTags{Highway: "path", Access: "yes"}, use{open, open}},
		{"access=no", graph.RawTags{Highway: "path", Access: "no"}, use{closed, closed}},
		{"access=private", graph.RawTags{Highway: "track", Access: "private"}, use{closed, closed}},
		{"access=customers", graph.RawTags{Highway: "service", Access: "customers"}, use{open, open}},
		{"access=destination", graph.RawTags{Highway: "service", Access: "destination"}, use{destination, destination}},
		{"a value the tiles do not know", graph.RawTags{Highway: "track", Access: "forestry"}, use{open, open}},

		// The own tag counts before the general one.
		{"access=no, bicycle=yes", graph.RawTags{Highway: "path", Access: "no", Bicycle: "yes"}, use{open, closed}},
		{"access=no, bicycle=designated", graph.RawTags{Highway: "path", Access: "no", Bicycle: "designated"}, use{open, closed}},
		{"access=private, bicycle=permissive", graph.RawTags{Highway: "track", Access: "private", Bicycle: "permissive"}, use{open, closed}},
		{"access=no, bicycle=destination", graph.RawTags{Highway: "track", Access: "no", Bicycle: "destination"}, use{destination, closed}},
		{"access=private, bicycle=customers", graph.RawTags{Highway: "track", Access: "private", Bicycle: "customers"}, use{open, closed}},
		{"access=no, foot=yes", graph.RawTags{Highway: "path", Access: "no", Foot: "yes"}, use{pushing, open}},
		{"access=private, foot=designated", graph.RawTags{Highway: "path", Access: "private", Foot: "designated"}, use{closed, open}},
		{"access=private, foot=permissive", graph.RawTags{Highway: "path", Access: "private", Foot: "permissive"}, use{closed, open}},
		{"access=destination, both released", graph.RawTags{Highway: "service", Access: "destination", Bicycle: "yes", Foot: "yes"}, use{open, open}},
		{"foot=no", graph.RawTags{Highway: "path", Foot: "no"}, use{open, closed}},
		{"foot=private", graph.RawTags{Highway: "track", Foot: "private"}, use{open, closed}},
		{"bicycle=private", graph.RawTags{Highway: "track", Bicycle: "private"}, use{closed, open}},
		{"bicycle=private, foot=yes", graph.RawTags{Highway: "path", Bicycle: "private", Foot: "yes"}, use{closed, open}},

		// Closed to bikes: push where walking is allowed.
		{"bicycle=no", graph.RawTags{Highway: "path", Bicycle: "no"}, use{pushing, open}},
		{"bicycle=no, foot=yes", graph.RawTags{Highway: "footway", Bicycle: "no", Foot: "yes"}, use{pushing, open}},
		{"bicycle=no, foot=permissive", graph.RawTags{Highway: "path", Bicycle: "no", Foot: "permissive"}, use{pushing, open}},
		{"bicycle=no, foot=no", graph.RawTags{Highway: "track", Bicycle: "no", Foot: "no"}, use{closed, closed}},
		{"bicycle=no, foot=private", graph.RawTags{Highway: "track", Bicycle: "no", Foot: "private"}, use{closed, closed}},
		{"access=no, bicycle=no", graph.RawTags{Highway: "path", Access: "no", Bicycle: "no"}, use{closed, closed}},
		{"access=private, bicycle=no, foot=designated", graph.RawTags{Highway: "path", Access: "private", Bicycle: "no", Foot: "designated"}, use{pushing, open}},

		// Values of the bicycle tag with a meaning of their own. None opens a private way.
		{"bicycle=dismount", graph.RawTags{Highway: "path", Bicycle: "dismount"}, use{pushing, open}},
		{"access=private, bicycle=dismount, foot=yes", graph.RawTags{Highway: "path", Access: "private", Bicycle: "dismount", Foot: "yes"}, use{closed, open}},
		{"bicycle=use_sidepath", graph.RawTags{Highway: "secondary", Bicycle: "use_sidepath"}, use{destination, open}},
		{"footway, bicycle=use_sidepath", graph.RawTags{Highway: "footway", Bicycle: "use_sidepath"}, use{pushing, open}},
		{"pedestrian, bicycle=use_sidepath", graph.RawTags{Highway: "pedestrian", Bicycle: "use_sidepath"}, use{pushing, open}},
		{"bridleway, bicycle=use_sidepath", graph.RawTags{Highway: "bridleway", Bicycle: "use_sidepath"}, use{pushing, open}},
		{"footway, bicycle=use_sidepath, foot=no", graph.RawTags{Highway: "footway", Bicycle: "use_sidepath", Foot: "no"}, use{closed, closed}},
		{"access=private, bicycle=use_sidepath, foot=yes", graph.RawTags{Highway: "path", Access: "private", Bicycle: "use_sidepath", Foot: "yes"}, use{closed, open}},
		{"access=no, bicycle=use_sidepath, foot=yes", graph.RawTags{Highway: "path", Access: "no", Bicycle: "use_sidepath", Foot: "yes"}, use{pushing, open}},
		{"trunk, bicycle=use_sidepath, foot=yes", graph.RawTags{Highway: "trunk", Bicycle: "use_sidepath", Foot: "yes"}, use{closed, open}},

		// Nobody pushes a bike along the lane of a main road.
		{"primary, bicycle=no", graph.RawTags{Highway: "primary", Bicycle: "no"}, use{closed, open}},
		{"primary, bicycle=no, no sidewalk", graph.RawTags{Highway: "primary", Bicycle: "no", Sidewalk: "no"}, use{closed, open}},
		{"primary, bicycle=no, sidewalk", graph.RawTags{Highway: "primary", Bicycle: "no", Sidewalk: "right"}, use{pushing, open}},
		{"secondary, bicycle=no, foot=yes", graph.RawTags{Highway: "secondary", Bicycle: "no", Foot: "yes"}, use{pushing, open}},
		{"residential, bicycle=no", graph.RawTags{Highway: "residential", Bicycle: "no"}, use{pushing, open}},

		// A trunk road needs the release for the own way of travelling.
		{"trunk", graph.RawTags{Highway: "trunk"}, use{closed, closed}},
		{"trunk, access=yes", graph.RawTags{Highway: "trunk", Access: "yes"}, use{closed, closed}},
		{"trunk, bicycle=yes", graph.RawTags{Highway: "trunk", Bicycle: "yes"}, use{open, closed}},
		{"trunk_link, bicycle=designated", graph.RawTags{Highway: "trunk_link", Bicycle: "designated"}, use{open, closed}},
		{"trunk, bicycle=destination", graph.RawTags{Highway: "trunk", Bicycle: "destination"}, use{closed, closed}},
		{"trunk, foot=yes", graph.RawTags{Highway: "trunk", Foot: "yes"}, use{closed, open}},
		{"trunk, bicycle=no, foot=yes", graph.RawTags{Highway: "trunk", Bicycle: "no", Foot: "yes", Sidewalk: "both"}, use{closed, open}},

		// A one-way trunk road stays closed to bikes, walkers have no direction.
		{"one-way trunk, both released", graph.RawTags{Highway: "trunk", Oneway: true, OnewayBicycle: true, Bicycle: "yes", Foot: "yes"}, use{closed, open}},
		{"one-way trunk_link, bicycle=designated", graph.RawTags{Highway: "trunk_link", Oneway: true, OnewayBicycle: true, Bicycle: "designated"}, use{closed, closed}},
		{"one-way trunk with released contraflow", graph.RawTags{Highway: "trunk", Oneway: true, Bicycle: "yes"}, use{closed, closed}},

		// Motorways stay closed.
		{"motorway released for all", graph.RawTags{Highway: "motorway", Access: "yes", Bicycle: "designated", Foot: "designated", Sidewalk: "both"}, use{closed, closed}},
		{"motorway_link released for all", graph.RawTags{Highway: "motorway_link", Access: "yes", Bicycle: "yes", Foot: "yes"}, use{closed, closed}},

		// A ship takes a bike or it does not. Nobody pushes one over the water.
		{"ferry", graph.RawTags{Highway: "ferry"}, use{open, open}},
		{"ferry, both released", graph.RawTags{Highway: "ferry", Bicycle: "yes", Foot: "yes"}, use{open, open}},
		{"ferry, foot=yes", graph.RawTags{Highway: "ferry", Foot: "yes"}, use{open, open}},
		{"ferry, bicycle=no", graph.RawTags{Highway: "ferry", Bicycle: "no"}, use{closed, open}},
		{"ferry, bicycle=no, foot=yes", graph.RawTags{Highway: "ferry", Bicycle: "no", Foot: "yes"}, use{closed, open}},
		{"ferry, foot=no", graph.RawTags{Highway: "ferry", Foot: "no"}, use{open, closed}},
		{"ferry, access=no", graph.RawTags{Highway: "ferry", Access: "no"}, use{closed, closed}},
		{"ferry, access=private", graph.RawTags{Highway: "ferry", Access: "private"}, use{closed, closed}},
		{"ferry, access=private, bicycle=yes", graph.RawTags{Highway: "ferry", Access: "private", Bicycle: "yes"}, use{open, closed}},
		{"ferry, access=no, foot=yes", graph.RawTags{Highway: "ferry", Access: "no", Foot: "yes"}, use{closed, open}},
		{"ferry, access=destination", graph.RawTags{Highway: "ferry", Access: "destination"}, use{destination, destination}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tags1, tags2 := graph.EncodeOSMTags(&tc.tags), graph.EncodeEdgeTags2(&tc.tags, &graph.RawEnrichment{})
			released := graph.EncodeOSMTags(&graph.RawTags{Highway: tc.tags.Highway, Bicycle: "yes", Foot: "yes"})
			for profile, want := range map[string]int{"trekking": tc.want.bike, "hiking": tc.want.foot} {
				cost := costsOf(t, ProfileConfig{Profile: profile})
				got, free := cost(tags1, tags2), cost(released, tags2)
				use := closed
				switch {
				case got.Blocked():
				case got == free:
					use = open
				case got.Flat == free.Flat+toDestinationPenalty:
					use = destination
				case got.Flat == free.Flat+pushingBikePenalty:
					use = pushing
				default:
					t.Fatalf("%s: cost %v, %v when released", profile, got.Flat, free.Flat)
				}
				if use != want {
					t.Errorf("%s: %s, want %s", profile, names[use], names[want])
				}
			}
		})
	}
}

// Bikes may use a released trunk road in both directions, but a one-way one in none.
func TestWayAccess_ReleasedTrunkRoads(t *testing.T) {
	for _, highway := range []string{"trunk", "trunk_link"} {
		for _, profile := range []string{"trekking", "gravel", "mtb", "road"} {
			cost := costsOf(t, ProfileConfig{Profile: profile})
			for name, way := range map[string]graph.RawTags{
				"both directions":                  {},
				"one-way":                          {Oneway: true, OnewayBicycle: true},
				"one-way with released contraflow": {Oneway: true},
			} {
				way.Highway, way.Bicycle = highway, "yes"
				tags1 := graph.EncodeOSMTags(&way)
				for direction, tags := range map[string]uint64{"forward": tags1, "backward": graph.OppositeDirection(tags1)} {
					if got := cost(tags, 0).Blocked(); got != way.Oneway {
						t.Errorf("%s on %s, %s, %s: blocked %v", profile, highway, name, direction, got)
					}
				}
			}
		}
	}
}

// An access surcharge applies on top of the cost of the surface.
func TestEdgeCost_AccessCountsOnUnpavedRoads(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	price := func(tags graph.RawTags) float32 {
		tags.Highway, tags.Surface = "service", "gravel"
		return cost(graph.EncodeOSMTags(&tags), 0).Flat
	}
	free := price(graph.RawTags{})
	for name, tc := range map[string]struct {
		tags graph.RawTags
		more float32
	}{
		"access=destination":  {graph.RawTags{Access: "destination"}, toDestinationPenalty},
		"bicycle=destination": {graph.RawTags{Bicycle: "destination"}, toDestinationPenalty},
		"released for bikes":  {graph.RawTags{Access: "destination", Bicycle: "yes"}, 0},
		"bicycle=no":          {graph.RawTags{Bicycle: "no"}, pushingBikePenalty},
	} {
		if got := price(tc.tags); got != free+tc.more {
			t.Errorf("%s: cost %v, want %v", name, got, free+tc.more)
		}
	}
}

// Neither bonuses nor cheap ways make pushing a bike cheaper.
func TestEdgeCost_PushingIsNeverReduced(t *testing.T) {
	tags2 := graph.EncodeEnrichmentTags(&graph.RawEnrichment{ProtectedArea: 3, IsCycleroute: true, IsHikeroute: true})
	tags1 := encodeTagsFull(&graph.RawTags{Highway: "track", Surface: "gravel", Bicycle: "no"})
	for _, profile := range []string{"trekking", "mtb", "gravel", "road"} {
		got := costsOf(t, ProfileConfig{
			Profile: profile, TrackCost: new(float32(0.5)), ProtectedBonus: new(float32(1)),
			CyclerouteBoost: new(float32(1)), HikerouteBoost: new(float32(1)),
		})(tags1, tags2)
		if got.Blocked() || got.CostMin() < 1+pushingBikePenalty {
			t.Errorf("%s: %+v, want at least the whole penalty on top of 1", profile, got)
		}
	}
}

// The landmark distances serve all profiles. So their costs must not leave out a way
// that one of them may use, nor charge it for what applies only to some of them:
// access tags and one-way directions.
func TestLandmarkClosure_CountsNoAccessRule(t *testing.T) {
	landmark := BuildLandmarkEdgeCostClosure()
	const access, direction = uint64(0x1ff) << 24, uint64(1)<<36 | uint64(1)<<37 | uint64(1)<<61
	var checked, trunks int
	for name, cfg := range profileCostParityConfigs(t) {
		cost := buildEdgeCostClosure(cfg)
		for _, tags := range profileCostParityTags() {
			if graph.DecodeSacScale(tags[0]) == 7 || graph.DecodeMtbScale(tags[0]) == 7 {
				continue // no such grade
			}
			for _, highway := range []uint8{graph.DecodeHighway(tags[0]), graph.HighwayTrunk} {
				tags1 := tags[0]&^0x1f | uint64(highway)
				if cost(tags1, tags[1]).Blocked() {
					continue
				}
				free := tags1 &^ (access | direction)
				if highway == graph.HighwayTrunk || highway == graph.HighwayTrunkLink {
					free |= uint64(graph.AccessYes) << 30
					trunks++
				}
				checked++
				if got, want := landmark(tags1, tags[1]), landmark(free, tags[1]); got.Blocked() || got != want {
					t.Fatalf("%s may use %#x/%#x: %+v for the landmarks, %+v without access tags", name, tags1, tags[1], got, want)
				}
			}
		}
	}
	if checked == 0 || trunks == 0 {
		t.Errorf("%d ways, %d trunk roads: not the case to test", checked, trunks)
	}
}

// Bikes avoid a long way closed to them, but push along a short one. Both
// searches of a route see the same ways at the same price.
func TestRoute_PushesBikesOnlyForShortWays(t *testing.T) {
	const footway, residential = uint64(graph.HighwayFootway), uint64(graph.HighwayResidential)
	oneWay := graph.EncodeOSMTags(&graph.RawTags{Highway: "residential", Oneway: true, OnewayBicycle: true})
	dirt := encodeTags("path", "dirt")
	for _, tc := range []struct {
		name     string
		shortcut int // length of the way from 0 to 1, in cm
		tags     uint64
		wantM    float64
	}{
		{"short dirt connection", 2_000, dirt, 20},
		{"long dirt connection", 40_000, dirt, 1_600},
		{"short without release", 2_000, footway, 20},
		{"long without release", 40_000, footway, 1_600},
		{"short", 2_000, footway | uint64(graph.AccessNo)<<27, 20},
		{"long", 40_000, footway | uint64(graph.AccessNo)<<27, 1_600},
		{"short, also closed to walkers", 2_000, footway | uint64(graph.AccessNo)<<27 | uint64(graph.AccessNo)<<30, 1_600},
		{"one-way street with the direction", 2_000, oneWay, 20},
		{"one-way street against the direction", 2_000, graph.OppositeDirection(oneWay), 1_600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			back := tc.tags
			if graph.DecodeOneway(back) {
				back = graph.OppositeDirection(back)
			}
			g := makeTestGraph([][3]float64{{47, 11, 5000}, {47.002, 11, 5000}, {47.001, 11.003, 5000}}, [][4]int{
				{0, 1, tc.shortcut, int(tc.tags)}, {1, 0, tc.shortcut, int(back)},
				{0, 2, 80_000, int(residential)}, {2, 0, 80_000, int(residential)},
				{2, 1, 80_000, int(residential)}, {1, 2, 80_000, int(residential)},
			})
			profile := "trekking"
			if tc.tags == dirt {
				profile = "road"
			}
			cfg, err := BuildCostConfig(ProfileConfig{Profile: profile, TurnCost: new(float32(0))})
			if err != nil {
				t.Fatal(err)
			}
			reader := &SingleGraphReader{G: g}
			found, err := findRouteUnified(t.Context(), reader, nil, nil, 0, 1, cfg, 0, 0, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			path := found.state.pathTo(1, noParent)
			if gotM := map[int]float64{2: float64(tc.shortcut) / 100, 3: 1_600}[len(path)]; gotM != tc.wantM {
				t.Errorf("route of %v m over %d nodes, want %v m", gotM, len(path), tc.wantM)
			}
			price := cfg.EdgeCost(residential, 0).Flat
			if tc.wantM < 1_600 {
				price = cfg.EdgeCost(tc.tags, 0).Flat
			}
			want := tc.wantM * float64(price)
			assertInDelta(t, want, float64(found.totalCost), 0.01, "cost of the route")
			bound, ok := RunBackwardSearch(reader, 1, 1, 0, 0, cfg, 1e6).LowerBound[0]
			if !ok {
				t.Fatal("the backward search does not reach the start")
			}
			assertInDelta(t, want, float64(bound), 0.01, "cost of the backward search")
		})
	}
}

// A place belongs on the nearest way the profile may use, and all tags of the way count.
func TestSnapToEdge_FollowsTheAccessRule(t *testing.T) {
	// The first way is the nearest one. The second one is a road beside it.
	waysAt := func(t *testing.T, near graph.RawTags, roadM float64) *UnifiedRouter {
		t.Helper()
		lat := 47 + roadM/111_195
		g := makeTestGraph([][3]float64{{47, 11, 5000}, {47, 11.002, 5000}, {lat, 11, 5000}, {lat, 11.002, 5000}}, [][4]int{
			{0, 1, 15_200, 0}, {1, 0, 15_200, 0},
			{2, 3, 15_200, int(graph.HighwayResidential)}, {3, 2, 15_200, int(graph.HighwayResidential)},
		})
		tags1, tags2 := graph.EncodeOSMTags(&near), graph.EncodeEdgeTags2(&near, &graph.RawEnrichment{})
		for edge := range 2 {
			g.EdgeTags1[edge], g.EdgeTags2[edge] = tags1, tags2
		}
		return newTestRouter(g)
	}
	bike := ProfileConfig{Profile: "trekking"}
	climber := ProfileConfig{Profile: "hiking", MaxViaFerrata: new(3)}
	viaFerrata := func(scale string) graph.RawTags {
		return graph.RawTags{Highway: "via_ferrata", ViaFerrataScale: scale}
	}
	for _, tc := range []struct {
		name    string
		near    graph.RawTags
		roadM   float64
		profile ProfileConfig
		onRoad  bool
	}{
		{"open path", graph.RawTags{Highway: "path"}, 10, bike, false},
		{"private way", graph.RawTags{Highway: "track", Access: "private"}, 60, bike, true},
		{"private way released for bikes", graph.RawTags{Highway: "track", Access: "private", Bicycle: "yes"}, 60, bike, false},
		{"footway without release", graph.RawTags{Highway: "footway"}, 10, bike, false},
		{"footway closed to walkers", graph.RawTags{Highway: "footway", Foot: "no"}, 10, bike, true},
		{"bikes not allowed, open to walkers", graph.RawTags{Highway: "footway", Bicycle: "no"}, 10, bike, false},
		{"closed to bikes and walkers", graph.RawTags{Highway: "footway", Bicycle: "no", Foot: "no"}, 10, bike, true},
		{"main road with a sidewalk, no bikes", graph.RawTags{Highway: "primary", Bicycle: "no", Sidewalk: "both"}, 60, bike, false},
		{"main road without a sidewalk, no bikes", graph.RawTags{Highway: "primary", Bicycle: "no"}, 60, bike, true},
		{"walkers not allowed", graph.RawTags{Highway: "path", Foot: "no"}, 60, climber, true},
		{"via ferrata within the limit", viaFerrata("2"), 60, climber, false},
		{"via ferrata above the limit", viaFerrata("5"), 60, climber, true},
		{"via ferrata without a grade", viaFerrata(""), 60, climber, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := BuildCostConfig(tc.profile)
			if err != nil {
				t.Fatal(err)
			}
			ve, err := waysAt(t, tc.near, tc.roadM).snapToEdge(47, 11.001, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if onRoad := ve.GlobalA >= 2; onRoad != tc.onRoad {
				t.Errorf("place on the road: %v, want %v", onRoad, tc.onRoad)
			}
			if ve.CostA >= costBlocked || ve.CostB >= costBlocked {
				t.Errorf("costs %v and %v to the ends of a usable way", ve.CostA, ve.CostB)
			}
		})
	}
}

func TestBikeAccessOnWalkingWays(t *testing.T) {
	for _, name := range []string{"mtb", "gravel", "trekking", "road"} {
		cost := costsOf(t, ProfileConfig{Profile: name})
		for _, hw := range []string{"footway", "bridleway", "pedestrian"} {
			for _, tc := range []struct {
				way           graph.RawTags
				push, blocked bool
			}{
				{graph.RawTags{}, true, false},
				{graph.RawTags{Access: "yes"}, true, false},
				{graph.RawTags{Access: "no", Foot: "yes"}, true, false},
				{graph.RawTags{Access: "no", Foot: "yes", MtbScale: "0"}, true, false},
				{graph.RawTags{MtbScale: "0"}, name != "mtb", false},
				{graph.RawTags{MtbScale: "0", Bicycle: "use_sidepath"}, name != "mtb", false},
				{graph.RawTags{MtbScale: "0", Bicycle: "no"}, true, false},
				{graph.RawTags{MtbScale: "0", Bicycle: "private"}, false, true},
				{graph.RawTags{MtbScale: "0", Access: "private", Foot: "yes"}, false, true},
				{graph.RawTags{Foot: "no"}, false, true},
				{graph.RawTags{Foot: "private"}, false, true},
				{graph.RawTags{Bicycle: "permissive"}, false, false},
				{graph.RawTags{Bicycle: "yes", Foot: "no"}, false, false},
				{graph.RawTags{Bicycle: "designated"}, false, false},
				{graph.RawTags{Bicycle: "customers"}, false, false},
				{graph.RawTags{Bicycle: "destination"}, false, false},
			} {
				tc.way.Highway, tc.way.Surface = hw, "asphalt"
				tags := graph.EncodeOSMTags(&tc.way)
				for _, dir := range []uint64{tags, graph.OppositeDirection(tags)} {
					got := cost(dir, 0)
					if got.Blocked() != tc.blocked || !tc.blocked && (got.CostMin() >= 1+pushingBikePenalty) != tc.push {
						t.Errorf("%s %+v: got %+v, want push=%v blocked=%v", name, tc.way, got, tc.push, tc.blocked)
					}
				}
			}
		}
	}
}

func TestWayAccessFootReleaseForPushing(t *testing.T) {
	for _, profile := range []string{"mtb", "gravel", "trekking", "road"} {
		cost := costsOf(t, ProfileConfig{Profile: profile})
		for _, hw := range []string{"motorway", "trunk", "primary", "residential", "track", "path", "footway", "cycleway", "bridleway", "pedestrian", "steps", "via_ferrata"} {
			way := graph.RawTags{Highway: hw, Surface: "asphalt", Access: "no", Foot: "yes", MtbScale: "0"}
			implicit := cost(graph.EncodeOSMTags(&way), 0)
			way.Bicycle = "no"
			explicit := cost(graph.EncodeOSMTags(&way), 0)
			if implicit != explicit {
				t.Errorf("%s %s: missing bicycle tag %+v, explicit prohibition %+v", profile, hw, implicit, explicit)
			}
			way.Access, way.Bicycle = "private", ""
			if !cost(graph.EncodeOSMTags(&way), 0).Blocked() {
				t.Errorf("%s %s: opened private way", profile, hw)
			}
		}
	}
}

func TestWayAccessPushingToDestination(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "trekking"})
	for _, way := range []graph.RawTags{{Highway: "footway"}, {Highway: "path", Bicycle: "no"}} {
		ordinary := cost(graph.EncodeOSMTags(&way), 0)
		way.Access = "destination"
		got := cost(graph.EncodeOSMTags(&way), 0)
		if ordinary.Blocked() || got.Flat != ordinary.Flat+toDestinationPenalty {
			t.Errorf("%s: ordinary %v, destination %v", way.Highway, ordinary.Flat, got.Flat)
		}
	}
}
