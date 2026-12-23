package workshop

import (
	"slices"
	"testing"
	"time"
)

// Parts inside a wheel take their side of the gear's shared layout, also
// where the gear records no layout. That only names them: a part mounted
// directly at the same place keeps standing.
func TestNestedPositionsWithoutRecordedLayout(t *testing.T) {
	at := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	bike := Target{GearTarget, "bike"}
	history := []Operation{mergeTestOp(t, 1, "bike", at, "create", bike, mergeTestIdentity(bike, "bike.road"))}
	add := func(part, typeKey string) {
		target := Target{PartTarget, part}
		history = append(history, mergeTestOp(t, int64(len(history)+1), part, at, "create", target, mergeTestIdentity(target, typeKey)))
	}
	move := func(id string, when time.Time, moves ...Move) {
		history = append(history, mergeTestOp(t, int64(len(history)+1), id, when, "move", Target{PartTarget, moves[0].PartID}, Effects{Moves: moves}))
	}
	add("a", "bike.wheel")
	add("b", "bike.wheel")
	add("rotor-a", "bike.rotor")
	add("rotor-b", "bike.rotor")
	add("direct", "bike.rotor")
	move("mount", at,
		Move{PartID: "a", GearID: "bike", Slot: "wheel_front"}, Move{PartID: "b", GearID: "bike", Slot: "wheel_rear"},
		Move{PartID: "rotor-a", ParentID: "a", Slot: "rotor"}, Move{PartID: "rotor-b", ParentID: "b", Slot: "rotor"},
		Move{PartID: "direct", GearID: "bike", Slot: "rotor_front"})
	swapped := at.AddDate(0, 0, 10)
	move("swap", swapped, Move{PartID: "a", GearID: "bike", Slot: "wheel_rear"}, Move{PartID: "b", GearID: "bike", Slot: "wheel_front"})

	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	if p.Definitions[bike].Template != nil {
		t.Fatal("the gear records a layout")
	}
	positions := func(part string) (out []string) {
		for _, s := range p.Timeline.Effective {
			if s.PartID == part {
				out = append(out, s.Position)
			}
		}
		return out
	}
	for part, want := range map[string][]string{
		"rotor-a": {"rotor_front", "rotor_rear"}, "rotor-b": {"rotor_rear", "rotor_front"}, "direct": {"rotor_front"},
	} {
		if got := positions(part); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", part, got, want)
		}
	}
	for _, c := range p.Changes {
		for _, m := range c.Moves {
			if len(m.Positions) > 0 {
				t.Errorf("derived name recorded as a claimed position: %+v", m)
			}
		}
	}
}
