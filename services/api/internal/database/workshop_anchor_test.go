package database

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopReferencedActivities(t *testing.T) {
	op := func(data string) workshop.Operation { return workshop.Operation{Data: json.RawMessage(data)} }
	v := WorkshopView{
		Operations: []workshop.Operation{op(`{"anchor":{"activityId":"a1","boundary":"start"}}`), op(`{}`), {}},
		Audit:      []workshop.Operation{op(`{"review":{"activityId":"a2","decision":"keep"}}`), op(`not json`)},
		Evidence:   []WorkshopEvidence{{ActivityID: "a3", FirstActivityID: "a4"}, {ActivityID: "a5"}},
	}
	got := workshopReferencedActivities(v)
	if want := []string{"a1", "a2", "a4"}; !slices.Equal(got, want) {
		t.Fatalf("referenced %v, want %v", got, want)
	}
}
