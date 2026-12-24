package handler

import (
	"net/http"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/routing"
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

// The start lies in the middle of the way between 12.118 and 12.136. A loop can
// come back over that way alone, but not over parts of it and of the next one.
func TestRouteBack_OverTheWayOfTheStart(t *testing.T) {
	router := newTestRoutingHandler(t).Router
	cfg := &routing.CostConfig{EdgeCost: func(_, _ uint64) routing.EdgeCostFactors { return routing.EdgeCostFactors{Flat: 1} }}
	start := routing.LatLon{Lat: 48.972, Lon: 12.127}
	if route, err := routeBack(t.Context(), router, routing.LatLon{Lat: 48.972, Lon: 12.134}, start, cfg); err != nil || route.DistanceM < 400 {
		t.Errorf("way back within one way: %v", err)
	}
	if _, err := routeBack(t.Context(), router, routing.LatLon{Lat: 48.972, Lon: 12.112}, start, cfg); err == nil {
		t.Error("way back over parts of two ways must be rejected")
	}
}
