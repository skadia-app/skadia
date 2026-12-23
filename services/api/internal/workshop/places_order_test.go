package workshop

import (
	"fmt"
	"maps"
	"testing"
	"time"
)

func ridesOn(gears []string, start time.Time, days int) (out []Assignment) {
	for n := range days {
		for _, id := range gears {
			ride := fmt.Sprint(id, n)
			out = append(out, Assignment{AssignmentID: ride, ActivityID: ride, GearID: id, RoleKey: "primary", StartedAt: start.AddDate(0, 0, n).Add(30 * time.Minute), DistanceM: new(10000.0)})
		}
	}
	return out
}

// Two assemblies that each take the place of the other with a part they just
// got both leave.
func TestAssembliesThatReplaceEachOtherBothLeave(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	history := []Change{{ID: "start", At: at, Moves: []Move{{PartID: "left", GearID: "gear", Slot: "l", Exclusive: true}, {PartID: "right", GearID: "gear", Slot: "r", Exclusive: true}}}}
	got, err := insertAndBuild(history, Change{ID: "parts", At: at.Add(time.Hour), Moves: []Move{
		{PartID: "a", ParentID: "left", Slot: "in", Exclusive: true, Positions: map[string]string{"l": "r"}},
		{PartID: "b", ParentID: "right", Slot: "in", Exclusive: true, Positions: map[string]string{"r": "l"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := BuildTimeline(got)
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]bool{}
	for _, s := range timeline.Direct {
		open[s.PartID] = s.End.IsZero()
	}
	if want := map[string]bool{"left": false, "right": false, "a": true, "b": true}; !maps.Equal(open, want) {
		t.Errorf("%v, want %v", open, want)
	}
}
