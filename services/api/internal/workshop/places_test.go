package workshop

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// insertAndBuild adds one more change to a history.
func insertAndBuild(history []Change, addition Change) ([]Change, error) {
	var steps []AssemblyChange
	for _, c := range append(slices.Clone(history), addition) {
		steps = append(steps, AssemblyChange{Change: c})
	}
	h, err := replayChanges(catalog.Registry{}, steps)
	return h.Changes, err
}

func TestInsertChangeKeepsChildWhenParentMovesAway(t *testing.T) {
	start := time.Unix(1, 0).UTC()
	mid, end := start.Add(time.Hour), start.Add(2*time.Hour)
	history := []Change{
		{ID: "start", At: start, Moves: []Move{{PartID: "wheel", GearID: "bike", Slot: "front"}}},
		{ID: "rotate", At: end, Moves: []Move{
			{PartID: "wheel", GearID: "bike", Slot: "rear"},
			{PartID: "replacement", GearID: "bike", Slot: "front-tire", Exclusive: true},
		}},
	}
	got, err := insertAndBuild(history, Change{ID: "add", At: mid, Moves: []Move{{
		PartID: "tire", ParentID: "wheel", Slot: "tire", Exclusive: true, Positions: map[string]string{"front": "front-tire", "rear": "rear-tire"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := BuildTimeline(got)
	if err != nil || !slices.Contains(timeline.Effective, Span{PartID: "tire", GearID: "bike", Position: "rear-tire", Start: end}) {
		t.Fatalf("child did not follow its parent: %+v, %v", timeline, err)
	}
}

func TestInsertChangeRejectsHistoricalCycles(t *testing.T) {
	start := time.Unix(1, 0).UTC()
	history := []Change{
		{ID: "occupied", At: start, Moves: []Move{{PartID: "a", GearID: "bike", Slot: "slot", Exclusive: true}}},
		{ID: "nested", At: start.Add(2 * time.Hour), Moves: []Move{{PartID: "a", ParentID: "b"}}},
		{ID: "end", At: start.Add(3 * time.Hour), Moves: []Move{{PartID: "a"}}},
	}
	for _, change := range []Change{
		{ID: "cycle", At: start.Add(time.Hour), Moves: []Move{{PartID: "b", ParentID: "a"}}},
		{ID: "nested", At: start.Add(time.Hour), Moves: []Move{{PartID: "a"}}},
		{ID: "duplicate", At: start, Moves: []Move{{PartID: "a"}}},
	} {
		if got, err := insertAndBuild(history, change); err == nil || got != nil {
			t.Fatalf("invalid insertion %s: %+v, %v", change.ID, got, err)
		}
	}
}
