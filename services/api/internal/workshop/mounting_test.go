package workshop

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

// describe lists the mountings as "part@position 1-10", by start.
func describe(p Projection) string {
	var out []string
	for _, s := range p.Timeline.Effective {
		end := ""
		if !s.End.IsZero() {
			end = fmt.Sprint(s.End.Day())
		}
		out = append(out, fmt.Sprintf("%s@%s/%s %d-%s", s.PartID, s.GearID, s.Position, s.Start.Day(), end))
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func attach(part, slot string) string {
	return `{"partId":"` + part + `","gearId":"bike","slot":"` + slot + `"}`
}

func moves(list ...string) string { return `{"moves":[` + strings.Join(list, ",") + `]}` }

// first is on the bike from day 1, second from 10, third from 20 on.
func chainSwaps() *journal {
	j := &journal{}
	j.add("move", "first", day(1), "", moves(attach("first", "chain")))
	j.add("move", "second", day(10), "", moves(`{"partId":"first"}`, attach("second", "chain")))
	j.add("move", "third", day(20), "", moves(`{"partId":"second"}`, attach("third", "chain")))
	return j
}

func correct(part string, start, from, until int) Mounting {
	m := Mounting{PartID: part, GearID: "bike", Slot: "chain", From: day(from)}
	if start > 0 {
		m.Start = day(start)
	}
	if until > 0 {
		m.Until = day(until)
	}
	return m
}

// idleRemoval names a part that an entry after the recorded ones takes off
// although it is not mounted. The workshop refuses such entries.
func idleRemoval(p Projection, recorded int) string {
	for _, op := range p.Operations {
		for _, m := range p.journal.effects[op.ID].Moves {
			if op.Sequence > int64(recorded) && m.GearID == "" && m.ParentID == "" && !p.Timeline.AttachedBefore(m.PartID, op.At, op.Order) {
				return m.PartID
			}
		}
	}
	return ""
}

func (j *journal) apply(t *testing.T, stated ...Mounting) (Projection, []PlannedChange, []MountingFinding) {
	t.Helper()
	p, err := Replay(j.ops)
	if err != nil {
		t.Fatal(err)
	}
	changes, findings, err := p.PlanMountings(j.ops, stated, day(30))
	if err != nil {
		t.Fatal(err)
	}
	recorded := len(j.ops)
	for _, c := range changes {
		j.add(c.Kind, c.PartID, c.At, c.Supersedes, string(c.Data))
		j.ops[len(j.ops)-1].BeforeID = c.BeforeID
	}
	if p, err = Replay(j.ops); err != nil {
		t.Fatalf("%+v: %v", changes, err)
	}
	if part := idleRemoval(p, recorded); part != "" {
		t.Fatalf("removes %s although it is not mounted: %+v", part, changes)
	}
	return p, changes, findings
}

func TestCorrectedMounting(t *testing.T) {
	separate := func(m Mounting) Mounting { m.Separate = true; return m }
	moved := correct("second", 10, 10, 20)
	moved.Slot = "belt"
	for _, tc := range []struct {
		name     string
		stated   Mounting
		want     string
		findings string
		entries  int
	}{
		{"swap moves to an earlier day", correct("second", 10, 5, 20),
			"first@bike/chain 1-5, second@bike/chain 5-20, third@bike/chain 20-", "", 1},
		{"swap moves to a later day", correct("second", 10, 12, 20),
			"first@bike/chain 1-12, second@bike/chain 12-20, third@bike/chain 20-", "", 1},
		{"only this part, leaving a gap", separate(correct("second", 10, 12, 20)),
			"first@bike/chain 1-10, second@bike/chain 12-20, third@bike/chain 20-", "", 2},
		{"both limits", correct("second", 10, 8, 22),
			"first@bike/chain 1-8, second@bike/chain 8-22, third@bike/chain 22-", "", 2},
		{"removal before the successor", separate(correct("second", 10, 10, 15)),
			"first@bike/chain 1-10, second@bike/chain 10-15, third@bike/chain 20-", "", 2},
		{"still mounted, but the successor counts", correct("second", 10, 10, 0),
			"first@bike/chain 1-10, second@bike/chain 10-20, third@bike/chain 20-", "third later 20", 0},
		{"another position", moved,
			"first@bike/chain 1-10, second@bike/belt 10-20, third@bike/chain 20-", "", 1},
		{"first mounting gets an end", correct("third", 20, 20, 25),
			"first@bike/chain 1-10, second@bike/chain 10-20, third@bike/chain 20-25", "", 1},
		{"nothing would remain", correct("second", 10, 1, 20), "", "first covered 1", 0},
		{"new part inside a recorded mounting", correct("extra", 0, 13, 15),
			"extra@bike/chain 13-15, first@bike/chain 1-10, second@bike/chain 10-13, second@bike/chain 15-20, third@bike/chain 20-", "second earlier 10", 2},
		{"new part up to its successor", correct("extra", 0, 13, 0),
			"extra@bike/chain 13-20, first@bike/chain 1-10, second@bike/chain 10-13, third@bike/chain 20-", "third later 20, second earlier 10", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, changes, findings := chainSwaps().apply(t, tc.stated)
			var got []string
			for _, f := range findings {
				kind := "earlier"
				if f.Later {
					kind = "later"
				}
				if f.Code == MountingCovered {
					kind = "covered"
				}
				got = append(got, fmt.Sprintf("%s %s %d", f.Other, kind, f.Start.Day()))
			}
			if strings.Join(got, ", ") != tc.findings || len(changes) != tc.entries {
				t.Errorf("findings %q, entries %+v", got, changes)
			}
			if tc.want != "" && describe(p) != tc.want {
				t.Errorf("got  %s\nwant %s", describe(p), tc.want)
			}
		})
	}
}

// takenOver has first from day 1 and second from 10 to 20.
func takenOver() *journal {
	j := &journal{}
	j.ops = append(j.ops, Operation{ID: "op1", RequestID: "takeover", Sequence: 1, At: day(28), Kind: "takeover", Version: 1, Source: "legacy", Target: Target{"account", "owner"},
		Data: []byte(`{"zone":"UTC","legacy":{"at":"2026-03-28T00:00:00Z","baseline":[
 {"id":"legacy:1","at":"2026-03-01T00:00:00Z","order":0,"moves":[` + attach("first", "chain") + `]},
 {"id":"legacy:2","at":"2026-03-10T00:00:00Z","order":0,"moves":[{"partId":"first"},` + attach("second", "chain") + `]},
 {"id":"legacy:3","at":"2026-03-20T00:00:00Z","order":0,"moves":[{"partId":"second"}]}]}}`)})
	return j
}

// What the takeover found cannot be corrected itself. The same statement
// leads to the same mounting, and stating the old one restores it.
func TestCorrectedTakeoverMounting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stated Mounting
		want   string
	}{
		{"earlier", correct("second", 10, 5, 20), "first@bike/chain 1-5, second@bike/chain 5-20"},
		{"later", correct("second", 10, 12, 20), "first@bike/chain 1-12, second@bike/chain 12-20"},
		{"longer", correct("second", 10, 10, 25), "first@bike/chain 1-10, second@bike/chain 10-25"},
		{"open", correct("second", 10, 10, 0), "first@bike/chain 1-10, second@bike/chain 10-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := takenOver()
			p, _, _ := j.apply(t, tc.stated)
			if describe(p) != tc.want {
				t.Fatalf("got  %s\nwant %s", describe(p), tc.want)
			}
			back := correct("second", tc.stated.From.Day(), 10, 20)
			if p, _, _ = j.apply(t, back); describe(p) != "first@bike/chain 1-10, second@bike/chain 10-20" {
				t.Fatalf("restored %s", describe(p))
			}
		})
	}
}

// Parts recorded together stay where they are when only one was wrong, and
// several statements of one request act as one correction.
func TestCorrectedMountingKeepsOtherParts(t *testing.T) {
	j := &journal{}
	j.add("move", "chain", day(10), "", moves(attach("chain", "chain"), attach("saddle", "saddle"), attach("bar", "bar")))
	p, changes, _ := j.apply(t, correct("chain", 10, 5, 0))
	if got := describe(p); got != "bar@bike/bar 10-, chain@bike/chain 5-, saddle@bike/saddle 10-" || len(changes) != 2 {
		t.Fatalf("%s %+v", got, changes)
	}
	saddle, bar := correct("saddle", 10, 3, 0), correct("bar", 10, 3, 0)
	saddle.Slot, bar.Slot = "saddle", "bar"
	p, changes, _ = j.apply(t, saddle, bar)
	if got := describe(p); got != "bar@bike/bar 3-, chain@bike/chain 5-, saddle@bike/saddle 3-" || len(changes) != 1 {
		t.Fatalf("%s %+v", got, changes)
	}
}

func TestMountingOfAnAssemblyAndWithWork(t *testing.T) {
	j := &journal{}
	j.add("move", "tire", day(2), "", moves(`{"partId":"tire","parentId":"wheel","slot":"tire"}`))
	j.add("move", "wheel", day(8), "", moves(attach("wheel", "front")))
	_, changes, findings := j.apply(t, Mounting{PartID: "tire", Start: day(8), ParentID: "wheel", Slot: "tire", From: day(5)})
	if len(changes) != 0 || len(findings) != 1 || findings[0].Code != MountingInAssembly || findings[0].Other != "wheel" {
		t.Fatalf("%+v %+v", changes, findings)
	}
	for _, m := range []Mounting{{PartID: "tire", GearID: "bike"}, correct("tire", 0, 5, 5), correct("other", 4, 5, 6), {PartID: "tire", From: day(1)}} {
		p, _ := Replay(j.ops)
		if _, _, err := p.PlanMountings(j.ops, []Mounting{m}, time.Now()); err == nil {
			t.Errorf("accepted %+v", m)
		}
	}
}

// A mounting that reaches into a time the part was out of use names that
// period; one that ends before it is planned as usual.
func TestMountingWhilePartWasOutOfUse(t *testing.T) {
	j := chainSwaps()
	j.add("status", "first", day(12), "", `{"state":"retired"}`)
	j.add("status", "first", day(16), "", `{"state":"stored"}`)
	j.add("status", "second", day(22), "", `{"state":"consumed"}`)
	for _, tc := range []struct {
		name   string
		stated Mounting
		want   string
	}{
		{"into the retired period", correct("first", 0, 14, 18), "mountRetired first 12-16"},
		{"open end", correct("second", 0, 21, 0), "mountConsumed second 22-1"},
		{"predecessor would move along", correct("second", 10, 13, 20), "mountRetired first 12-16"},
		{"after it", correct("first", 0, 17, 19), ""},
		{"up to it", correct("second", 10, 11, 20), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.stated.Slot = "belt"
			if tc.stated.Start != (time.Time{}) {
				tc.stated.Slot = "chain"
			}
			p, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			changes, findings, err := p.PlanMountings(j.ops, []Mounting{tc.stated}, day(30))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range findings {
				if f.Code == MountingRetired || f.Code == MountingConsumed {
					got = append(got, fmt.Sprintf("%s %s %d-%d", f.Code, f.Other, f.Start.Day(), f.End.Day()))
				}
			}
			if strings.Join(got, ", ") != tc.want || (len(changes) == 0) != (tc.want != "") {
				t.Fatalf("got %q, want %q, entries %+v", got, tc.want, changes)
			}
		})
	}
}

// mounted lists what a history records, and what it should record once the
// given mountings are stated.
func mounted(t *testing.T, p Projection, stated ...Mounting) string {
	t.Helper()
	x := newMountingPlan(p)
	for _, m := range stated {
		if err := x.state(p, m); err != nil {
			t.Fatal(err)
		}
	}
	var out []string
	for _, part := range []string{"first", "second", "third", "extra"} {
		for _, s := range joinMounts(x.spans(part)) {
			end := ""
			if !s.end.IsZero() {
				end = fmt.Sprint(s.end.Day())
			}
			out = append(out, fmt.Sprintf("%s@%s %d-%s", part, s.place.slot, s.start.Day(), end))
		}
	}
	return strings.Join(out, ", ")
}

// swaps adds ordinary exchanges, also backdated ones and several at one
// instant, as far as the workshop accepts them.
func (j *journal) swaps(r *rand.Rand, from, days int) {
	for range 4 {
		part, slot := []string{"first", "second", "third", "extra"}[r.Intn(4)], []string{"chain", "belt"}[r.Intn(2)]
		at := day(from + r.Intn(days))
		p, _ := Replay(j.ops)
		var list []string
		for _, s := range p.Timeline.Effective {
			if s.PartID != part && s.Position == slot && s.Window().Contains(at) && s.Start.Before(at) {
				list = append(list, `{"partId":"`+s.PartID+`"}`)
			}
		}
		list = append(list, attach(part, slot))
		if r.Intn(4) == 0 {
			list = []string{`{"partId":"` + part + `"}`}
		}
		recorded := len(j.ops)
		j.add("move", part, at, "", moves(list...))
		if p, err := Replay(j.ops); err != nil || idleRemoval(p, recorded) != "" {
			j.ops = j.ops[:recorded]
		}
	}
}

// Whatever is stated in a row, on top of a takeover or of exchanges that
// share an instant: every part is where it should be, those nobody spoke of
// included.
func TestStatedMountingsInARow(t *testing.T) {
	for seed := range int64(300) {
		r := rand.New(rand.NewSource(seed))
		j := chainSwaps()
		if seed%2 == 0 {
			j = takenOver()
		}
		from, days := 1, 24
		if seed%4 >= 2 {
			from, days = 8, 5
		}
		if seed%3 > 0 {
			j.swaps(r, from, days)
		}
		for range 5 {
			p, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			m := correct([]string{"first", "second", "third", "extra"}[r.Intn(4)], 0, from+r.Intn(days), 0)
			m.Slot, m.Separate = []string{"chain", "belt"}[r.Intn(2)], r.Intn(2) == 0
			if r.Intn(2) == 0 {
				m.Until = m.From.AddDate(0, 0, 1+r.Intn(8))
			}
			for _, s := range p.Timeline.Effective {
				if s.PartID == m.PartID && r.Intn(2) == 0 {
					m.Start = s.Start
				}
			}
			changes, _, err := p.PlanMountings(j.ops, []Mounting{m}, day(30))
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) == 0 {
				continue
			}
			before, want := mounted(t, p), mounted(t, p, m)
			p, _, _ = j.apply(t, m)
			if got := mounted(t, p); got != want {
				t.Fatalf("seed %d: %+v\nbefore %s\ngot    %s\nwant   %s", seed, m, before, got, want)
			}
		}
	}
}
