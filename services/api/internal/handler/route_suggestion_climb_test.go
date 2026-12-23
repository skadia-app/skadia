package handler

import (
	"math"
	"slices"
	"testing"
)

// The search compares the ascent of whole ways. The partial way at the end,
// which the ascent of a loop includes, must not change the selection.
func TestSuggestRoutes_PartialWaysDoNotChangeTheSelection(t *testing.T) {
	suggestions := suggestWith(t, newTestRoutingHandlerWithSlopes(t),
		`{"start":[12.123,48.99],"target_distance_m":7000,"target_ascent_m":100,"profile":"hiking"}`)
	want := [][]float64{{12.154, 48.972}, {12.082, 48.981}, {12.136, 48.954}}
	if len(suggestions) != len(want) {
		t.Fatalf("%d suggestions, want %d", len(suggestions), len(want))
	}
	for _, s := range suggestions {
		if !slices.ContainsFunc(want, func(via []float64) bool { return metersBetween(s.ViaPoint[:], via) < 1 }) {
			t.Errorf("%s leads over %v, want one of %v", s.VariantID, s.ViaPoint, want)
		}
		if reached := math.Abs(s.AscentM-100) <= 20; s.AscentTargetAchieved != reached {
			t.Errorf("%s: target reached is %v at %.0f m of ascent", s.VariantID, s.AscentTargetAchieved, s.AscentM)
		}
		if s.ElevationProfile == nil {
			t.Fatalf("%s has no profile", s.VariantID)
		}
		profile := *s.ElevationProfile
		var ascentM float64
		for j := 1; j < len(profile); j++ {
			if from, to := profile[j-1].EleM, profile[j].EleM; from != nil && to != nil {
				ascentM += max(*to-*from, 0)
			}
		}
		if math.Abs(s.AscentM-ascentM) > 1 {
			t.Errorf("%s: ascent %.0f m, profile %.0f m", s.VariantID, s.AscentM, ascentM)
		}
	}
}
