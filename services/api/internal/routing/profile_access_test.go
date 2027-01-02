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
