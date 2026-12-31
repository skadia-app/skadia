package main

import (
	"reflect"
	"testing"

	agenttools "github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/sport"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// Whether a loop reaches the target distance refers to its length with the
// approach, so the assistant gets only that length.
func TestRouteGoalVariant_HasTheLengthWithTheApproach(t *testing.T) {
	variant := routeGoalVariant(handler.RouteSuggestion{DistanceM: 8000, TotalDistanceM: 9000, DistanceTargetAchieved: true})
	if variant["distance_m"] != 9000.0 || variant["distance_target_achieved"] != true {
		t.Errorf("unexpected lengths: %v", variant)
	}
}

// Whatever the assistant reports as applied has to reach the search.
func TestRouteGoalRequestPassesEveryField(t *testing.T) {
	req := agenttools.RouteGoalSuggestionRequest{
		StartLat: 48, StartLng: 11, TargetDistanceM: 12000, TargetAscentM: new(450.0), AscentTolerancePct: new(15.0),
		SportType: "cycling", SubType: new("mountain"), Profile: &database.RoutingProfile{ID: "synthetic"}, SurfaceTendency: "trails",
		MaxSacScale: new(2), MaxMtbScale: new(3), Modifiers: sport.ModifierFilters{IsElectric: new(true)}, MaxVariants: 4,
	}
	fields := reflect.ValueOf(req)
	for i := range fields.NumField() {
		if fields.Field(i).IsZero() {
			t.Fatalf("set %s in this test", fields.Type().Field(i).Name)
		}
	}
	want := handler.RouteSuggestionRequest{
		Start: [2]float64{11, 48}, RoundTrip: true, TargetDistanceM: 12000, TargetAscentM: new(450.0), AscentTolerancePct: new(15.0),
		SportType: "cycling", SubType: new("mountain"), StoredProfile: req.Profile, SurfaceTendency: "trails",
		MaxSacScale: new(2), MaxMtbScale: new(3), Modifiers: &sport.ModifierFilters{IsElectric: new(true)}, MaxVariants: new(4),
	}
	if got := routeGoalRequest(req); !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
}
