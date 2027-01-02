package routing

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Access and difficulty must be checked before charging for carrying.
// Carrying replaces pushing even where cycling is forbidden.
func TestStepsRespectAccessBeforeCarrying(t *testing.T) {
	for _, name := range ValidProfileNames {
		for _, allow := range []bool{false, true} {
			cost := costsOf(t, ProfileConfig{
				Profile: name, AllowSteps: &allow, MaxSacScale: new(1),
				CyclerouteBoost: new(float32(1)), HikerouteBoost: new(float32(1)),
				ForestBonus: new(float32(1)), ProtectedBonus: new(float32(1)),
			})
			for _, tc := range []struct {
				name     string
				tags     graph.RawTags
				bikeCost float32
			}{
				{"private", graph.RawTags{Access: "private"}, costBlocked},
				{"closed to all", graph.RawTags{Bicycle: "no", Foot: "no"}, costBlocked},
				{"too difficult", graph.RawTags{SacScale: "mountain_hiking"}, costBlocked},
				{"open", graph.RawTags{}, carryBikeCost},
				{"destination", graph.RawTags{Access: "destination"}, carryBikeCost + toDestinationPenalty},
				{"walking only", graph.RawTags{Bicycle: "no", Foot: "yes"}, carryBikeCost},
			} {
				tags := tc.tags
				tags.Highway = "steps"
				for _, surroundings := range []graph.RawEnrichment{{}, {ForestPct: 100, ProtectedArea: 3, IsCycleroute: true, IsHikeroute: true}} {
					got := cost(graph.EncodeOSMTags(&tags), graph.EncodeEdgeTags2(&tags, &surroundings))
					if got.Blocked() != (tc.bikeCost == costBlocked || !allow) {
						t.Errorf("%s %s allow=%t: %+v", name, tc.name, allow, got)
					}
					if !got.Blocked() && name != "hiking" && got != (EdgeCostFactors{Flat: tc.bikeCost}) {
						t.Errorf("%s %s: %+v, want exactly one carrying charge", name, tc.name, got)
					}
				}
			}
		}
	}
}

// Compare riding and pushing on the same way. The surcharge must survive every preference.
func TestAccessWithLandscapeAndSurfacePreferences(t *testing.T) {
	for _, name := range ValidProfileNames {
		for _, choice := range []string{"paved", "forest_roads", "trails"} {
			p := ProfileConfig{Profile: name, AllowSteps: new(true), SurfaceTendency: choice, WetWeather: new(true),
				ForestBonus: new(float32(1)), ProtectedBonus: new(float32(1)),
				CyclerouteBoost: new(float32(1)), HikerouteBoost: new(float32(1))}
			cost := costsOf(t, p)
			for _, environment := range []graph.RawEnrichment{{}, {ForestPct: 100, ProtectedArea: 3, IsCycleroute: true, IsHikeroute: true}} {
				price := func(hw, sf, bike, foot string) EdgeCostFactors {
					tags := graph.RawTags{Highway: hw, Surface: sf, Bicycle: bike, Foot: foot}
					return cost(graph.EncodeOSMTags(&tags), graph.EncodeEdgeTags2(&tags, &environment))
				}
				for _, hw := range []string{"steps", "track", "cycleway"} {
					if got := price(hw, "asphalt", "no", "no"); !got.Blocked() {
						t.Errorf("%s %s: %s opened at %+v", name, choice, hw, got)
					}
				}
				if name == "hiking" {
					continue
				}
				if got := price("steps", "asphalt", "no", "yes"); got != (EdgeCostFactors{Flat: carryBikeCost}) {
					t.Errorf("%s %s: carrying price %+v", name, choice, got)
				}
				for _, sf := range []string{"asphalt", "gravel", "mud", ""} {
					ride := price("track", sf, "yes", "yes")
					push := price("track", sf, "no", "yes")
					if name == "road" && sf == "mud" {
						// This surface already requires pushing even with bicycle access.
						if ride.Blocked() || ride != push || ride.Flat < 1+pushingBikePenalty {
							t.Errorf("%s on mud: %+v vs %+v", choice, ride, push)
						}
						continue
					}
					if ride.Blocked() || push.Blocked() || push.Flat != ride.Flat+pushingBikePenalty || push.CostMin() != ride.CostMin()+pushingBikePenalty {
						t.Errorf("%s %s on %q: riding %+v, pushing %+v", name, choice, sf, ride, push)
					}
				}
			}
		}
	}
}

// The first and last part of a way must use the same enrichment as a
// complete edge, both from and towards the point on the way.
func TestPartialWayUsesWholeEdgePrice(t *testing.T) {
	tags := graph.RawTags{Highway: "track", Surface: "gravel"}
	tags1 := graph.EncodeOSMTags(&tags)
	tags2 := graph.EncodeEdgeTags2(&tags, &graph.RawEnrichment{NoiseScore: 80, TrafficClass: 5})
	g := makeTestGraph([][3]float64{{1, 1, 0}, {1, 1.002, 0}}, [][4]int{{0, 1, 22200, 0}, {1, 0, 22200, 0}})
	for i := range g.EdgeTags1 {
		g.EdgeTags1[i], g.EdgeTags2[i] = tags1, tags2
	}
	cfg, err := BuildCostConfig(ProfileConfig{Profile: "trekking", SurfaceTendency: "paved", NoisePenalty: new(float32(1)), TrafficPenalty: new(float32(1))})
	if err != nil {
		t.Fatal(err)
	}
	ve, err := newTestRouter(g).snapToEdge(1, 1.0005, cfg)
	if err != nil {
		t.Fatal(err)
	}
	price := cfg.EdgeCost(tags1, tags2).Flat
	if price == cfg.EdgeCost(tags1, 0).Flat {
		t.Fatal("missing enrichment has no effect on the fixture")
	}
	check := func(end uint64, to, from float32) {
		t.Helper()
		length := float32(ve.distanceToEndM(end))
		if length <= 0 || to != length*price || from != length*price {
			t.Errorf("length %v m: costs to/from the point %v/%v, want %v per metre", length, to, from, price)
		}
	}
	check(ve.GlobalA, ve.CostA, ve.StateA.BestCost)
	check(ve.GlobalB, ve.CostB, ve.StateB.BestCost)
}
