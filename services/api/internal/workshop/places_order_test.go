package workshop

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// renamed gives all equipment, parts and entries other IDs, as a restore into
// another account does, and returns the names they had.
func renamed(t *testing.T, r *rand.Rand, history []Operation) ([]Operation, map[string]string) {
	t.Helper()
	to, back := map[string]string{"": ""}, map[string]string{"": ""}
	name := func(kind, id string) string {
		key := kind + "/" + id
		if id == "" || kind == "account" {
			return id
		}
		if to[key] == "" {
			to[key] = fmt.Sprintf("%016x", r.Uint64())
			back[to[key]] = id
		}
		return to[key]
	}
	out := make([]Operation, len(history))
	for i, op := range history {
		next, err := RemapOperation(op, func(kind, id string) (string, error) { return name(kind, id), nil })
		if err != nil {
			t.Fatal(err)
		}
		next.ID, next.RequestID = name("entry", op.ID), name("request", op.RequestID)
		next.Supersedes, next.BeforeID = name("entry", op.Supersedes), name("entry", op.BeforeID)
		out[i] = next
	}
	return out, back
}

// outcome says what an account records under its former names: the mountings,
// the use of each part and whether the latest entry may be saved.
func outcome(t *testing.T, history []Operation, rides []Assignment, was map[string]string) string {
	t.Helper()
	named := func(id string) string {
		if was == nil {
			return id
		}
		return was[id]
	}
	p, err := Replay(history)
	if err != nil {
		_, taken := errors.AsType[*slotConflictError](err)
		return fmt.Sprintf("not replayed, place taken %v", taken)
	}
	out := []string{fmt.Sprintf("blocked %v", p.Assembly.Blocked())}
	if latest := history[len(history)-1]; latest.Kind == "move" {
		out = append(out, fmt.Sprintf("refused %v", p.CheckPlaces(p, []Operation{latest}, PlannedEntries{}) != nil))
	}
	for _, s := range p.Timeline.Direct {
		s.PartID, s.GearID, s.ParentID = named(s.PartID), named(s.GearID), named(s.ParentID)
		out = append(out, fmt.Sprint(s))
	}
	to := map[string]string{}
	for now, id := range was {
		to[id] = now
	}
	list := slices.Clone(rides)
	for i := range list {
		if was != nil {
			list[i].GearID = to[list[i].GearID]
		}
	}
	uses, err := ResolveUsage(list, p.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range uses {
		out = append(out, fmt.Sprint(named(u.Target.ID), " ", named(u.GearID), " ", u.Position, " ", u.ActivityID))
	}
	slices.Sort(out[1:])
	return fmt.Sprint(out)
}

func ridesOn(gears []string, start time.Time, days int) (out []Assignment) {
	for n := range days {
		for _, id := range gears {
			ride := fmt.Sprint(id, n)
			out = append(out, Assignment{AssignmentID: ride, ActivityID: ride, GearID: id, RoleKey: "primary", StartedAt: start.AddDate(0, 0, n).Add(30 * time.Minute), DistanceM: new(10000.0)})
		}
	}
	return out
}

// Who leaves a place follows from where the parts are. The same entries under
// other names give the same mountings, the same use and the same answer.
func TestNamesDecideNothing(t *testing.T) {
	const accounts, names = 40, 3
	// The tire on the bike is retired later, which only works out if every
	// replay ends its mounting at the same entry, or none does.
	b := newWorkbench(t)
	b.move("", 10, tireOn("a", "w1"), wheelOn("w2", "bike"))
	b.move("", 5, wheelOn("w1", "bike"))
	b.move("", 6, Move{PartID: "d", GearID: "bike", Slot: "tire_front"})
	r := rand.New(rand.NewPCG(4, 4))
	for _, state := range []string{StatusStored, StatusRetired} {
		b.add("status", b.day(15), Target{PartTarget, "d"}, Effects{State: state})
		rides := ridesOn([]string{"bike"}, b.start, 20)
		want := outcome(t, b.history, rides, nil)
		for range 20 {
			again, was := renamed(t, r, b.history)
			if got := outcome(t, again, rides, was); got != want {
				t.Fatalf("%s got\n%s\nwant\n%s", journalText(b.history), got, want)
			}
		}
	}
	proposed := 0
	for seed := range uint64(accounts) {
		a := lateHistory(t, seed, 40)
		rides := ridesOn(lateBikes, a.start, 35)
		for step := range 4 {
			history := slices.Clone(a.history)
			if step > 0 {
				op, _ := a.next()
				history = append(history, op)
				if _, err := ActiveOperations(history); err != nil {
					continue
				}
			}
			want := outcome(t, history, rides, nil)
			for range names {
				again, was := renamed(t, a.r, history)
				if got := outcome(t, again, rides, was); got != want {
					t.Fatalf("account %d\n%s got\n%s\nwant\n%s", seed, journalText(history), got, want)
				}
			}
			if step > 0 {
				proposed++
			}
		}
	}
	if proposed < accounts {
		t.Errorf("only %d proposed entries", proposed)
	}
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
