package workshop

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// reference applies the definition given in places.go a second time, on the
// recorded entries alone: it works out after each entry where all parts are,
// compares every pair of them and takes off those that have to go, round by
// round. It shares with the replay how the live entries are found and put into order
// (ActiveOperations, compareBoundary), how their data is read (DecodeEffects)
// and the layouts the test accounts record, not where parts end up, which
// places they hold or which of them yields. A mistake in the definition
// itself is for the cases with a stated result and the properties below.
type reference struct {
	entries []referenceEntry  // by effect
	layouts []referenceLayout // by effect
	parts   []string
	after   []map[string]Move // where the parts are after each entry
	yielded int
}

type referenceEntry struct {
	op    Operation
	moves []Move
}

type referenceLayout struct {
	op     Operation
	target Target
	slots  map[string]referenceSlot // nil without a layout
}

type referenceSlot struct {
	several  bool
	projects map[string]string
}

func newReference(t *testing.T, history []Operation) *reference {
	t.Helper()
	active, err := ActiveOperations(history)
	if err != nil {
		t.Fatal(err)
	}
	x := &reference{}
	for _, op := range active {
		e, err := DecodeEffects(op)
		if err != nil {
			t.Fatal(err)
		}
		if i := e.Identity; i != nil {
			l := referenceLayout{op: op, target: op.Target}
			if i.Definition.Template != nil {
				l.slots = map[string]referenceSlot{}
				for _, s := range i.Definition.Template.Slots {
					l.slots[s.Key] = referenceSlot{s.Multiple, s.Projects}
				}
			}
			x.layouts = append(x.layouts, l)
			if op.Target.Kind == PartTarget && op.Kind == "create" {
				x.parts = append(x.parts, op.Target.ID)
			}
		}
		if len(e.Moves) > 0 {
			x.entries = append(x.entries, referenceEntry{op, e.Moves})
		}
	}
	state := map[string]Move{}
	for _, entry := range x.entries {
		state = maps.Clone(state)
		for _, m := range entry.moves {
			delete(state, m.PartID)
			if m.GearID != "" || m.ParentID != "" {
				state[m.PartID] = m
			}
		}
		for {
			leaving := x.leaving(state, entry)
			if len(leaving) == 0 {
				break
			}
			for part := range leaving {
				delete(state, part)
				x.yielded++
			}
		}
		x.after = append(x.after, state)
	}
	return x
}

// leaving finds the parts that have to leave the places which the entry gives
// to others. A part whose own assembly may leave stays for now, and so does
// one whose place goes to a part that may be gone itself, unless there are no
// others.
func (x *reference) leaving(state map[string]Move, entry referenceEntry) map[string]bool {
	holds, ok := x.holds(state, entry.op)
	if !ok {
		return nil
	}
	named := func(part string) bool {
		return slices.ContainsFunc(entry.moves, func(m Move) bool { return m.PartID == part })
	}
	// The mounts that the entry does not state, from the part out.
	others := func(h referenceHold) []string {
		return slices.DeleteFunc(slices.Clone(h.through), named)
	}
	brought := func(h referenceHold) bool { return slices.ContainsFunc(h.through, named) }
	followers := map[string][]string{} // who comes to the place of each part
	for _, a := range holds {
		for _, b := range holds {
			if a.excludes(b) && brought(b) && len(others(a)) > 0 && (!brought(a) || len(others(b)) == 0) {
				followers[others(a)[0]] = append(followers[others(a)[0]], b.part)
			}
		}
	}
	mayLeave := func(part string) bool {
		for on := true; on; part, on = state[part].ParentID, state[part].ParentID != "" {
			if followers[part] != nil {
				return true
			}
		}
		return false
	}
	now, all := map[string]bool{}, map[string]bool{}
	for part, next := range followers {
		all[part] = true
		if outer := state[part].ParentID; outer != "" && mayLeave(outer) {
			continue
		}
		if slices.ContainsFunc(next, func(id string) bool { return !mayLeave(id) }) {
			now[part] = true
		}
	}
	if len(now) == 0 {
		return all
	}
	return now
}

func (x *reference) slots(target Target, op Operation) map[string]referenceSlot {
	var slots map[string]referenceSlot
	for _, l := range x.layouts {
		if l.target == target && (l.op.Kind == "create" || compareBoundary(l.op.At, l.op.Order, op.At, op.Order) <= 0) {
			slots = l.slots
		}
	}
	return slots
}

func holder(m Move) Target {
	if m.ParentID != "" {
		return Target{PartTarget, m.ParentID}
	}
	return Target{GearTarget, m.GearID}
}

// referenceHold is a place a part holds.
type referenceHold struct {
	part, place string
	alone       bool
	through     []string // the parts whose mounts bring it there
}

func (h referenceHold) excludes(o referenceHold) bool {
	return h.part != o.part && h.place == o.place && (h.alone || o.alone)
}

// holds lists the places of all parts, or false when parts hold each other.
func (x *reference) holds(state map[string]Move, op Operation) ([]referenceHold, bool) {
	var out []referenceHold
	for _, part := range x.parts {
		var chain []Move
		var parts []string
		for m, on := state[part]; on; m, on = state[m.ParentID] {
			if chain, parts = append(chain, m), append(parts, m.PartID); len(chain) > len(x.parts) {
				return nil, false
			}
		}
		if len(chain) == 0 || chain[0].Slot == "" {
			continue
		}
		m, alone := chain[0], true
		if s, known := x.slots(holder(m), op)[m.Slot]; known {
			alone = !s.several
		}
		out = append(out, referenceHold{part, fmt.Sprint(holder(m), m.Slot), alone, parts[:1]})
		if gear := chain[len(chain)-1].GearID; gear != "" && len(chain) > 1 {
			if position := x.slots(holder(chain[1]), op)[chain[1].Slot].projects[m.Slot]; position != "" {
				out = append(out, referenceHold{part, fmt.Sprint(Target{GearTarget, gear}, position), alone, parts})
			}
		}
	}
	return out, true
}

// contradiction tells whether two parts hold one place, or hold each other,
// after any entry or change of a layout.
func (x *reference) contradiction() bool {
	for i, entry := range x.entries {
		instants := []Operation{entry.op}
		for _, l := range x.layouts {
			if after := compareBoundary(l.op.At, l.op.Order, entry.op.At, entry.op.Order) > 0; after && (i+1 == len(x.entries) ||
				compareBoundary(l.op.At, l.op.Order, x.entries[i+1].op.At, x.entries[i+1].op.Order) < 0) {
				instants = append(instants, l.op)
			}
		}
		for _, op := range instants {
			holds, ok := x.holds(x.after[i], op)
			if !ok {
				return true
			}
			for n, a := range holds {
				if slices.ContainsFunc(holds[n+1:], a.excludes) {
					return true
				}
			}
		}
	}
	return false
}

// spans gives the mounts in the form of the timeline.
func (x *reference) spans() []DirectSpan {
	var out []DirectSpan
	open := map[string]*DirectSpan{}
	for i, entry := range x.entries {
		for _, part := range x.parts {
			s := open[part]
			m, on := x.after[i][part]
			if s != nil && on && s.GearID == m.GearID && s.ParentID == m.ParentID && s.Slot == m.Slot {
				continue
			}
			if s != nil {
				s.End, s.EndOrder = entry.op.At, entry.op.Order
				out = append(out, *s)
				delete(open, part)
			}
			if on {
				open[part] = &DirectSpan{PartID: part, GearID: m.GearID, ParentID: m.ParentID, Slot: m.Slot, Start: entry.op.At, StartOrder: entry.op.Order}
			}
		}
	}
	for _, s := range open {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b DirectSpan) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.StartOrder, b.StartOrder), cmp.Compare(a.PartID, b.PartID))
	})
	return out
}

// lateAccount records bikes, wheels, tires, cassettes, spokes and a liner
// inside a tire in any order of effect, as a client would: what the replay
// refuses is not recorded.
type lateAccount struct {
	mountAccount
	r     *rand.Rand
	start time.Time
	p     Projection
	kinds map[string][3]string // type, place in what holds it, place on a bike
}

var lateBikes = []string{"plain", "laid", "mixed"}

func newLateAccount(t *testing.T, seed uint64) *lateAccount {
	t.Helper()
	a := &lateAccount{t: t, r: rand.New(rand.NewPCG(seed, 11)), start: time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC), kinds: map[string][3]string{}}
	a.identity("create", a.start, Target{GearTarget, "plain"}, "bike.road", "")
	a.identity("create", a.start, Target{GearTarget, "laid"}, "bike.road", "bike")
	a.identity("create", a.start, Target{GearTarget, "mixed"}, "bike.mtb", a.pick("", "bike"))
	for n := range 3 {
		for kind, k := range map[string][3]string{"wheel": {"bike.wheel", "", "wheel_front"}, "tire": {"bike.tire", "tire", "tire_front"}} {
			a.kinds[fmt.Sprint(kind, n)] = k
		}
	}
	for n := range 2 {
		a.kinds[fmt.Sprint("cassette", n)] = [3]string{"bike.cassette", "cassette", "drivetrain"}
		a.kinds[fmt.Sprint("spoke", n)] = [3]string{"bike.individual_spoke", "individual_spoke", "individual_spoke_rear"}
	}
	a.kinds["liner"] = [3]string{"bike.tube", "inside", ""}
	for _, id := range a.parts() {
		layout := ""
		if a.kinds[id][0] == "bike.wheel" {
			layout = a.pick("", "bike.wheel")
		}
		a.identity("create", a.start, Target{PartTarget, id}, a.kinds[id][0], layout)
	}
	var err error
	if a.p, err = Replay(a.history); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *lateAccount) pick(s ...string) string { return s[a.r.IntN(len(s))] }

func (a *lateAccount) parts() []string {
	out := make([]string, 0, len(a.kinds))
	for id := range a.kinds {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (a *lateAccount) when() time.Time {
	return a.start.AddDate(0, 0, 1+a.r.IntN(30)).Add(time.Duration(a.r.IntN(3)) * time.Hour)
}

func (a *lateAccount) place(id string) Move {
	m, k := Move{PartID: id}, a.kinds[id]
	switch n := a.r.IntN(8); {
	case n == 0:
	case id == "liner":
		m.ParentID, m.Slot = a.pick("tire0", "tire1", "tire2"), k[1]
	case k[1] == "" || n == 1:
		m.GearID, m.Slot = a.pick(lateBikes...), a.pick(k[2], k[2], "")
		if k[0] == "bike.wheel" && m.Slot != "" {
			m.Slot = a.pick("wheel_front", "wheel_rear")
		}
	default:
		m.ParentID, m.Slot = a.pick("wheel0", "wheel1", "wheel2"), a.pick(k[1], k[1], k[1], "")
	}
	return m
}

// moves places a few parts, now and then in exchange for one that is there.
func (a *lateAccount) moves(at time.Time) []Move {
	var out []Move
	add := func(m Move) {
		if !slices.ContainsFunc(out, func(o Move) bool { return o.PartID == m.PartID }) {
			out = append(out, m)
		}
	}
	if a.r.IntN(8) == 0 {
		// A tire for the wheel that another one replaces.
		for _, s := range a.p.Timeline.Direct {
			if s.Window().Contains(at) && s.GearID != "" && a.kinds[s.PartID][0] == "bike.wheel" && s.Slot != "" {
				add(Move{PartID: a.pick("tire0", "tire1", "tire2"), ParentID: s.PartID, Slot: "tire"})
				if other := a.pick("wheel0", "wheel1", "wheel2"); other != s.PartID {
					add(Move{PartID: other, GearID: s.GearID, Slot: s.Slot})
				}
				return out
			}
		}
	}
	for range 1 + a.r.IntN(2) {
		m := a.place(a.pick(a.parts()...))
		if m.Slot != "" && a.r.IntN(3) > 0 {
			for _, s := range a.p.Timeline.Direct {
				if s.Window().Contains(at) && s.GearID == m.GearID && s.ParentID == m.ParentID && s.Slot == m.Slot && s.PartID != m.PartID {
					add(Move{PartID: s.PartID})
				}
			}
		}
		add(m)
	}
	return out
}

// next proposes an entry. It says "others" for a new mounting, which leaves
// the parts it does not name alone, and "all" for one saved again as it is.
func (a *lateAccount) next() (Operation, string) {
	seq := int64(len(a.history) + 1)
	id := fmt.Sprint("entry", seq)
	at := a.when()
	move := func(at time.Time, moves []Move) Operation {
		return mergeTestOp(a.t, seq, id, at, "move", Target{PartTarget, moves[0].PartID}, Effects{Moves: moves})
	}
	var recorded []Operation
	for _, op := range a.p.Operations {
		if op.Kind == "move" {
			recorded = append(recorded, op)
		}
	}
	n := a.r.IntN(20)
	if n < 10 || len(recorded) == 0 {
		return move(at, a.moves(at)), "others"
	}
	if n == 10 {
		target := Target{PartTarget, a.pick(a.parts()...)}
		return mergeTestOp(a.t, seq, id, at, "status", target, Effects{State: a.pick(StatusRetired, StatusStored)}), ""
	}
	if n == 11 {
		scratch := mountAccount{t: a.t, history: slices.Clone(a.history)}
		if a.r.IntN(2) == 0 {
			scratch.identity("edit", at, Target{GearTarget, "mixed"}, "bike.mtb", a.pick("", "bike"))
		} else {
			scratch.identity("edit", at, Target{PartTarget, "wheel1"}, "bike.wheel", a.pick("", "bike.wheel"))
		}
		return scratch.history[len(scratch.history)-1], ""
	}
	op := recorded[a.r.IntN(len(recorded))]
	e, err := DecodeEffects(op)
	if err != nil {
		a.t.Fatal(err)
	}
	again, keeps := op, ""
	switch n {
	case 12, 13:
		again = mergeTestOp(a.t, seq, id, op.At, "cancel", op.Target, Effects{})
		again.Data = []byte(`{}`)
	case 14, 15:
		again.At = op.At.AddDate(0, 0, a.r.IntN(9)-4)
	case 16:
		i := a.r.IntN(len(e.Moves))
		e.Moves[i] = a.place(e.Moves[i].PartID)
		again = move(op.At, e.Moves)
	case 17:
		i := a.r.IntN(len(e.Moves))
		if e.Moves = slices.Delete(e.Moves, i, i+1); len(e.Moves) == 0 {
			e.Moves = []Move{a.place(op.Target.ID)}
		}
		again = move(op.At, e.Moves)
	default:
		keeps = "all"
	}
	again.ID, again.RequestID, again.Sequence, again.Supersedes, again.Order = id, id, seq, op.ID, 0
	return again, keeps
}

// record adds what a client could propose as long as it can be replayed.
func (a *lateAccount) record(op Operation) bool {
	history := append(slices.Clone(a.history), op)
	if _, err := ActiveOperations(history); err != nil {
		return false
	}
	p, err := Replay(history)
	if err != nil || p.Assembly.Blocked() {
		return false
	}
	a.history, a.p = history, p
	return true
}

// lateHistory is an account after a number of proposed entries.
func lateHistory(t *testing.T, seed uint64, steps int) *lateAccount {
	t.Helper()
	a := newLateAccount(t, seed)
	for range steps {
		op, _ := a.next()
		a.record(op)
	}
	return a
}

// The replay ends exactly the mounts its definition says and refuses only
// contradictions.
func TestMountsFollowTheDefinition(t *testing.T) {
	const accounts, steps = 25, 60
	recorded, refused, yielded := 0, 0, 0
	for seed := range uint64(accounts) {
		a := newLateAccount(t, seed)
		for range steps {
			op, _ := a.next()
			history := append(slices.Clone(a.history), op)
			if _, err := ActiveOperations(history); err != nil {
				continue
			}
			x := newReference(t, history)
			p, err := Replay(history)
			if err != nil {
				refused++
				if _, taken := errors.AsType[*slotConflictError](err); (taken || strings.Contains(err.Error(), "cycle through")) != x.contradiction() {
					t.Fatalf("account %d: %v, contradiction %v\n%s", seed, err, x.contradiction(), journalText(history))
				}
				continue
			}
			if want := x.spans(); x.contradiction() || !slices.Equal(p.Timeline.Direct, want) {
				t.Fatalf("account %d, contradiction %v\n%s got\n%s want\n%s", seed, x.contradiction(), journalText(history), spanText(p.Timeline.Direct), spanText(want))
			}
			checkEnds(t, p)
			if p.Assembly.Blocked() {
				continue
			}
			recorded++
			if x.yielded > 0 {
				yielded++
			}
			a.history, a.p = history, p
		}
	}
	if recorded < accounts*steps/2 || yielded < recorded/4 || refused < accounts {
		t.Errorf("%d entries recorded, %d with parts that yield, %d refused", recorded, yielded, refused)
	}
}

// checkEnds makes sure that no use gets lost: whatever a part loses, an entry
// names the part at that instant or another part holds its place from then on.
// An assembly also leaves when an entry puts one part into it and another one
// to the place on the gear that the first would so take.
func checkEnds(t *testing.T, p Projection) {
	t.Helper()
	at := func(part string, when time.Time) (gear, position string) {
		for _, s := range p.Timeline.Effective {
			if s.PartID == part && s.Window().Contains(when) {
				return s.GearID, s.Position
			}
		}
		return "", ""
	}
	for _, s := range p.Timeline.Direct {
		if s.End.IsZero() || slices.ContainsFunc(p.Operations, func(op Operation) bool {
			moves := p.journal.effects[op.ID].Moves
			return op.At.Equal(s.End) && (slices.ContainsFunc(moves, func(m Move) bool { return m.PartID == s.PartID }) ||
				slices.ContainsFunc(moves, func(m Move) bool { return m.ParentID == s.PartID }) &&
					slices.ContainsFunc(moves, func(m Move) bool { return m.GearID != "" && m.GearID == s.GearID && m.Slot != s.Slot }))
		}) {
			continue
		}
		gear, position := at(s.PartID, s.End.Add(-time.Nanosecond))
		if !slices.ContainsFunc(p.Timeline.Direct, func(o DirectSpan) bool {
			if o.PartID == s.PartID || !o.Window().Contains(s.End) && !o.Start.Equal(s.End) {
				return false
			}
			if o.GearID == s.GearID && o.ParentID == s.ParentID && o.Slot == s.Slot {
				return true
			}
			onGear, there := at(o.PartID, s.End)
			return gear != "" && onGear == gear && there == position
		}) {
			t.Fatalf("nothing takes the place of %+v\n%s%s", s, journalText(p.Operations), spanText(p.Timeline.Direct))
		}
	}
}

// What counts is the live entries and when they took effect. Recorded anew
// under other names and in any order, a history gives the same mounts: a
// cancelled entry was never there, a corrected one always as it is now.
func TestRecordingOrderDoesNotMatter(t *testing.T) {
	const accounts, orders = 40, 4
	corrected := 0
	for seed := range uint64(accounts) {
		a := lateHistory(t, seed, 60)
		corrected += len(a.history) - len(a.p.Operations)
		for n := range orders {
			history := slices.Clone(a.p.Operations)
			a.r.Shuffle(len(history), func(i, j int) { history[i], history[j] = history[j], history[i] })
			// Entries of one instant keep the order they have there.
			rank := map[time.Time]int{}
			byInstant := map[time.Time][]Operation{}
			for _, op := range a.p.Operations {
				byInstant[op.At] = append(byInstant[op.At], op)
			}
			for i, op := range history {
				history[i] = byInstant[op.At][rank[op.At]]
				rank[op.At]++
				history[i].ID, history[i].RequestID = fmt.Sprint("new", n, "-", i), fmt.Sprint("new", n, "-", i)
				history[i].Sequence, history[i].Order = int64(i+1), 0
				history[i].Supersedes, history[i].BeforeID = "", ""
			}
			p, err := Replay(history)
			if err != nil {
				t.Fatalf("account %d: %v\n%s", seed, err, journalText(history))
			}
			if !slices.Equal(p.Timeline.Direct, a.p.Timeline.Direct) || !slices.Equal(p.Timeline.Effective, a.p.Timeline.Effective) {
				t.Fatalf("account %d\n%s got\n%s want\n%s", seed, journalText(history), spanText(p.Timeline.Direct), spanText(a.p.Timeline.Direct))
			}
		}
	}
	if corrected < 5*accounts {
		t.Errorf("only %d entries corrected or cancelled", corrected)
	}
}

// Saving an entry as it is changes nothing and asks nothing, also when it
// names a record that was merged since.
func TestSavingAnEntryUnchangedChangesNothing(t *testing.T) {
	const accounts = 20
	saved, merged := 0, 0
	for seed := range uint64(accounts) {
		a := lateHistory(t, seed, 40)
		for _, pair := range [][2]Target{{}, {{GearTarget, "plain"}, {GearTarget, "laid"}}, {{PartTarget, "wheel0"}, {PartTarget, "wheel1"}}, {{PartTarget, "tire0"}, {PartTarget, "tire1"}}} {
			history, p := a.history, a.p
			rename := func(string, id string) string { return id }
			if source := pair[0]; source != (Target{}) {
				seq := int64(len(history) + 1)
				history = append(slices.Clone(history), mergeTestOp(t, seq, "merge", a.start.AddDate(0, 0, 60), "merge", source, Effects{Merge: &Merge{PrimaryID: pair[1].ID}}))
				var err error
				if p, err = Replay(history); err != nil {
					continue
				}
				merged++
				rename = func(kind, id string) string {
					if source == (Target{kind, id}) {
						return pair[1].ID
					}
					return id
				}
			}
			for _, op := range p.Operations {
				if op.Kind != "move" {
					continue
				}
				e, err := DecodeEffects(op)
				if err != nil {
					t.Fatal(err)
				}
				moves := make([]Move, len(e.Moves))
				for i, m := range e.Moves {
					m.PartID, m.ParentID, m.GearID = rename(PartTarget, m.PartID), rename(PartTarget, m.ParentID), rename(GearTarget, m.GearID)
					moves[i] = m
				}
				again := mergeTestOp(t, int64(len(history)+1), "again", op.At, "move", Target{PartTarget, moves[0].PartID}, Effects{Moves: moves})
				again.Supersedes = op.ID
				got, err := Replay(append(slices.Clone(history), again))
				if err == nil {
					err = got.CheckPlaces(got, []Operation{again}, PlannedEntries{})
				}
				if err != nil {
					t.Fatalf("account %d, %s: %v\n%s", seed, op.ID, err, journalText(history))
				}
				if !slices.Equal(got.Timeline.Direct, p.Timeline.Direct) {
					t.Fatalf("account %d, %s\n%s got\n%s want\n%s", seed, op.ID, journalText(history), spanText(got.Timeline.Direct), spanText(p.Timeline.Direct))
				}
				saved++
			}
		}
	}
	if saved < 20*accounts || merged < accounts {
		t.Errorf("only %d entries saved, %d merges", saved, merged)
	}
}

// A new entry leaves every part it does not name where it is at that time.
func TestNewEntryTakesNoPlaceUnasked(t *testing.T) {
	const accounts = 20
	accepted, refused := 0, 0
	for seed := range uint64(accounts) {
		a := lateHistory(t, seed, 30)
		for range 30 {
			op, keeps := a.next()
			if keeps != "others" {
				continue
			}
			p, err := Replay(append(slices.Clone(a.history), op))
			if err != nil {
				continue
			}
			e, err := DecodeEffects(op)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(p.Operations, func(o Operation) bool { return o.ID == op.ID })
			order := p.Operations[i].Order
			taken := slices.ContainsFunc(p.Timeline.Direct, func(s DirectSpan) bool {
				return s.End.Equal(op.At) && s.EndOrder == order && !slices.ContainsFunc(e.Moves, func(m Move) bool { return m.PartID == s.PartID })
			})
			err = p.CheckPlaces(p, []Operation{op}, PlannedEntries{})
			if _, named := errors.AsType[*ContradictionError](err); taken != (err != nil) || taken != named {
				t.Fatalf("account %d, takes a place %v: %v\n%s%s", seed, taken, err, journalText(append(a.history, op)), spanText(p.Timeline.Direct))
			}
			if taken {
				refused++
			} else {
				accepted++
			}
		}
	}
	if accepted < 5*accounts || refused < accounts/4 {
		t.Errorf("%d entries accepted, %d refused", accepted, refused)
	}
}

// statedMounting proposes a mounting with its period, or other limits for a
// recorded one.
func (a *lateAccount) statedMounting() (Mounting, bool) {
	var m Mounting
	if recorded := a.p.Timeline.Direct; a.r.IntN(2) == 0 && len(recorded) > 0 {
		s := recorded[a.r.IntN(len(recorded))]
		m = Mounting{PartID: s.PartID, Start: s.Start, GearID: s.GearID, ParentID: s.ParentID, Slot: s.Slot, From: s.Start.AddDate(0, 0, a.r.IntN(7)-3), Until: s.End, Separate: a.r.IntN(3) == 0}
		if s.Start.Equal(s.End) {
			return m, false
		}
	} else {
		to := a.place(a.pick(a.parts()...))
		m = Mounting{PartID: to.PartID, GearID: to.GearID, ParentID: to.ParentID, Slot: to.Slot, From: a.when()}
		if a.r.IntN(3) > 0 {
			m.Until = m.From.AddDate(0, 0, 1+a.r.IntN(8))
		}
	}
	return m, (m.GearID != "" || m.ParentID != "") && (m.Until.IsZero() || m.From.Before(m.Until))
}

// The entries planned for a stated mounting are taken where every part ends up
// as planned. A part that one of them takes off although the plan neither says
// so nor asks about it is a reason to refuse them.
func TestStatedMountingTakesNoPlaceUnasked(t *testing.T) {
	const accounts, mountings = 30, 40
	taken, refused := 0, 0
	for seed := range uint64(accounts) {
		a := lateHistory(t, seed, 30)
		for range mountings {
			m, ok := a.statedMounting()
			if !ok {
				continue
			}
			changes, findings, err := a.p.PlanMountings(a.history, []Mounting{m}, a.start.AddDate(0, 0, 90))
			if err != nil || len(changes) == 0 {
				continue
			}
			history := slices.Clone(a.history)
			plan := PlannedEntries{IDs: map[string]bool{}, Asked: map[string]bool{}, Recorded: a.p.Timeline}
			for i, c := range changes {
				op := Operation{ID: fmt.Sprint("planned", i), RequestID: "plan", Sequence: int64(len(history) + 1), At: c.At, Kind: c.Kind, Version: 1, Source: "manual",
					Target: Target{PartTarget, c.PartID}, Data: c.Data, Supersedes: c.Supersedes, BeforeID: c.BeforeID}
				history, plan.IDs[op.ID] = append(history, op), true
			}
			for _, f := range findings {
				plan.Asked[f.PartID], plan.Asked[f.Other] = true, true
			}
			p, err := Replay(history)
			if err != nil {
				continue
			}
			x := newMountingPlan(a.p)
			if err := x.state(a.p, m); err != nil {
				t.Fatal(err)
			}
			got := joinedSpans(p.Timeline.Direct)
			asPlanned := func(part string) bool { return slices.EqualFunc(joinMounts(x.spans(part)), got[part], mountSpan.equal) }
			unasked := ""
			for _, d := range p.Assembly.displaced {
				if plan.IDs[d.change] && !plan.Asked[d.part] && !asPlanned(d.part) {
					unasked = d.part
				}
			}
			err = p.CheckPlaces(p, history[len(a.history):], plan)
			if whole := !slices.ContainsFunc(a.parts(), func(id string) bool { return !asPlanned(id) }); whole && err != nil || unasked != "" && err == nil {
				t.Fatalf("account %d, %+v takes off %q: %v\n%s%s", seed, m, unasked, err, journalText(history), spanText(p.Timeline.Direct))
			}
			if taken++; unasked != "" {
				refused++
			}
		}
	}
	if taken < 10*accounts || refused == 0 {
		t.Errorf("%d mountings planned, %d of them refused", taken, refused)
	}
}

func journalText(history []Operation) string {
	var s strings.Builder
	for _, op := range history {
		e, _ := DecodeEffects(op)
		if op.Kind == "create" && (e.Identity == nil || e.Identity.Definition.Template == nil) {
			continue
		}
		fmt.Fprintf(&s, "  %s %s %s %s", op.ID, op.At.Format("01-02 15h"), op.Kind, op.Target.ID)
		if op.Supersedes != "" {
			fmt.Fprintf(&s, " for %s", op.Supersedes)
		}
		if e.Identity != nil {
			fmt.Fprintf(&s, " layout %v", e.Identity.Definition.Template != nil)
		}
		for _, m := range e.Moves {
			fmt.Fprintf(&s, " [%s: %s%s/%s]", m.PartID, m.GearID, m.ParentID, m.Slot)
		}
		s.WriteString("\n")
	}
	return s.String()
}

func spanText(spans []DirectSpan) string {
	var s strings.Builder
	for _, d := range spans {
		end := "open"
		if !d.End.IsZero() {
			end = d.End.Format("01-02 15h")
		}
		fmt.Fprintf(&s, "  %s: %s%s/%s %s to %s\n", d.PartID, d.GearID, d.ParentID, d.Slot, d.Start.Format("01-02 15h"), end)
	}
	return s.String()
}
