package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionMetadataSourceSelection(t *testing.T) {
	first := &model.Activity{ID: "first", HasGPS: true}
	second := &model.Activity{ID: "second", DistanceM: new(0.0)}
	activities := map[string]*model.Activity{first.ID: first, second.ID: second}

	// A recorded zero and a GPS flag each contribute one point. Request
	// order breaks ties even when it differs from the map's iteration order.
	for _, order := range [][]string{{first.ID, second.ID}, {second.ID, first.ID}} {
		if got := pickRichestSource(activities, order); got != activities[order[0]] {
			t.Fatalf("order %v selected %+v, want the first recording", order, got)
		}
	}
	second.AvgPowerW = new(0.0)
	if got := pickRichestSource(activities, []string{first.ID, second.ID}); got != second {
		t.Fatalf("selected %+v, want the more complete second recording", got)
	}
}
