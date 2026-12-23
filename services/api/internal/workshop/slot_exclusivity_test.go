package workshop

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// Without a layout nothing declares a position as multiple, so a named
// position holds one part at a time. Parts
// without a position may still share their parent.
func TestAssemblyNamedSlotWithoutLayoutIsExclusive(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	at := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	first := AssemblyChange{ID: "first", At: at, Moves: []Move{{PartID: "chainA", GearID: "bike", Slot: "chain"}},
		Definitions: []AssemblyDefinition{
			{Target: Target{GearTarget, "bike"}, TypeKey: "bike"},
			{Target: Target{PartTarget, "chainA"}, TypeKey: "bike.chain"},
			{Target: Target{PartTarget, "chainB"}, TypeKey: "bike.chain"},
		}}
	second := AssemblyChange{ID: "second", At: at.Add(time.Hour), Moves: []Move{{PartID: "chainB", GearID: "bike", Slot: "chain"}}}
	alone := []Span{{PartID: "chainA", GearID: "bike", Position: "chain", Start: at, End: second.At}, {PartID: "chainB", GearID: "bike", Position: "chain", Start: second.At}}
	if h, err := replayChanges(r, []AssemblyChange{first, second}); err != nil || !slices.Equal(h.Timeline.Effective, alone) {
		t.Fatalf("two chains in one named slot: %+v, %v", h.Timeline.Effective, err)
	}
	// One entry cannot bring both.
	both := first
	both.Moves = slices.Concat(first.Moves, second.Moves)
	if h, err := replayChanges(r, []AssemblyChange{both}); err == nil {
		t.Fatalf("one entry filled the slot twice: %+v", h.Timeline.Effective)
	}
	loose := AssemblyChange{ID: "loose", At: at.Add(time.Hour), Moves: []Move{{PartID: "chainB", GearID: "bike"}}}
	unslotted := first
	unslotted.Moves = []Move{{PartID: "chainA", GearID: "bike"}}
	h, err := replayChanges(r, []AssemblyChange{unslotted, loose})
	if err != nil || len(h.Timeline.Effective) != 2 {
		t.Fatalf("unslotted parts = %+v, %v", h.Timeline.Effective, err)
	}
}
