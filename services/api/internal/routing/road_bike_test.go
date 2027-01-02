package routing

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestRoadBikePavedWays(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	price := func(hw, surface string) EdgeCostFactors {
		return cost(graph.EncodeOSMTags(&graph.RawTags{Highway: hw, Surface: surface, Bicycle: "designated"}), 0)
	}
	quiet := price("residential", "asphalt").Flat
	for _, hw := range []string{"path", "footway", "cycleway", "bridleway"} {
		if got := price(hw, "asphalt"); got.Blocked() || got.Flat < quiet || got.Flat > 2 {
			t.Errorf("%s on asphalt: %+v, want a usable way with no cycleway discount", hw, got)
		}
		if unknown := price(hw, ""); unknown.Blocked() || unknown.Flat <= price(hw, "asphalt").Flat {
			t.Errorf("%s with no surface: %+v", hw, unknown)
		}
		for alias, material := range map[string]string{"chipseal": "asphalt", "brick": "paving_stones", "concrete_lanes": "concrete", "concrete_plates": "concrete", "metal_grid": "metal"} {
			if got, want := price(hw, alias), price(hw, material); got.Blocked() || got != want {
				t.Errorf("%s on %s: %+v, want %+v", hw, alias, got, want)
			}
		}
	}
}

func TestRoadBikeTrackGrades(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	for _, surface := range []string{"", "asphalt", "gravel"} {
		var previous float32
		for _, grade := range []string{"grade2", "grade3", "grade4", "grade5"} {
			got := cost(graph.EncodeOSMTags(&graph.RawTags{Highway: "track", Surface: surface, Tracktype: grade}), 0)
			if got.Blocked() || grade != "grade2" && (got.Flat < 10 || got.Flat <= previous) {
				t.Errorf("%s %q: %+v after %v", grade, surface, got, previous)
			}
			previous = got.Flat
		}
	}
}

func TestRoadBikeTrafficDetour(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	quiet := cost(encodeTags("residential", "asphalt"), 0).Flat
	busy := graph.EncodeEnrichmentTags(&graph.RawEnrichment{TrafficClass: 4})
	for hw, minDetour := range map[string]float32{"primary": 1.5, "secondary": 1.25} {
		got := cost(encodeTags(hw, "asphalt"), busy)
		if got.Blocked() || got.Flat < quiet*minDetour {
			t.Errorf("%s: %v vs %v on a quiet road", hw, got.Flat, quiet)
		}
	}
}

// A point in either tile must pay for the same part of the walking way.
// Loop comparisons use raw prices and must include the same pushing cost.
func TestRoadBikePushingAcrossTileBorder(t *testing.T) {
	tags := encodeTags("footway", "asphalt")
	g := makeWays([][2]float64{{1.999, 1.5}, {2.001, 1.5}}, []testWay{{from: 0, to: 1}})
	for i := range g.EdgeTags1 {
		g.EdgeTags1[i] = tags
	}
	r := newTestRouterWithTileGraphs(t, map[uint32]*graph.Graph{
		graph.TileIDFromCoord(1.5, 1.5): g,
		graph.TileIDFromCoord(2.5, 1.5): g,
	})
	cfg, err := BuildCostConfig(ProfileConfig{Profile: "road", FootwayCost: new(float32(3))})
	if err != nil {
		t.Fatal(err)
	}
	for _, sign := range []float64{-1, 1} {
		points := []LatLon{{Lat: 2 - sign*.0002, Lon: 1.5}, {Lat: 2 + sign*.0001, Lon: 1.5}, {Lat: 2 + sign*.0003, Lon: 1.5}}
		route, err := r.RouteVia(t.Context(), points, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if route.DistanceM < 55 || route.DistSum < 55 {
			t.Fatalf("missing partial way: %v / %v", route.DistanceM, route.DistSum)
		}
		const price = 3 + pushingBikePenalty
		assertInDelta(t, float64(price)*route.DistanceM, float64(route.Cost), 1, "pushing across the border")
		assertInDelta(t, float64(price), float64(route.QualitySum/route.DistSum), .01, "cost in loop comparisons")
	}
}

func TestRoadBikeSurfaceAcrossWays(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	quiet := cost(encodeTags("residential", "asphalt"), 0)
	for _, surface := range []string{"asphalt", "concrete", "gravel", "compacted", "dirt", "rock", "stone", "woodchips", "clay"} {
		want := cost(encodeTags("path", surface), 0)
		for _, kind := range []string{"path", "footway", "cycleway", "bridleway", "track"} {
			way := graph.RawTags{Highway: kind, Surface: surface, Bicycle: "yes"}
			got := cost(graph.EncodeOSMTags(&way), 0)
			if got.Blocked() || got != want {
				t.Errorf("%s on %q: %+v, want %+v", kind, surface, got, want)
			}
		}
		switch surface {
		case "dirt", "rock", "stone", "woodchips", "clay":
			if want.Flat != quiet.Flat+pushingBikePenalty {
				t.Errorf("%s: want one pushing charge, got %+v", surface, want)
			}
		}
	}
	for _, grade := range []string{"", "grade1", "grade2"} {
		if got := cost(graph.EncodeOSMTags(&graph.RawTags{Highway: "track", Tracktype: grade, Surface: "asphalt"}), 0); got != quiet {
			t.Errorf("paved track %q: %+v", grade, got)
		}
	}
}

func TestRoadBikePushingOnDirt(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	for _, way := range []graph.RawTags{
		{Foot: "no"}, {Foot: "private"}, {Bicycle: "private", Foot: "yes"}, {Access: "private", Foot: "yes"},
		{MtbScale: "1"}, {SacScale: "mountain_hiking"}, {Smoothness: "impassable"},
	} {
		way.Highway, way.Surface = "path", "dirt"
		if !cost(graph.EncodeOSMTags(&way), 0).Blocked() {
			t.Errorf("pushing bypassed a restriction: %+v", way)
		}
	}
	if !cost(encodeTags("primary", "dirt"), 0).Blocked() {
		t.Error("pushing on a main road without a sidewalk")
	}
	for _, bike := range []string{"yes", "no", "destination"} {
		way := graph.RawTags{Highway: "path", Surface: "dirt", Bicycle: bike, Foot: "yes", MtbScale: "0", SacScale: "hiking"}
		want := float32(1.3) + pushingBikePenalty
		if bike == "destination" {
			want += toDestinationPenalty
		}
		if got := cost(graph.EncodeOSMTags(&way), 0); got.Flat != want {
			t.Errorf("%s: %+v", bike, got)
		}
	}
}

func TestRoadBikeUnknownSurface(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "road"})
	for _, tc := range []struct {
		kind, grade string
		extra       float32
	}{
		{"cycleway", "", 1}, {"track", "grade1", 1}, {"track", "", 9}, {"track", "grade2", 9}, {"track", "grade5", 9},
		{"footway", "", 9}, {"bridleway", "", 9}, {"path", "", 9},
	} {
		way := graph.RawTags{Highway: tc.kind, Tracktype: tc.grade, Bicycle: "yes"}
		unknown := cost(graph.EncodeOSMTags(&way), 0)
		way.Smoothness = "excellent"
		excellent := cost(graph.EncodeOSMTags(&way), 0)
		way.Surface = "asphalt"
		paved := cost(graph.EncodeOSMTags(&way), 0)
		if unknown.Blocked() || unknown.Flat != paved.Flat+tc.extra || excellent != paved {
			t.Errorf("%s %s: unknown %v, excellent %v, paved %v", tc.kind, tc.grade, unknown.Flat, excellent.Flat, paved.Flat)
		}
	}
}

func TestRoadBikeSurfaceCostNeverExceedsPushing(t *testing.T) {
	for _, p := range []ProfileConfig{{Profile: "road"}, {Profile: "road", TrackCost: new(float32(50)), PedestrianCost: new(float32(30)), CyclerouteBoost: new(float32(1))}} {
		cost := costsOf(t, p)
		for _, grade := range []string{"", "grade1", "grade2", "grade3", "grade4", "grade5", "pedestrian"} {
			way := graph.RawTags{Highway: "track", Tracktype: grade, Bicycle: "yes", Foot: "yes"}
			if grade == "pedestrian" {
				way.Highway, way.Tracktype = "pedestrian", ""
			}
			for _, env := range []uint64{0, graph.EncodeEnrichmentTags(&graph.RawEnrichment{IsCycleroute: true})} {
				way.Surface = "earth"
				push := cost(graph.EncodeOSMTags(&way), env)
				for _, surface := range []string{"gravel", "fine_gravel", "compacted", "cobblestone"} {
					way.Surface = surface
					if got := cost(graph.EncodeOSMTags(&way), env); push.Blocked() || got.Flat > push.Flat || got.Flat < 1 {
						t.Errorf("%s %s: riding %v, pushing %v", grade, surface, got.Flat, push.Flat)
					}
				}
			}
		}
	}
}
