package handler

import (
	"net/http"
	"slices"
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

// The start lies in the middle of a way, and the way out begins at its nearer
// end. The way back to the start only uses a part of that way. The turns are its
// other end, the junction after that one and the one on the opposite side.
func TestSuggestRoundTripVariant_ThereAndBackIsNoLoop(t *testing.T) {
	router := newTestRoutingHandler(t).Router
	cfg, err := routing.BuildCostConfig(routing.ProfileConfig{Profile: "hiking"})
	if err != nil {
		t.Fatal(err)
	}
	start := routing.LatLon{Lat: 48.975, Lon: 12.10}
	nodes, rs, _, err := router.FindReachableWithCoords(t.Context(), start.Lat, start.Lon, cfg, 1e6)
	if err != nil {
		t.Fatal(err)
	}
	for _, turnLat := range []float64{48.981, 48.99, 48.954} {
		i := slices.IndexFunc(nodes, func(n routing.ReachableNode) bool {
			return metersBetween([]float64{n.Lon, n.Lat}, []float64{start.Lon, turnLat}) < 1
		})
		if i < 0 {
			t.Fatalf("turn at %v not reachable", turnLat)
		}
		loop, err := suggestRoundTripVariant(t.Context(), router, rs, start.Lat, start.Lon, &nodes[i], 0, cfg,
			DefaultRoundTripOptions(), routing.ProfileBaselineAvgFlat("hiking"))
		if err != nil {
			t.Fatal(err)
		}
		if loop.OverlapPct != 1 || loop.LoopQuality == LoopQualityLoop || loop.AvgFlatLeg2 == 0 {
			t.Errorf("turn at %v: %s, overlap %.2f, quality of the way back %.2f",
				turnLat, loop.LoopQuality, loop.OverlapPct, loop.AvgFlatLeg2)
		}
	}
}

// The rating describes the way back that is taken: where the natural one is the
// way out, another one may be used instead.
func TestSuggestRoundTripVariant_RatesTheWayBackThatIsTaken(t *testing.T) {
	router := newTestRoutingHandlerWithOwnWays(t).Router
	cfg, err := routing.BuildCostConfig(routing.ProfileConfig{Profile: "hiking"})
	if err != nil {
		t.Fatal(err)
	}
	start := routing.LatLon{Lat: 48.975, Lon: 12.10}
	nodes, rs, _, err := router.FindReachableWithCoords(t.Context(), start.Lat, start.Lon, cfg, 1e6)
	if err != nil {
		t.Fatal(err)
	}
	loops := 0
	for i := range nodes {
		loop, err := suggestRoundTripVariant(t.Context(), router, rs, start.Lat, start.Lon, &nodes[i], 0, cfg,
			DefaultRoundTripOptions(), routing.ProfileBaselineAvgFlat("hiking"))
		if err != nil {
			t.Fatal(err)
		}
		_, out, err := routing.ReconstructAndBuildRoute(rs, nodes[i].StateSlabIDs[0], router.Reader())
		if err != nil {
			t.Fatal(err)
		}
		taken := routing.ComputeWayIDOverlap(routing.ExtractWayIDsFromEdges(out, router.Reader()),
			routing.ExtractWayIDsFromHandles(loop.Leg2.EdgeHandles, router.Reader()))
		if loop.OverlapPct != taken {
			t.Errorf("turn %d: overlap %.2f, the way back that is taken shares %.2f", i, loop.OverlapPct, taken)
		}
		if loop.LoopQuality == LoopQualityLoop {
			loops++
		}
	}
	if loops == 0 {
		t.Error("no turn has a loop")
	}
}

// Only a line that returns on its way out leads back the same way. In the plain
// test network the search has no reason to look for another way back.
func TestSuggestRoutesForUser_SameWayBack(t *testing.T) {
	for name, tc := range map[string]struct {
		setup *testRoutingSetup
		start [2]float64
		loop  bool
	}{
		"plain":    {newTestRoutingHandler(t), [2]float64{12.10, 48.975}, false},
		"own ways": {newTestRoutingHandlerWithOwnWays(t), [2]float64{12.10, 48.975}, true},
		// The place of the start lies on the way, 0.3 m and 1.5 m beside a node.
		"beside a node":           {newTestRoutingHandler(t), [2]float64{12.10, 48.9720027}, false},
		"further beside the node": {newTestRoutingHandler(t), [2]float64{12.10, 48.9720135}, false},
		// All ways have the same number, so every loop overlaps completely.
		"one way number": {newTestRoutingHandler(t), [2]float64{12.1123, 48.955}, true},
	} {
		resp, err := tc.setup.Handler.SuggestRoutesForUser(t.Context(), "", RouteSuggestionRequest{Start: tc.start, RoundTrip: true, TargetDistanceM: 12000, Profile: "hiking"})
		if err != nil || len(resp.Suggestions) == 0 {
			t.Fatalf("%s: %d suggestions, %v", name, len(resp.Suggestions), err)
		}
		loop := false
		for _, got := range resp.Suggestions {
			loop = loop || !got.SameWayBack
			if got.SameWayBack && (got.LoopQuality == string(LoopQualityLoop) || got.OverlapPct != 1) {
				t.Errorf("%s: same way back with %s, overlap %.2f", name, got.LoopQuality, got.OverlapPct)
			}
		}
		if loop != tc.loop {
			t.Errorf("%s: another way back = %t, want %t", name, loop, tc.loop)
		}
	}
}
