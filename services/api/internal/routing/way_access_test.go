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
			if got := cost(encodeTags(highway, surface), tags2); !got.Blocked() {
				t.Errorf("%s with surface %s: cost = %v, want blocked", highway, surface, got.Flat)
			}
		}
	}
}
