package main

import (
	"testing"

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
