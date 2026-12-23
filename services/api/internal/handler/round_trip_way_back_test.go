package handler

import (
	"net/http"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

func suggestFrom(t *testing.T, body string) []RouteSuggestion {
	t.Helper()
	return suggestWith(t, newTestRoutingHandler(t), body)
}

func suggestWith(t *testing.T, setup *testRoutingSetup, body string) []RouteSuggestion {
	t.Helper()
	w := postSuggestRoutes(setup.Handler, body)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	suggestions := decodeRouteSuggestionResponse(t, w).Suggestions
	if len(suggestions) == 0 {
		t.Fatal("no suggestions")
	}
	return suggestions
}

func metersBetween(a, b []float64) float64 {
	return geo.DistanceHaversine(a[1], a[0], b[1], b[0])
}

// The junction at 12.10, 48.99 lies on the way next to the start's own way. A
// loop only to there and back is too short to be suggested.
func TestSuggestRoutes_NoLoopToTheNextJunction(t *testing.T) {
	const body = `{"start":[12.10,48.9723],"target_distance_m":7000,"profile":"hiking","target_ascent_m":20,"max_variants":5}`
	for _, s := range suggestFrom(t, body) {
		if metersBetween(s.ViaPoint[:], []float64{12.10, 48.99}) < 1 {
			t.Errorf("%s turns at the next junction: %s, %.0f m", s.VariantID, s.LoopQuality, s.DistanceM)
		}
	}
}
