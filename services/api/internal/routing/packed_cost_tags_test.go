package routing

import (
	"fmt"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestPackedScaleLimitsAndLabels(t *testing.T) {
	cfg := buildEdgeCostClosure(ProfileConfig{Profile: "hiking", MaxSacScale: new(6), MaxMtbScale: new(5)})
	sacNames := [...]string{"", "T1", "T2", "T3", "T4", "T5", "T6", ""}
	mtbNames := [...]string{"", "S0", "S1", "S2", "S3", "S4", "S5", ""}
	for sac := range uint64(8) {
		for mtb := range uint64(8) {
			tags := uint64(graph.HighwayPath) | sac<<14 | mtb<<17 | 1<<62
			blocked := cfg(tags, 0).Flat >= costBlocked
			if want := sac == 7 || mtb == 7; blocked != want {
				t.Errorf("scales (%d, %d): blocked=%v, want %v", sac, mtb, blocked, want)
			}
			seg := makeSegmentFromTags(2, 5, tags, 0)
			if seg.SacScale != sacNames[sac] || seg.MtbScale != mtbNames[mtb] || seg.FromIdx != 2 || seg.ToIdx != 5 {
				t.Errorf("scales (%d, %d): unexpected segment %+v", sac, mtb, seg)
			}
		}
	}
}

func TestPackedDirectionCosts(t *testing.T) {
	for _, profile := range []string{"hiking", "trekking"} {
		cfg := buildEdgeCostClosure(ProfileConfig{Profile: profile})
		plain := uint64(graph.HighwayResidential)
		for flags := range uint64(8) {
			t.Run(fmt.Sprintf("%s/%d", profile, flags), func(t *testing.T) {
				reverse, oneway, bicycle := flags&1 != 0, flags&2 != 0, flags&4 != 0
				tags := plain | 1<<62
				if reverse {
					tags |= 1 << 61
				}
				if oneway {
					tags |= 1 << 36
				}
				if bicycle {
					tags |= 1 << 37
				}
				want := cfg(plain, 0)
				if profile == "trekking" && reverse && oneway {
					if bicycle {
						want = EdgeCostFactors{Flat: costBlocked}
					} else {
						want.Flat += 4
					}
				}
				if got := cfg(tags, 0); got != want {
					t.Fatalf("cost = %+v, want %+v", got, want)
				}
			})
		}
	}
}
