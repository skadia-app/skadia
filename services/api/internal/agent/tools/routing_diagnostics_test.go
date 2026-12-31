package tools

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestAnalyzeRoutePointsShortRouteComputesDistances(t *testing.T) {
	result, err := executeAnalyzeRoutePoints(context.Background(), nil, "user-1", json.RawMessage(`{
		"points": [{"lat": 48.0, "lng": 11.0}, {"lat": 48.1, "lng": 11.1}],
		"intent": "distance_only"
	}`))
	if err != nil {
		t.Fatalf("executeAnalyzeRoutePoints: %v", err)
	}
	got := result.(map[string]any)
	if got["long_route_status"] != "ok" {
		t.Fatalf("long_route_status = %#v, want ok: %#v", got["long_route_status"], got)
	}
	if total := got["total_straight_line_m"].(float64); total < 13000 || total > 14000 {
		t.Fatalf("total_straight_line_m = %.1f, want about 13.4km", total)
	}
	legs := got["legs"].([]map[string]any)
	if len(legs) != 1 {
		t.Fatalf("legs = %#v, want one leg", legs)
	}
	for _, key := range []string{"direct_planning", "goal_planning"} {
		if got[key] != nil {
			t.Fatalf("%s = %v although only distances were asked for", key, got[key])
		}
	}
}

func TestLongRouteRequiresWaypointsAndIgnoresModelThresholdOverride(t *testing.T) {
	result, err := executeAnalyzeRoutePoints(context.Background(), nil, "user-1", json.RawMessage(`{
		"points": [{"lat": 48.0, "lng": 11.0}, {"lat": 50.0, "lng": 13.0}],
		"intent": "direct_route",
		"max_direct_leg_m": 10000000
	}`))
	if err != nil {
		t.Fatalf("executeAnalyzeRoutePoints: %v", err)
	}
	got := result.(map[string]any)
	if got["long_route_status"] != "requires_waypoints" {
		t.Fatalf("long_route_status = %#v, want requires_waypoints: %#v", got["long_route_status"], got)
	}
	if got["max_direct_leg_m"] != float64(defaultMaxDirectRouteLegM) {
		t.Fatalf("max_direct_leg_m = %#v, want default %.0f", got["max_direct_leg_m"], float64(defaultMaxDirectRouteLegM))
	}
	if count := got["suggested_intermediate_point_count"].(int); count < 2 {
		t.Fatalf("suggested_intermediate_point_count = %d, want at least 2", count)
	}
	if math.Round(got["max_leg_m"].(float64)/1000) < 260 {
		t.Fatalf("max_leg_m = %#v, want long synthetic route", got["max_leg_m"])
	}
}

func TestLongRouteWithEnoughViaPointsIsAccepted(t *testing.T) {
	result, err := executeAnalyzeRoutePoints(context.Background(), nil, "user-1", json.RawMessage(`{
		"points": [
			{"lat": 48.0, "lng": 11.0},
			{"lat": 48.5, "lng": 11.5},
			{"lat": 49.0, "lng": 12.0},
			{"lat": 49.5, "lng": 12.5},
			{"lat": 50.0, "lng": 13.0}
		],
		"intent": "direct_route"
	}`))
	if err != nil {
		t.Fatalf("executeAnalyzeRoutePoints: %v", err)
	}
	got := result.(map[string]any)
	if got["long_route_status"] != "ok" {
		t.Fatalf("long_route_status = %#v, want ok for split legs: %#v", got["long_route_status"], got)
	}
	if got["suggested_intermediate_point_count"].(int) != 0 {
		t.Fatalf("suggested_intermediate_point_count = %#v, want 0", got["suggested_intermediate_point_count"])
	}
}

// The own profiles belong to the planning area. Without the right to it only
// the profiles of the installation are looked up, and nothing is said about
// others.
func TestProfileDiagnosisFollowsThePlanningRight(t *testing.T) {
	deps := (&routeFileLog{}).deps(t)
	without := agent.DefaultAccessSettings()
	without.ReadScopes = slices.DeleteFunc(slices.Clone(without.ReadScopes), func(s agent.ReadScope) bool { return s == agent.ScopePlanning })
	ctx := agent.WithAccessRights(t.Context(), agent.NewAccessRights(without))
	for key, want := range map[string]string{"hiking-mountain": "ok", "Synthetic": "not_checked"} {
		got, err := diagnoseProfile(ctx, deps, "user", key)
		if err != nil || got.status["status"] != want || want != "ok" && (got.direct != nil || got.goal != nil) {
			t.Errorf("%s without the right: %+v, %v", key, got, err)
		}
	}
	got, err := diagnoseProfile(reading(t.Context()), deps, "user", "hiking-mountain")
	if err != nil || got.direct != nil || got.other != profileUseRoundTrip {
		t.Errorf("a direct profile: %+v, %v", got, err)
	}
}
