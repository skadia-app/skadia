package routing

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestBikeSmoothness(t *testing.T) {
	route := graph.EncodeEnrichmentTags(&graph.RawEnrichment{IsCycleroute: true})
	for _, surface := range []string{"asphalt", "gravel"} {
		var previous float32
		for _, bike := range []string{"mtb", "gravel", "trekking", "road"} {
			cost := costsOf(t, ProfileConfig{Profile: bike, CyclerouteBoost: new(float32(1))})
			factor := func(s string) EdgeCostFactors {
				return cost(encodeTagsFull(&graph.RawTags{Highway: "track", Surface: surface, Smoothness: s}), route)
			}
			good := factor("good")
			last := good.Flat
			for _, s := range []string{"bad", "very_bad", "horrible", "very_horrible"} {
				got := factor(s)
				if got.Blocked() || got.Flat <= last {
					t.Errorf("%s %s: %s = %v, want open and above %v", bike, surface, s, got.Flat, last)
				}
				last = got.Flat
			}
			if !factor("impassable").Blocked() {
				t.Errorf("%s %s: impassable was open", bike, surface)
			}
			if extra := factor("very_bad").Flat - good.Flat; extra <= previous {
				t.Errorf("%s %s: penalty %v, want above %v", bike, surface, extra, previous)
			} else {
				previous = extra
			}
		}
	}
	walk := costsOf(t, ProfileConfig{Profile: "hiking"})
	if walk(encodeTagsFull(&graph.RawTags{Highway: "path", Smoothness: "impassable"}), 0) != walk(encodeTags("path", ""), 0) {
		t.Error("cycling smoothness changed hiking costs")
	}
}

func TestBikeRouteBoostNeverRaisesCost(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "mtb", CyclerouteBoost: new(float32(1))})
	for _, hw := range []string{"path", "track", "primary"} {
		way := encodeTags(hw, "ground")
		enrichment := graph.RawEnrichment{NoiseScore: 90}
		plain := cost(way, graph.EncodeEnrichmentTags(&enrichment))
		enrichment.IsCycleroute = true
		marked := cost(way, graph.EncodeEnrichmentTags(&enrichment))
		if marked.Flat > plain.Flat || marked.Up > plain.Up || marked.Down > plain.Down {
			t.Errorf("%s: marked %+v costs more than unmarked %+v", hw, marked, plain)
		}
	}
}

func TestBikeTrafficDefaults(t *testing.T) {
	tags := encodeTags("tertiary", "asphalt")
	busy := graph.EncodeEnrichmentTags(&graph.RawEnrichment{TrafficClass: 6})
	for _, name := range []string{"mtb", "trekking", "gravel"} {
		cost := costsOf(t, ProfileConfig{Profile: name})
		if got, want := cost(tags, busy).Flat, cost(tags, 0).Flat+.5; got != want {
			t.Errorf("%s: busy road costs %v, want %v", name, got, want)
		}
	}
}
