package workshop

import (
	"fmt"
	"reflect"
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

// A mounting recorded for an earlier time lasts until the next entry that
// names the part or puts another one there. That the former part was recorded
// to leave the place later on says nothing about it.
func TestInsertChangePreservesNextRecordedBoundary(t *testing.T) {
	first := time.Unix(1, 123).UTC()
	start, end, later := first.Add(time.Hour), first.Add(2*time.Hour), first.Add(3*time.Hour)
	mount := func(part string) Move {
		return Move{PartID: part, GearID: "gear", Slot: "front", Exclusive: true}
	}
	swap := Change{ID: "swap", At: start, Moves: []Move{{PartID: "old"}, mount("extra")}}
	for _, tc := range []struct {
		name  string
		moves []Move
		until time.Time
	}{
		{"vacated", []Move{{PartID: "old"}}, time.Time{}},
		{"replaced", []Move{{PartID: "old"}, mount("next")}, end},
		{"transferred", []Move{{PartID: "extra", GearID: "other"}}, end},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := []Change{
				{ID: "last", At: later, Moves: []Move{{PartID: "unrelated", GearID: "other"}}},
				{ID: "boundary", At: end, Moves: tc.moves},
				{ID: "first", At: first, Moves: []Move{mount("old")}},
			}
			got, err := insertAndBuild(history, swap)
			if err != nil {
				t.Fatal(err)
			}
			if history[0].ID != "last" || len(history[1].Moves) != len(tc.moves) || len(got) != 4 ||
				!reflect.DeepEqual(got[3], history[0]) || !reflect.DeepEqual(got[2].Moves[:len(tc.moves)], tc.moves) {
				t.Fatalf("changed recorded moves: %+v", got)
			}
			timeline, err := BuildTimeline(got)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(timeline.Effective, Span{PartID: "extra", GearID: "gear", Position: "front", Start: start, End: tc.until}) {
				t.Fatalf("unexpected bounds: %+v", timeline)
			}
		})
	}
}

// Whether the wheel or the tire on its place comes later, the tire inside the
// wheel yields to the other one, and the wheel stays.
func TestInsertChangeBoundsProjectedSlotsInBothDirections(t *testing.T) {
	first := time.Unix(1, 0).UTC()
	at := first.Add(time.Hour)
	child := Move{PartID: "child", ParentID: "wheel", Slot: "tire", Exclusive: true, Positions: map[string]string{"front": "front-tire"}}
	wheel := Move{PartID: "wheel", GearID: "bike", Slot: "front", Exclusive: true}
	tire := Move{PartID: "direct", GearID: "bike", Slot: "front-tire", Exclusive: true}
	for _, tc := range []struct {
		name             string
		add, later, ends Move
	}{
		{"direct claimant", wheel, tire, child},
		{"projected claimant", tire, wheel, tire},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := []Change{
				{ID: "start", At: first, Moves: []Move{child}},
				{ID: "later", At: at, Order: 3, Moves: []Move{tc.later}},
			}
			got, err := insertAndBuild(history, Change{ID: "earlier", At: at, Order: 2, Moves: []Move{tc.add}})
			if err != nil {
				t.Fatal(err)
			}
			timeline, err := BuildTimeline(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range timeline.Direct {
				if ends := s.PartID == tc.ends.PartID; ends != !s.End.IsZero() || ends && (!s.End.Equal(at) || s.EndOrder != 3) {
					t.Fatalf("unexpected ordered mount: %+v", timeline)
				}
			}
			got[0].Moves[0].Positions["front"] = "different"
			if child.Positions["front"] != "front-tire" {
				t.Fatal("returned projection aliases history")
			}
		})
	}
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

func TestInsertChangePreservesNewAssemblyOnDisplacement(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	start, later := at.Add(time.Hour), at.Add(2*time.Hour)
	wheel := func(id string) Move { return Move{PartID: id, GearID: "bike", Slot: "wheel", Exclusive: true} }
	tire := func(id string) Move {
		return Move{PartID: id + "-tire", ParentID: id, Slot: "tire", Exclusive: true, Positions: map[string]string{"wheel": "front-tire"}}
	}
	history := []Change{{ID: "later", At: later, Moves: []Move{wheel("second"), tire("second")}}}
	got, err := insertAndBuild(history, Change{ID: "start", At: start, Moves: []Move{tire("first"), wheel("first")}})
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := BuildTimeline(got)
	if err != nil || !slices.Contains(timeline.Direct, DirectSpan{PartID: "first-tire", ParentID: "first", Slot: "tire", Start: start}) {
		t.Fatalf("direct mount lost on displacement: %+v, %v", timeline, err)
	}
}

// workbench is an account with a bike, wheels, tires and chains.
type workbench struct {
	mountAccount
	start time.Time
}

func newWorkbench(t *testing.T) *workbench {
	t.Helper()
	b := &workbench{mountAccount{t: t}, time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)}
	for _, id := range []string{"bike", "dup"} {
		b.identity("create", b.start, Target{GearTarget, id}, "bike.road", "bike")
	}
	for typeKey, ids := range map[string][]string{"bike.wheel": {"w1", "w2"}, "bike.tire": {"a", "b", "d"}, "bike.chain": {"k1", "k2", "k3"}} {
		for _, id := range ids {
			b.identity("create", b.start, Target{PartTarget, id}, typeKey, "")
		}
	}
	return b
}

func (b *workbench) day(n int) time.Time { return b.start.AddDate(0, 0, n) }

// move records an entry, in place of another one if that is given.
func (b *workbench) move(supersedes string, day int, moves ...Move) string {
	b.t.Helper()
	b.add("move", b.day(day), Target{PartTarget, moves[0].PartID}, Effects{Moves: moves})
	op := &b.history[len(b.history)-1]
	op.Supersedes = supersedes
	return op.ID
}

// mounts lists where the parts were, by day.
func (b *workbench) mounts(p Projection) (out []string) {
	for _, s := range p.Timeline.Direct {
		span := fmt.Sprintf("%s@%s%s/%s %d-", s.PartID, s.GearID, s.ParentID, s.Slot, int(s.Start.Sub(b.start).Hours()/24))
		if !s.End.IsZero() {
			span += fmt.Sprint(int(s.End.Sub(b.start).Hours() / 24))
		}
		out = append(out, span)
	}
	return out
}

func off(part string) Move         { return Move{PartID: part} }
func chain(part string) Move       { return Move{PartID: part, GearID: "bike", Slot: "chain"} }
func tireOn(part, on string) Move  { return Move{PartID: part, ParentID: on, Slot: "tire"} }
func wheelOn(part, on string) Move { return Move{PartID: part, GearID: on, Slot: "wheel_front"} }
