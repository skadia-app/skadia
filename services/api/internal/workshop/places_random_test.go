package workshop

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// mountAccount records equipment with and without a layout of its own.
type mountAccount struct {
	t       *testing.T
	history []Operation
}

func (a *mountAccount) add(kind string, at time.Time, target Target, e Effects) {
	a.t.Helper()
	n := int64(len(a.history) + 1)
	a.history = append(a.history, mergeTestOp(a.t, n, fmt.Sprint(kind, n), at, kind, target, e))
}

func (a *mountAccount) identity(kind string, at time.Time, target Target, typeKey, template string) {
	a.t.Helper()
	d := LegacyDefinition(sharedAccountCatalog(), target, typeKey, "", nil)
	if layout, ok := gear.Schema.WorkshopCatalog().Templates[template]; ok {
		d.Template = &layout
	}
	a.add(kind, at, target, Effects{Identity: &Identity{Name: target.ID, TypeKey: typeKey, Condition: "used", Definition: d}})
}

// randomMounts generates an account that is valid as recorded: bikes with and
// without a layout, wheels with and without one that carry parts, moves with
// and without a position, and layouts that come and go. The bike "other" and
// its chain stay out of all that.
func randomMounts(t *testing.T, r *rand.Rand) []Operation {
	t.Helper()
	at := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	a := &mountAccount{t: t}
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	bikes := []string{"plain", "laid", "mixed"}
	a.identity("create", at, Target{GearTarget, "plain"}, "bike.road", "")
	a.identity("create", at, Target{GearTarget, "laid"}, "bike.road", "bike")
	a.identity("create", at, Target{GearTarget, "mixed"}, "bike.mtb", pick("", "bike"))
	a.identity("create", at, Target{GearTarget, "other"}, "bike.road", "")
	a.identity("create", at, Target{PartTarget, "chain"}, "bike.chain", "")
	wheels := []string{"wheel1", "wheel2", "wheel3"}
	for _, id := range wheels {
		a.identity("create", at, Target{PartTarget, id}, "bike.wheel", pick("", "bike.wheel"))
	}
	inner := map[string][3]string{"tire1": {"bike.tire", "tire", "tire_front"}, "tire2": {"bike.tire", "tire", "tire_rear"}, "tire3": {"bike.tire", "tire", "tire_front"},
		"rotor1": {"bike.rotor", "rotor", "rotor_front"}, "rotor2": {"bike.rotor", "rotor", "rotor_rear"}}
	parts := []string{"tire1", "tire2", "tire3", "rotor1", "rotor2"}
	for _, id := range parts {
		a.identity("create", at, Target{PartTarget, id}, inner[id][0], "")
	}
	place := func(id string) Move {
		m := Move{PartID: id}
		if slices.Contains(wheels, id) {
			if r.IntN(5) > 0 {
				m.GearID, m.Slot = pick(bikes...), pick("wheel_front", "wheel_rear", "")
			}
			return m
		}
		switch r.IntN(6) {
		case 0:
		case 1:
			m.GearID, m.Slot = pick(bikes...), pick(inner[id][2], "")
		default:
			m.ParentID, m.Slot = pick(wheels...), pick(inner[id][1], inner[id][1], "")
		}
		return m
	}
	for step := range 14 {
		before := len(a.history)
		when := at.AddDate(0, 0, step+1)
		if r.IntN(8) == 0 {
			a.identity("edit", when, Target{GearTarget, "mixed"}, "bike.mtb", pick("", "bike"))
		} else {
			moves := []Move{place(pick(slices.Concat(wheels, parts)...))}
			for range r.IntN(3) {
				if m := place(pick(slices.Concat(wheels, parts)...)); !slices.ContainsFunc(moves, func(o Move) bool { return o.PartID == m.PartID }) {
					moves = append(moves, m)
				}
			}
			a.add("move", when, Target{PartTarget, moves[0].PartID}, Effects{Moves: moves})
		}
		if p, err := Replay(a.history); err != nil || p.Assembly.Blocked() {
			a.history = a.history[:before]
		}
	}
	return a.history
}

// A wheel takes its parts along. On a bike without a layout, or without a
// position there, they lose the position they had, with the next entry of the
// same day as with one that comes much later.
func TestAssemblyLeavesPositionsOfItsLastBike(t *testing.T) {
	at := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	for _, layout := range []string{"", "bike.wheel"} {
		a := &mountAccount{t: t}
		a.identity("create", at, Target{GearTarget, "laid"}, "bike.road", "bike")
		a.identity("create", at, Target{GearTarget, "plain"}, "bike.road", "")
		a.identity("create", at, Target{PartTarget, "wheel"}, "bike.wheel", layout)
		a.identity("create", at, Target{PartTarget, "tire"}, "bike.tire", "")
		a.identity("create", at, Target{PartTarget, "chain"}, "bike.chain", "")
		wheel := Target{PartTarget, "wheel"}
		a.add("move", at.AddDate(0, 0, 1), wheel, Effects{Moves: []Move{{PartID: "wheel", GearID: "laid", Slot: "wheel_front"}, {PartID: "tire", ParentID: "wheel", Slot: "tire"}}})
		a.add("move", at.AddDate(0, 0, 5), wheel, Effects{Moves: []Move{{PartID: "wheel", GearID: "plain"}}})
		check := func(when string) {
			t.Helper()
			p, err := Replay(a.history)
			if err != nil || p.Assembly.Blocked() {
				t.Fatalf("wheel layout %q, %s: %v %+v", layout, when, err, p.Assembly.Issues)
			}
			var got []Span
			for _, s := range p.Timeline.Effective {
				if s.PartID == "tire" {
					got = append(got, s)
				}
			}
			want := []Span{{PartID: "tire", GearID: "laid", Position: "tire_front", Start: at.AddDate(0, 0, 1), End: at.AddDate(0, 0, 5)},
				{PartID: "tire", GearID: "plain", Position: "tire", Start: at.AddDate(0, 0, 5)}}
			if !slices.Equal(got, want) {
				t.Fatalf("wheel layout %q, %s: %+v", layout, when, got)
			}
		}
		check("as recorded")
		a.add("move", at.AddDate(0, 0, 3), Target{PartTarget, "chain"}, Effects{Moves: []Move{{PartID: "chain", GearID: "laid", Slot: "chain"}}})
		check("with an earlier mounting added")
	}
}

// A tire swap recorded late concerns the tires alone: the wheel stays on the
// bike, also when a tire recorded before the wheel was mounted follows later.
func TestLateTireSwapLeavesWheelOnBike(t *testing.T) {
	at := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	for _, layout := range []string{"", "bike.wheel"} {
		a := &mountAccount{t: t}
		a.identity("create", at, Target{GearTarget, "bike"}, "bike.road", "bike")
		a.identity("create", at, Target{PartTarget, "wheel"}, "bike.wheel", layout)
		for _, tire := range []string{"first", "second", "third"} {
			a.identity("create", at, Target{PartTarget, tire}, "bike.tire", "")
		}
		move := func(day int, moves ...Move) {
			a.add("move", at.AddDate(0, 0, day), Target{PartTarget, moves[0].PartID}, Effects{Moves: moves})
		}
		tire := func(id string) Move { return Move{PartID: id, ParentID: "wheel", Slot: "tire"} }
		move(25, tire("third"))
		move(10, tire("first"))
		move(12, Move{PartID: "wheel", GearID: "bike", Slot: "wheel_front"})
		move(18, Move{PartID: "first"}, tire("second"))
		p, err := Replay(a.history)
		if err != nil {
			t.Fatal(err)
		}
		var got []Span
		for _, s := range p.Timeline.Effective {
			got = append(got, Span{PartID: s.PartID, Position: s.Position, Start: s.Start, End: s.End})
		}
		on := func(part, position string, from, to int) Span {
			s := Span{PartID: part, Position: position, Start: at.AddDate(0, 0, from)}
			if to > 0 {
				s.End = at.AddDate(0, 0, to)
			}
			return s
		}
		if want := []Span{on("first", "tire_front", 12, 18), on("wheel", "wheel_front", 12, 0), on("second", "tire_front", 18, 25), on("third", "tire_front", 25, 0)}; !slices.Equal(got, want) {
			t.Errorf("wheel layout %q: %+v", layout, got)
		}
	}
}

// Whatever a change for an earlier time contradicts, the refusal names a
// recorded entry and its part.
func TestContradictionNamesRecordedEntry(t *testing.T) {
	refused := 0
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 3))
		history := randomMounts(t, r)
		at := history[len(history)-1].At
		parts := []string{"wheel1", "wheel2", "wheel3", "tire1", "tire2", "tire3", "rotor1", "rotor2"}
		for range 8 {
			m := Move{PartID: parts[r.IntN(len(parts))], ParentID: parts[r.IntN(len(parts))]}
			if m.ParentID == m.PartID {
				m.ParentID, m.GearID, m.Slot = "", "laid", "wheel_front"
			}
			day := history[0].At.Add(time.Duration(r.Int64N(int64(at.Sub(history[0].At)) + 1)))
			added := mergeTestOp(t, int64(len(history)+1), "added", day, "move", Target{PartTarget, m.PartID}, Effects{Moves: []Move{m}})
			_, err := Replay(append(slices.Clone(history), added))
			if err == nil {
				continue
			}
			refused++
			contradiction, ok := errors.AsType[*ContradictionError](err)
			if !ok {
				t.Fatalf("account %d: unnamed refusal %v", seed, err)
			}
			if !slices.ContainsFunc(contradiction.Entries, func(e ContradictingEntry) bool {
				return e.Target.Kind == PartTarget && slices.ContainsFunc(history, func(op Operation) bool {
					effects, err := DecodeEffects(op)
					return err == nil && op.ID == e.OperationID && slices.ContainsFunc(effects.Moves, func(m Move) bool { return m.PartID == e.Target.ID })
				})
			}) {
				t.Errorf("account %d: %v names %+v", seed, err, contradiction.Entries)
			}
		}
	}
	if refused < 10 {
		t.Errorf("only %d refusals", refused)
	}
}

// A change for an earlier time meets only what it touches. Whatever an
// account recorded before, a part mounted on another bike and an entry
// written again without a change must be accepted and leave all else as is.
func TestBackdatedChangeLeavesValidHistoryAlone(t *testing.T) {
	const accounts = 150
	replayed, without := 0, 0
	for seed := range uint64(accounts) {
		history := randomMounts(t, rand.New(rand.NewPCG(seed, 2)))
		want, err := Replay(history)
		if err != nil {
			t.Fatalf("account %d: %v", seed, err)
		}
		next := func(op Operation) Operation {
			op.ID, op.RequestID, op.Sequence = "added", "added", int64(len(history)+1)
			return op
		}
		for i, op := range history {
			e, err := DecodeEffects(op)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range e.Moves {
				if m.GearID != "" && m.Slot == "" {
					without++
				}
			}
			if op.Kind != "move" {
				continue
			}
			mount := next(mergeTestOp(t, 1, "added", op.At.Add(-time.Hour), "move", Target{PartTarget, "chain"},
				Effects{Moves: []Move{{PartID: "chain", GearID: "other", Slot: "chain"}}}))
			again := next(op)
			again.Supersedes = op.ID
			for name, change := range map[string]Operation{"mounting elsewhere": mount, "entry written again": again} {
				replayed++
				got, err := Replay(append(slices.Clone(history), change))
				if err != nil {
					t.Errorf("account %d, %s at %d: %v", seed, name, i, err)
					continue
				}
				if got.Assembly.Blocked() {
					t.Errorf("account %d, %s at %d: %+v", seed, name, i, got.Assembly.Issues)
				}
				direct := slices.DeleteFunc(slices.Clone(got.Timeline.Direct), func(s DirectSpan) bool { return s.PartID == "chain" })
				effective := slices.DeleteFunc(slices.Clone(got.Timeline.Effective), func(s Span) bool { return s.PartID == "chain" })
				if !slices.Equal(direct, want.Timeline.Direct) || !slices.Equal(effective, want.Timeline.Effective) {
					t.Errorf("account %d, %s at %d changed other mounts:\n%+v\n%+v\n%+v\n%+v", seed, name, i, direct, want.Timeline.Direct, effective, want.Timeline.Effective)
				}
			}
		}
	}
	if replayed < 5*accounts || without < accounts/2 {
		t.Errorf("only %d changes and %d moves without a position", replayed, without)
	}
}
