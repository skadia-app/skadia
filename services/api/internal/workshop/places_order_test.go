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

// Cases in which several places are given away at once, or one inside another.
func TestWhoLeavesAPlace(t *testing.T) {
	front := func(part string) Move { return wheelOn(part, "bike") }
	direct := func(part string) Move { return Move{PartID: part, GearID: "bike", Slot: "tire_front"} }
	for name, tc := range map[string]struct {
		change func(b *workbench)
		want   []string
	}{
		// The first wheel leaves with the tire it just got, which so takes no
		// place on the bike.
		"tire into the wheel that is replaced": {func(b *workbench) {
			b.move("", 5, front("w1"))
			b.move("", 6, direct("d"))
			b.move("", 10, tireOn("a", "w1"), front("w2"))
		}, []string{"a@w1/tire 10-", "d@bike/tire_front 6-", "w1@bike/wheel_front 5-10", "w2@bike/wheel_front 10-"}},
		"wheel with its tire for another one": {func(b *workbench) {
			b.move("", 1, front("w1"), tireOn("a", "w1"))
			b.move("", 2, tireOn("b", "w2"))
			b.move("", 10, front("w2"))
		}, []string{"a@w1/tire 1-", "b@w2/tire 2-", "w1@bike/wheel_front 1-10", "w2@bike/wheel_front 10-"}},
		"wheel with a tire for a wheel beside a tire": {func(b *workbench) {
			b.move("", 1, front("w1"))
			b.move("", 2, direct("d"))
			b.move("", 3, tireOn("b", "w2"))
			b.move("", 10, front("w2"))
		}, []string{"b@w2/tire 3-", "d@bike/tire_front 2-10", "w1@bike/wheel_front 1-10", "w2@bike/wheel_front 10-"}},
		"wheel to the bike beside a new tire": {func(b *workbench) {
			b.move("", 1, tireOn("a", "w1"))
			b.move("", 2, direct("b"))
			b.move("", 10, front("w1"), direct("d"))
		}, []string{"a@w1/tire 1-10", "b@bike/tire_front 2-10", "d@bike/tire_front 10-", "w1@bike/wheel_front 10-"}},
		"two tires trade wheels": {func(b *workbench) {
			b.move("", 1, front("w1"), tireOn("a", "w1"))
			b.move("", 2, tireOn("b", "w2"))
			b.move("", 10, tireOn("a", "w2"), tireOn("b", "w1"))
		}, []string{"a@w1/tire 1-10", "a@w2/tire 10-", "b@w1/tire 10-", "b@w2/tire 2-10", "w1@bike/wheel_front 1-"}},
		"one tire takes the wheel of another": {func(b *workbench) {
			b.move("", 1, front("w1"), tireOn("a", "w1"))
			b.move("", 2, tireOn("b", "w2"))
			b.move("", 10, tireOn("b", "w1"))
		}, []string{"a@w1/tire 1-10", "b@w1/tire 10-", "b@w2/tire 2-10", "w1@bike/wheel_front 1-"}},
		"tire into a stored wheel": {func(b *workbench) {
			b.move("", 1, tireOn("a", "w1"))
			b.move("", 10, tireOn("b", "w1"))
		}, []string{"a@w1/tire 1-10", "b@w1/tire 10-"}},
		"tire and its wheel in one entry": {func(b *workbench) {
			b.move("", 1, tireOn("a", "w1"))
			b.move("", 2, front("w2"))
			b.move("", 3, direct("d"))
			b.move("", 10, tireOn("b", "w1"), front("w1"))
		}, []string{"a@w1/tire 1-10", "b@w1/tire 10-", "d@bike/tire_front 3-10", "w1@bike/wheel_front 10-", "w2@bike/wheel_front 2-10"}},
	} {
		b := newWorkbench(t)
		tc.change(b)
		r := rand.New(rand.NewPCG(1, 2))
		slices.Sort(tc.want)
		for range 8 {
			history, was := renamed(t, r, b.history)
			p, err := Replay(history)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for i := range p.Timeline.Direct {
				s := &p.Timeline.Direct[i]
				s.PartID, s.GearID, s.ParentID = was[s.PartID], was[s.GearID], was[s.ParentID]
			}
			got := b.mounts(p)
			if slices.Sort(got); !slices.Equal(got, tc.want) {
				t.Errorf("%s: %q, want %q", name, got, tc.want)
				break
			}
		}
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

// A part can stand in the way at several places at once, here in the wheel
// and on the bike. Each of them counts, so the answer is always the same.
func TestEveryTakenPlaceIsChecked(t *testing.T) {
	b := newWorkbench(t)
	b.move("", 1, tireOn("a", "w1"))
	entry := b.move("", 10, tireOn("b", "w1"), off("a"))
	b.move(entry, 10, tireOn("b", "w1"), wheelOn("w1", "bike"))
	r := rand.New(rand.NewPCG(1, 3))
	for range 60 {
		history, _ := renamed(t, r, b.history)
		p, err := Replay(history)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.CheckPlaces(p, history[len(history)-1:], PlannedEntries{}); err == nil {
			t.Fatal("a tire that the correction no longer names left its wheel unasked")
		}
	}
}
