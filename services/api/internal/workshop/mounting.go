package workshop

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Mounting states where a part really was from From until Until, the start
// of its successor included. Start names the recorded mounting it corrects;
// without one it is a mounting nobody recorded so far. A zero Until leaves
// the end open, up to the next recorded mounting that needs the part or its
// position.
type Mounting struct {
	PartID       string
	Start        time.Time
	GearID       string
	ParentID     string
	Slot         string
	BikePosition string `json:"bikePosition,omitempty"`
	// With "precision", From dates the side, not the physical attachment.
	PositionReason string `json:"positionReason,omitempty"`
	From           time.Time
	Until          time.Time
	// Separate keeps the other part of a swap where it is recorded, so that a
	// shortened mounting leaves a real gap. Otherwise the swap moves as one.
	Separate bool
}

// Codes of the findings of PlanMountings.
const (
	// MountingOverlap: a recorded mounting has to yield to the stated one, or
	// the stated one ends where the recorded one begins. The user confirms it.
	MountingOverlap = "mountOverlap"
	// MountingCovered: nothing would remain of the recorded mounting.
	MountingCovered = "mountCovered"
	// MountingInAssembly: the part came to the gear with the assembly it
	// sits in, whose own mounting has to be corrected.
	MountingInAssembly = "mountInAssembly"
	// MountingWithWork: the entry records more than mounts, such as assembly
	// work, and has to be corrected itself.
	MountingWithWork = "mountWithWork"
	// A crank exchange can only move together with its other entries.
	MountingCrankGroup = "bikeCrankGroup"
	// MountingRetired and MountingConsumed: the part itself or the assembly
	// it would sit in was out of use during [Start, End).
	MountingRetired  = "mountRetired"
	MountingConsumed = "mountConsumed"
)

// MountingFinding concerns the recorded mounting [Start, End) of Other.
// Later marks one that begins after the stated mounting.
type MountingFinding struct {
	Code        string
	PartID      string
	Other       string
	Start, End  time.Time
	Later       bool
	OperationID string
}

func (f MountingFinding) Confirmable() bool { return f.Code == MountingOverlap }

// PlannedChange is one entry that brings the journal to the stated mountings.
type PlannedChange struct {
	Kind       string
	At         time.Time
	PartID     string
	Data       json.RawMessage
	Supersedes string
	BeforeID   string
}

type mountPlace struct{ gear, parent, slot, position, reason string }

func (p mountPlace) free() bool { return p.gear == "" && p.parent == "" }

func (p mountPlace) sameSlot(other mountPlace) bool {
	return p.gear == other.gear && p.parent == other.parent && p.slot == other.slot
}

func (p mountPlace) move(part string) Move {
	return Move{PartID: part, GearID: p.gear, ParentID: p.parent, Slot: p.slot, BikePosition: p.position, PositionReason: p.reason}
}

// mountEvent is one move of one part as an entry records it.
type mountEvent struct {
	at     time.Time
	change string // operation, or a change of the takeover baseline
	place  mountPlace
}

type mountSpan struct {
	place      mountPlace
	start, end time.Time
	functions  []any
	exclusive  bool
	// Dated sides are separate journal entries within the physical mount.
	sides   []mountedSide
	storage bool
	// released marks an end that follows from an assembly that brings another
	// part to the position.
	released bool
}

func (s mountSpan) window() Window { return Window{s.start, s.end} }

func (s mountSpan) equal(o mountSpan) bool {
	return s.place == o.place && s.start.Equal(o.start) && s.end.Equal(o.end) && slices.Equal(s.sides, o.sides)
}

type mountingPlan struct {
	recorded, desired map[string][]mountSpan
	events            map[string][]mountEvent
	baseline          []time.Time // instants of what the takeover found
	entries           map[string]Operation
	effects           map[string]Effects
	exclusive         map[string]bool // parts that ever filled a position alone
	p                 Projection
	touched           []string
	fixed             map[string]bool // parts entered with the ends they have now
	precisions        []plannedMove
	// apart separates leaving a place from taking the next one.
	apart    bool
	findings []MountingFinding
}

var errInvalidMounting = errors.New("invalid mounting")

// PlanMountings compares the stated mountings with the recorded history and
// returns the corrections that make the two agree. Recorded entries are
// corrected themselves; only what the takeover found is answered by a new
// entry at the same instant. The result still has to be replayed.
func (p Projection) PlanMountings(history []Operation, stated []Mounting, now time.Time) ([]PlannedChange, []MountingFinding, error) {
	x := newMountingPlan(p)
	for _, m := range stated {
		m.From, m.Until, m.Start = m.From.UTC(), m.Until.UTC(), m.Start.UTC()
		if err := x.state(p, m); err != nil {
			return nil, nil, p.nameEntries(contradiction(err, x.latest(m)))
		}
	}
	x.checkSides()
	x.outOfUse(p.Lifecycle)
	if x.blocked() {
		return nil, x.findings, nil
	}
	changes, err := x.verified(history, now)
	if err != nil {
		return nil, nil, err
	}
	if x.blocked() {
		return nil, x.findings, nil
	}
	return changes, x.findings, nil
}

// latest is the entry that last moved the part by the start of a mounting, or
// else its first one.
func (x *mountingPlan) latest(m Mounting) ContradictingEntry {
	entry := ContradictingEntry{Target: Target{PartTarget, m.PartID}}
	start := m.Start
	if start.IsZero() {
		start = m.From
	}
	for i, e := range x.events[m.PartID] {
		if i == 0 || !e.at.After(start) {
			entry.OperationID, entry.at = x.entries[e.change].ID, e.at
		}
	}
	return entry
}

// outOfUse returns the first period in the window during which a part cannot
// be mounted, or cannot take another one in as its parent. It follows
// checkMount: an assembly retired later may retain its children.
func (l Lifecycle) outOfUse(id string, in Window, parent bool) (string, Window, bool) {
	history := l.statuses[Target{PartTarget, id}]
	for i, c := range history {
		if c.State != StatusConsumed && c.State != StatusRetired || parent && c.State == StatusRetired && c.At.After(in.Start) {
			continue
		}
		w := Window{Start: c.At}
		if i+1 < len(history) {
			w.End = history[i+1].At
		}
		if !w.Start.Equal(w.End) && w.Overlaps(in) {
			return c.State, w, true
		}
	}
	return "", Window{}, false
}

// outOfUse looks for changed mountings during which the part or its assembly
// was retired or used up. Neighbours that move along are checked as well.
func (x *mountingPlan) outOfUse(l Lifecycle) {
	for _, part := range x.touched {
		for _, s := range x.desired[part] {
			if slices.ContainsFunc(x.recorded[part], func(r mountSpan) bool { return r.place == s.place && r.window().Clip(s.window()) == s.window() }) {
				continue
			}
			for _, id := range []string{part, s.place.parent} {
				if state, w, ok := l.outOfUse(id, s.window(), id != part); ok {
					code := MountingRetired
					if state == StatusConsumed {
						code = MountingConsumed
					}
					x.findings = append(x.findings, MountingFinding{Code: code, PartID: part, Other: id, Start: w.Start, End: w.End})
				}
			}
		}
	}
}

// verified compiles the entries and replays them. A mounting lasts until an
// entry gives its place away, so a corrected entry can shift the end of one
// nobody spoke of. Such a part is then taken off where it left until now.
func (x *mountingPlan) verified(history []Operation, now time.Time) ([]PlannedChange, error) {
	findings := x.findings
	first, err := x.compile(now)
	if err != nil || x.blocked() || len(first) == 0 {
		return first, err
	}
	planned := x.findings
	var unresolved []string
	for changes := first; ; {
		shifted, same := x.shifted(history, changes)
		if same {
			return changes, nil
		}
		if !x.apart && len(x.fixed) == 0 {
			unresolved = shifted
		}
		known := len(x.fixed)
		for _, part := range shifted {
			x.fixed[part] = true
		}
		if len(x.fixed) == known {
			if x.apart {
				break
			}
			// Several parts trade places at one instant: all leave first.
			x.apart = true
		}
		x.findings = slices.Clone(findings)
		if changes, err = x.compile(now); err != nil || x.blocked() {
			return nil, err
		}
	}
	// Something else stands against the change. The replay of the whole
	// request names it.
	x.findings = planned
	x.checkUnresolvedPositions(unresolved)
	return first, nil
}

const plannedRequest = "planned"

// shifted replays the history with the planned entries and lists the parts
// that are not mounted as desired then. It reports true when all are, and none
// when the entries cannot be replayed.
func (x *mountingPlan) shifted(history []Operation, changes []PlannedChange) (parts []string, same bool) {
	next := slices.Clone(history)
	var sequence int64
	for _, op := range history {
		sequence = max(sequence, op.Sequence)
	}
	for i, c := range changes {
		next = append(next, Operation{ID: fmt.Sprintf("planned:%d", i), RequestID: plannedRequest, Sequence: sequence + int64(i) + 1, At: c.At, Kind: c.Kind, Version: 1,
			Source: "manual", Target: Target{PartTarget, c.PartID}, Data: c.Data, Supersedes: c.Supersedes, BeforeID: c.BeforeID})
	}
	p, err := replayInventoryAndCare(next)
	if err != nil {
		return nil, false
	}
	result := joinedSpans(p.Timeline.Direct)
	// Parts first mounted by this request have no events to iterate over.
	for _, part := range x.touched {
		if len(x.events[part]) == 0 && !slices.EqualFunc(joinMounts(x.spans(part)), result[part], mountSpan.equal) {
			parts = append(parts, part)
		}
	}
	for part := range x.events {
		if !slices.EqualFunc(joinMounts(x.spans(part)), result[part], mountSpan.equal) {
			parts = append(parts, part)
			continue
		}
		// The replay already took the part off where an entry does.
		if slices.ContainsFunc(p.Operations, func(op Operation) bool {
			return op.RequestID == plannedRequest && slices.ContainsFunc(p.journal.effects[op.ID].Moves, func(m Move) bool {
				return m.PartID == part && m.GearID == "" && m.ParentID == "" && !p.Timeline.AttachedBefore(part, op.At, op.Order)
			})
		}) {
			parts = append(parts, part)
		}
	}
	return parts, len(parts) == 0
}

func (x *mountingPlan) blocked() bool {
	return slices.ContainsFunc(x.findings, func(f MountingFinding) bool { return !f.Confirmable() })
}

// joinedSpans lists the mountings of each part, by start.
func joinedSpans(direct []DirectSpan) map[string][]mountSpan {
	out := map[string][]mountSpan{}
	for _, d := range direct {
		spans := out[d.PartID]
		// Keep an installation lasting zero time until its clarification
		// at the same instant has been read in journal order.
		if n := len(spans); n > 0 && d.ContinuesMount() {
			s := &spans[n-1]
			s.end, s.storage = d.End, d.stored
			s.sides = append(s.sides, mountedSide{d.Start, d.BikePosition, d.PositionReason})
			continue
		}
		place := mountPlace{d.GearID, d.ParentID, d.Slot, d.BikePosition, d.PositionReason}
		out[d.PartID] = append(spans, mountSpan{place: place, start: d.Start, end: d.End, storage: d.stored})
	}
	for part, spans := range out {
		out[part] = joinMounts(spans)
	}
	return out
}

// joinMounts joins mountings without a gap at the same place, as when two
// entries at one instant take a part off and back on.
func joinMounts(spans []mountSpan) []mountSpan {
	var out []mountSpan
	for _, s := range spans {
		if s.start.Equal(s.end) {
			// A temporary holder can be the last stop before storage.
			if n := len(out); s.storage && n > 0 && out[n-1].end.Equal(s.start) {
				out[n-1].storage = true
			}
			continue
		}
		if n := len(out); n > 0 && out[n-1].place == s.place && out[n-1].end.Equal(s.start) &&
			!out[n-1].storage && s.place.reason == "" && len(out[n-1].sides) == 0 && len(s.sides) == 0 {
			out[n-1].end, out[n-1].storage = s.end, s.storage
			continue
		}
		out = append(out, s)
	}
	return out
}

func newMountingPlan(p Projection) *mountingPlan {
	x := &mountingPlan{recorded: map[string][]mountSpan{}, desired: map[string][]mountSpan{}, events: map[string][]mountEvent{},
		entries: map[string]Operation{}, effects: p.journal.effects, exclusive: map[string]bool{}, fixed: map[string]bool{}, p: p}
	x.indexMounts()
	record := func(id string, at time.Time, moves []Move) {
		for _, m := range moves {
			place := mountPlace{x.current(GearTarget, m.GearID), x.current(PartTarget, m.ParentID), m.Slot, m.BikePosition, m.PositionReason}
			if place.free() {
				place = mountPlace{}
			}
			part := x.current(PartTarget, m.PartID)
			x.events[part] = append(x.events[part], mountEvent{at.UTC(), id, place})
		}
	}
	if p.Legacy != nil {
		for _, c := range p.Legacy.Baseline {
			record(c.ID, c.At, c.Moves)
			x.baseline = append(x.baseline, c.At.UTC())
		}
	}
	for _, op := range p.Operations {
		if moves := x.effects[op.ID].Moves; len(moves) > 0 {
			x.entries[op.ID] = op
			record(op.ID, op.At, moves)
		}
	}
	for _, events := range x.events {
		slices.SortStableFunc(events, func(a, b mountEvent) int { return a.at.Compare(b.at) })
	}
	return x
}

// Capacity and explicit storage removals belong to the moves at the
// boundaries of a physical attachment.
func (x *mountingPlan) indexMounts() {
	placements := map[partInstant]*Move{}
	storage := map[partInstant]bool{}
	for _, c := range x.p.Changes {
		for j := range c.Moves {
			m := &c.Moves[j]
			placements[partInstant{m.PartID, c.At}] = m
			if m.PositionReason == "storage" {
				storage[partInstant{m.PartID, c.At}] = true
			}
			x.exclusive[m.PartID] = x.exclusive[m.PartID] || m.Exclusive
		}
	}
	x.recorded = joinedSpans(x.p.Timeline.Direct)
	for part, spans := range x.recorded {
		for i := range spans {
			if placement := placements[partInstant{part, spans[i].start}]; placement != nil {
				spans[i].exclusive = placement.Exclusive
				spans[i].functions = placement.RemoteFunctions
			}
			spans[i].storage = storage[partInstant{part, spans[i].end}]
		}
	}
}

// current follows merges to the record that holds the history today.
func (x *mountingPlan) current(kind, id string) string {
	return x.p.current(Target{kind, id}).ID
}

func (x *mountingPlan) spans(part string) []mountSpan {
	if slices.Contains(x.touched, part) {
		return x.desired[part]
	}
	return x.recorded[part]
}

func (x *mountingPlan) replace(part string, spans []mountSpan) {
	if !slices.Contains(x.touched, part) {
		x.touched = append(x.touched, part)
	}
	slices.SortFunc(spans, func(a, b mountSpan) int { return a.start.Compare(b.start) })
	x.desired[part] = spans
}

// state applies one stated mounting to the desired history.
func (x *mountingPlan) state(p Projection, m Mounting) error {
	place := mountPlace{m.GearID, m.ParentID, m.Slot, m.BikePosition, m.PositionReason}
	if m.PartID == "" || m.From.IsZero() || (m.GearID == "") == (m.ParentID == "") || m.ParentID == m.PartID ||
		!m.Until.IsZero() && !m.From.Before(m.Until) {
		return errInvalidMounting
	}
	own := slices.Clone(x.spans(m.PartID))
	if m.PositionReason == "precision" {
		return x.precise(m, place, own)
	}
	var was mountSpan
	if !m.Start.IsZero() {
		i := slices.IndexFunc(own, func(s mountSpan) bool { return s.window().Contains(m.Start) })
		if i < 0 {
			return errInvalidMounting
		}
		if !own[i].start.Equal(m.Start) {
			x.findings = append(x.findings, MountingFinding{Code: MountingInAssembly, PartID: m.PartID, Other: cmp.Or(own[i].place.parent, m.PartID), Start: own[i].start, End: own[i].end})
			return nil
		}
		was = own[i]
		// A position documented later belongs to the same mounting.
		n := i + 1
		for ; n < len(own) && own[n].start.Equal(was.end) && own[n].place.gear == was.place.gear && own[n].place.parent == was.place.parent && was.place.slot == "" &&
			!x.bikeMount(m.PartID, was) && !x.bikeMount(m.PartID, own[n]); n++ {
			was.end, was.place.slot, was.exclusive = own[n].end, own[n].place.slot, own[n].exclusive
		}
		own = slices.Delete(own, i, n)
	}
	next, err := was.corrected(m, place)
	if err != nil {
		return err
	}
	x.replace(m.PartID, own)
	if !m.Start.IsZero() && !m.Separate && !x.bikeMount(m.PartID, was) && !x.bikeMount(m.PartID, next) {
		x.moveSwap(m, was, next)
	}
	if !x.blocked() {
		x.settle(p, m, next)
	}
	return nil
}

// moveSwap moves the other side of a swap along with the boundary of the
// corrected mounting.
func (x *mountingPlan) moveSwap(m Mounting, was, next mountSpan) {
	if !next.start.Equal(was.start) {
		x.edit(m, was.place, next.place, func(s *mountSpan) bool {
			if !s.end.Equal(was.start) {
				return false
			}
			s.end, s.released = next.start, false
			return true
		})
	}
	if !was.end.IsZero() && !next.end.IsZero() && !next.end.Equal(was.end) {
		x.edit(m, was.place, next.place, func(s *mountSpan) bool {
			if !s.start.Equal(was.end) {
				return false
			}
			s.start = next.end
			return true
		})
	}
}

// edit changes the mountings that meet the corrected one at a boundary: the
// part's own and, where the position stays, those of other parts there.
func (x *mountingPlan) edit(m Mounting, was, place mountPlace, change func(*mountSpan) bool) {
	for _, part := range x.meeting(m.PartID, place) {
		if part != m.PartID && was != place {
			continue
		}
		spans := slices.Clone(x.spans(part))
		changed := false
		for i := range spans {
			before := spans[i]
			if part != m.PartID && before.place != place || x.bikeMount(part, before) || !change(&spans[i]) {
				continue
			}
			if x.grownIntoOther(m, part, before, spans, i) {
				spans[i] = before
				continue
			}
			changed = true
			if !spans[i].end.IsZero() && !spans[i].start.Before(spans[i].end) {
				x.findings = append(x.findings, MountingFinding{Code: MountingCovered, PartID: m.PartID, Other: part, Start: before.start, End: before.end})
				return
			}
		}
		if changed {
			x.replace(part, spans)
		}
	}
}

// grownIntoOther reports whether a mounting that follows the swap would run
// into a third one. It then stays as recorded.
func (x *mountingPlan) grownIntoOther(m Mounting, part string, before mountSpan, spans []mountSpan, i int) bool {
	grown := Window{spans[i].start, before.start}
	if spans[i].start.Equal(before.start) {
		grown = Window{before.end, spans[i].end}
	}
	if before.end.IsZero() && spans[i].start.Equal(before.start) || !grown.End.IsZero() && !grown.Start.Before(grown.End) {
		return false
	}
	for _, other := range x.meeting(part, before.place) {
		for k, s := range x.spans(other) {
			if other == part && k == i || other != part && (!s.place.sameSlot(before.place) || !s.exclusive && !before.exclusive) {
				continue
			}
			if grown.Overlaps(s.window()) {
				return true
			}
		}
	}
	return false
}

// meeting lists the part itself and every part ever recorded at the place.
func (x *mountingPlan) meeting(part string, place mountPlace) []string {
	parts := []string{part}
	for other := range x.recorded {
		if other != part && place.slot != "" && slices.ContainsFunc(x.spans(other), func(s mountSpan) bool { return s.place.sameSlot(place) }) {
			parts = append(parts, other)
		}
	}
	for _, other := range x.touched {
		if !slices.Contains(parts, other) && place.slot != "" && slices.ContainsFunc(x.desired[other], func(s mountSpan) bool { return s.place.sameSlot(place) }) {
			parts = append(parts, other)
		}
	}
	slices.Sort(parts[1:])
	return parts
}

// settle fits the mounting between the others: it ends where a later one
// begins, and an earlier one ends where it begins, to resume behind a
// stated end. Every such effect is a finding to confirm.
func (x *mountingPlan) settle(p Projection, m Mounting, next mountSpan) {
	parts := x.meeting(m.PartID, next.place)
	conflicts := func(part string, s mountSpan) bool {
		return part == m.PartID || s.place.sameSlot(next.place) && (s.exclusive || next.exclusive)
	}
	stated := next.end
	later := MountingFinding{}
	clip := func(other string, s mountSpan) {
		if s.start.After(next.start) && next.window().Contains(s.start) {
			next.end = s.start
			later = MountingFinding{Code: MountingOverlap, PartID: m.PartID, Other: other, Start: s.start, End: s.end, Later: true}
		}
	}
	for _, part := range parts {
		for _, s := range x.spans(part) {
			if conflicts(part, s) {
				clip(part, s)
			}
		}
	}
	// A part inside an assembly can take the same position of the gear.
	if next.place.gear != "" && next.place.slot != "" {
		for _, e := range p.Timeline.Effective {
			if e.PartID == m.PartID || e.GearID != next.place.gear || e.Position != next.place.slot || !x.exclusive[e.PartID] || slices.Contains(parts, e.PartID) {
				continue
			}
			// A clamp or meter can have an exclusive local slot. Its side
			// on the bike describes use, not a second reservation.
			part := p.DefinitionAt(Target{PartTarget, e.PartID}, e.Start)
			if IsBikeRemotePosition(e.Position) && BikePart(sharedCatalog(), part) == BikeRemote ||
				IsBikeArmPosition(e.Position) && IsPowerMeter(sharedCatalog(), part) {
				continue
			}
			s := mountSpan{start: e.Start, end: e.End}
			if s.window().Contains(next.start) {
				x.findings = append(x.findings, MountingFinding{Code: MountingCovered, PartID: m.PartID, Other: e.PartID, Start: e.Start, End: e.End})
				return
			}
			clip(e.PartID, s)
			next.released = next.released && !s.start.Before(next.end) || s.start.Equal(next.end)
		}
	}
	if later.Code != "" {
		x.findings = append(x.findings, later)
	}
	for _, part := range parts {
		spans := slices.Clone(x.spans(part))
		changed := false
		for i := 0; i < len(spans); i++ {
			s := spans[i]
			if !conflicts(part, s) || !s.window().Contains(next.start) {
				continue
			}
			f := MountingFinding{Code: MountingOverlap, PartID: m.PartID, Other: part, Start: s.start, End: s.end}
			if s.start.Equal(next.start) {
				f.Code = MountingCovered
				x.findings = append(x.findings, f)
				return
			}
			x.findings = append(x.findings, f)
			changed = true
			spans[i].end, spans[i].released = next.start, false
			if !stated.IsZero() && next.end.Equal(stated) && (s.end.IsZero() || next.end.Before(s.end)) {
				s.start = next.end
				// Resuming after a temporary installation is a new attachment.
				// Resolve its selection at the return, not at the original start.
				s.functions = nil
				spans = append(spans, s)
				break
			}
		}
		if changed {
			x.replace(part, spans)
		}
	}
	x.replace(m.PartID, append(slices.Clone(x.spans(m.PartID)), next))
}

// stateAt returns the place at an instant and just before it.
func stateAt(spans []mountSpan, at time.Time) (before, after mountPlace) {
	for _, s := range spans {
		if s.start.Before(at) && (s.end.IsZero() || !s.end.Before(at)) {
			before = s.place
		}
		if s.window().Contains(at) {
			after = s.place
		}
	}
	return before, after
}

// correctable reports whether an entry records nothing but mounts of parts
// that still exist under their own name.
func (x *mountingPlan) correctable(id string) bool {
	op, ok := x.entries[id]
	return ok && op.Kind == "move" && x.p.RecordedCrankExchange(id) == "" && len(x.effects[id].Actions) == 0 && x.p.Merges[op.Target] == (Target{}) && !x.containsSide(id)
}

// vacated names the entry by which another part leaves the place at that
// instant and keeps doing so. A mounting there is one change with it, or at
// least follows it.
func (x *mountingPlan) vacated(part string, place mountPlace, at time.Time) string {
	if place.free() {
		return ""
	}
	for _, other := range x.meeting(part, place)[1:] {
		_, now := stateAt(x.recorded[other], at)
		if before, after := stateAt(x.spans(other), at); !before.sameSlot(place) || after.sameSlot(place) || after != now {
			continue
		}
		for _, e := range slices.Backward(x.events[other]) {
			if e.at.Equal(at) {
				return e.change
			}
		}
	}
	return ""
}

// head names the first entry at an instant.
func (x *mountingPlan) head(at time.Time) string {
	first := ""
	for id, op := range x.entries {
		if op.At.Equal(at) && (first == "" || op.Order < x.entries[first].Order) {
			first = id
		}
	}
	return first
}

// passing lists, per part, the instants at which it only passed through a
// place on its way to another one while a stated mounting covers that place.
// Such a stay lasted no time, so the move is entered without it.
func (x *mountingPlan) passing(order []string) map[string][]time.Time {
	out := map[string][]time.Time{}
	entered := slices.Clone(x.touched)
	covered := func(part string, e mountEvent) bool {
		for _, other := range slices.AppendSeq(slices.Clone(entered), maps.Keys(x.recorded)) {
			if other != part && (x.exclusive[part] || x.exclusive[other]) && (slices.Contains(entered, other) || slices.Contains(order, e.change)) &&
				slices.ContainsFunc(x.spans(other), func(s mountSpan) bool {
					return s.place.sameSlot(e.place) && !s.start.After(e.at) && (s.end.IsZero() || !s.end.Before(e.at))
				}) {
				return true
			}
		}
		return false
	}
	for known := -1; known != len(out); {
		known = len(out)
		for part, events := range x.events {
			for _, e := range events {
				if e.place.free() || e.place.slot == "" || !x.correctable(e.change) || slices.ContainsFunc(out[part], e.at.Equal) {
					continue
				}
				if _, after := stateAt(x.spans(part), e.at); after == e.place || !covered(part, e) {
					continue
				}
				out[part] = append(out[part], e.at)
				entered = append(entered, part)
			}
		}
	}
	return out
}

// precedes reports whether one entry comes before another at their instant.
func (x *mountingPlan) precedes(entry, other string) bool {
	return entry != other && x.entries[other].ID != "" && x.entries[entry].Order < x.entries[other].Order
}

// claimed names the first entry that puts another part to a place at that
// instant.
func (x *mountingPlan) claimed(part string, place mountPlace, at time.Time) string {
	first := ""
	if place.free() || place.slot == "" {
		return first
	}
	for other, events := range x.events {
		for _, e := range events {
			if op, ok := x.entries[e.change]; ok && other != part && e.at.Equal(at) && !documentsSide(e.place.reason) && e.place.sameSlot(place) && (first == "" || op.Order < x.entries[first].Order) {
				first = e.change
			}
		}
	}
	return first
}

// unmounts reports whether taking the part off at that instant changes
// anything in the desired history.
func (x *mountingPlan) unmounts(order []string, part string, op Operation) bool {
	before, _ := stateAt(x.spans(part), op.At)
	if !slices.Contains(x.touched, part) {
		return x.p.Timeline.AttachedBefore(part, op.At, op.Order)
	}
	return !before.free() && !x.interrupted(part, before, op.At) || slices.ContainsFunc(x.events[part], func(e mountEvent) bool {
		return e.at.Equal(op.At) && !e.place.free() && (x.entries[e.change].ID == "" || x.entries[e.change].Order < op.Order)
	})
}

// interrupted reports whether the takeover found another part at the place
// at that instant.
func (x *mountingPlan) interrupted(part string, place mountPlace, at time.Time) bool {
	if place.free() || place.slot == "" {
		return false
	}
	for other, events := range x.events {
		if other != part && slices.ContainsFunc(events, func(e mountEvent) bool {
			return e.at.Equal(at) && e.place.sameSlot(place) && x.entries[e.change].ID == ""
		}) {
			return true
		}
	}
	return false
}

type plannedMove struct {
	at     time.Time
	before string // entry it precedes
	with   string // entry it belongs to, if that can be corrected
	last   bool   // follows whatever else is recorded at that instant
	move   Move
}

// compile turns the differences into entries. A recorded entry carries its
// own part to the corrected instant; what else it records stays in place. An
// entry written again has each of its parts checked, which can lead to further
// entries, hence the passes until none is added.
func (x *mountingPlan) compile(now time.Time) ([]PlannedChange, error) {
	findings := x.findings
	var order []string
	for {
		x.findings = slices.Clone(findings)
		known := len(order)
		c := x.compare(order)
		if order = c.order; len(order) == known || x.blocked() {
			return x.entriesFor(c.removed, c.order, c.added, now)
		}
	}
}

type mountingDifference struct {
	order   []string            // entries to write again
	removed map[string][]string // parts taken out of each of them
	added   []plannedMove
}

func (x *mountingPlan) blockedMounting(e mountEvent, part string) {
	code := MountingWithWork
	if x.p.RecordedCrankExchange(e.change) != "" {
		code = MountingCrankGroup
	}
	x.findings = append(x.findings, MountingFinding{Code: code, PartID: part, Other: part, Start: e.at, OperationID: e.change})
}

// compare lists what differs between the recorded and the desired history
// when the given entries are written again.
func (x *mountingPlan) compare(order []string) mountingDifference {
	order = slices.Clone(order)
	removed := map[string][]string{}
	added := slices.Clone(x.precisions)
	parts := slices.Clone(x.touched)
	for _, id := range order {
		for _, m := range x.effects[id].Moves {
			if part := x.current(PartTarget, m.PartID); !slices.Contains(parts, part) {
				parts = append(parts, part)
			}
		}
	}
	for part := range x.fixed {
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	passing := x.passing(order)
	for part := range passing {
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	slices.Sort(parts[len(x.touched):])
	for _, part := range parts {
		desired, recorded := x.spans(part), x.recorded[part]
		var instants []time.Time
		for _, e := range x.events[part] {
			instants = append(instants, e.at)
		}
		instants = append(instants, x.baseline...)
		for _, spans := range [][]mountSpan{desired, recorded} {
			for _, s := range spans {
				instants = append(instants, s.start)
				if !s.end.IsZero() {
					instants = append(instants, s.end)
				}
			}
		}
		slices.SortFunc(instants, time.Time.Compare)
		instants = slices.CompactFunc(instants, time.Time.Equal)
		for _, at := range instants {
			wasBefore, was := stateAt(recorded, at)
			before, want := stateAt(desired, at)
			here := x.physicalEventsAt(part, at)
			// Another part takes over the place before the recorded entry
			// clears it, so there is nothing left to clear.
			next := x.claimed(part, before, at)
			late := before != want && next != "" && len(here) > 0 && here[0].place != before && x.precedes(next, here[0].change)
			late = late || slices.ContainsFunc(passing[part], at.Equal)
			if wasBefore == before && was == want && !late {
				after := before // as the entries that name the part have it
				if len(here) > 0 {
					after = here[len(here)-1].place
				}
				if !x.fixed[part] || after == want {
					continue
				}
			}
			if len(here) > 0 && here[len(here)-1].place == want && !late && (before != want || !x.correctable(here[0].change) && here[0].place != want) {
				continue // already recorded as it should be
			}
			// The takeover baseline precedes every entry at its instant and
			// cannot be corrected, only answered.
			fixed, answered := mountPlace{}, true
			for _, e := range here {
				switch {
				case x.correctable(e.change):
					if !slices.Contains(order, e.change) {
						order = append(order, e.change)
					}
					removed[e.change] = append(removed[e.change], part)
				case x.entries[e.change].ID != "" && (e.place != want || late):
					x.blockedMounting(e, part)
				default:
					fixed, answered = e.place, false
				}
			}
			// Where the takeover found another part, a lasting mounting has to
			// be entered again.
			interrupted := before == want && !want.free() && x.interrupted(part, want, at)
			if !answered && fixed == want || answered && before == want && !interrupted {
				continue
			}
			vacated := x.vacated(part, want, at)
			// Another part takes over the place this one still holds. Unless
			// that is one change with the move, the place is cleared first.
			held := before
			if !answered {
				held = fixed
			}
			if next := x.claimed(part, held, at); (next != "" && next != vacated || x.apart && !held.free() && x.head(at) != "") && !want.free() && held != want && (!answered || !x.interrupted(part, held, at)) {
				if !x.apart && vacated == "" && slices.Contains(removed[next], part) && !x.interrupted(part, want, at) {
					vacated = next
				} else {
					added = append(added, plannedMove{at: at, before: x.head(at), move: Move{PartID: part}},
						plannedMove{at: at, last: true, move: x.moveAt(part, want, at)})
					continue
				}
			}
			if x.correctable(vacated) && !slices.Contains(order, vacated) {
				order = append(order, vacated)
			}
			move := plannedMove{at: at, with: vacated, last: interrupted || x.interrupted(part, want, at) || x.apart && !want.free() || vacated != "" && !x.correctable(vacated), move: x.moveAt(part, want, at)}
			if want.free() {
				if x.interrupted(part, before, at) || slices.ContainsFunc(desired, func(s mountSpan) bool { return s.released && s.end.Equal(at) }) {
					continue
				}
				// Take the part off before its successor comes; ahead of the
				// baseline only the replay can release it.
				if head := x.head(at); next != "" && next == head && slices.Contains(removed[next], part) {
					move.with = next
				} else if next != "" || x.apart {
					move.before = head
				}
			}
			added = append(added, move)
		}
	}
	return mountingDifference{order, removed, added}
}

func (x *mountingPlan) entriesFor(removed map[string][]string, order []string, added []plannedMove, now time.Time) ([]PlannedChange, error) {
	var first, changes, last []PlannedChange
	take := func(match func(plannedMove) bool) []plannedMove {
		var out []plannedMove
		added = slices.DeleteFunc(added, func(m plannedMove) bool {
			if match(m) {
				out = append(out, m)
				return true
			}
			return false
		})
		return out
	}
	moves := func(list []plannedMove) []Move {
		out := make([]Move, len(list))
		for i, m := range list {
			out[i] = m.move
		}
		return out
	}
	has := func(list []Move, part string) bool {
		return slices.ContainsFunc(list, func(m Move) bool { return m.PartID == part })
	}
	fresh := func(at time.Time, list []Move, before string) (PlannedChange, error) {
		data, err := json.Marshal(Effects{Moves: list})
		return PlannedChange{Kind: "move", At: at, PartID: list[0].PartID, Data: data, BeforeID: before}, err
	}

	for _, m := range take(func(m plannedMove) bool { return m.before != "" }) {
		c, err := fresh(m.at, []Move{m.move}, m.before)
		if err != nil {
			return nil, err
		}
		first = append(first, c)
	}
	var free []string
	for _, id := range order {
		op, e := x.entries[id], x.effects[id]
		e.Moves = slices.DeleteFunc(slices.Clone(e.Moves), func(m Move) bool {
			part := x.current(PartTarget, m.PartID)
			return slices.Contains(removed[id], part) || m.GearID == "" && m.ParentID == "" && !x.unmounts(order, part, op)
		})
		for i := range e.Moves {
			e.Moves[i].Positions = nil
		}
		e.Moves = append(e.Moves, moves(take(func(m plannedMove) bool { return m.at.Equal(op.At) && !m.last && (m.with == "" || m.with == id) }))...)
		if len(e.Moves) == 0 {
			free = append(free, id)
			continue
		}
		if !has(e.Moves, op.Target.ID) {
			// The entry belongs to the part that leaves it. The others keep
			// their place in the order of the day under a new entry.
			c, err := fresh(op.At, e.Moves, id)
			if err != nil {
				return nil, err
			}
			first = append(first, c)
			free = append(free, id)
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		changes = append(changes, PlannedChange{Kind: "move", At: op.At, PartID: op.Target.ID, Data: data, Supersedes: id})
	}
	slices.SortStableFunc(added, func(a, b plannedMove) int { return a.at.Compare(b.at) })
	for _, m := range take(func(m plannedMove) bool { return m.last }) {
		c, err := fresh(m.at, []Move{m.move}, "")
		if err != nil {
			return nil, err
		}
		last = append(last, c)
	}
	for len(added) > 0 {
		at := added[0].at
		group := moves(take(func(m plannedMove) bool { return m.at.Equal(at) }))
		carrier := -1
		for i, id := range free {
			op := x.entries[id]
			j := slices.IndexFunc(group, func(m Move) bool { return m.PartID == op.Target.ID })
			if j < 0 {
				continue
			}
			k := slices.IndexFunc(x.effects[id].Moves, func(m Move) bool { return m.PartID == op.Target.ID })
			if was := x.effects[id].Moves[k]; (was.GearID == "" && was.ParentID == "") == (group[j].GearID == "" && group[j].ParentID == "") &&
				(carrier < 0 || op.At.Sub(at).Abs() < x.entries[free[carrier]].At.Sub(at).Abs()) {
				carrier = i
			}
		}
		before := x.beforeSide(at, group)
		if carrier < 0 {
			c, err := fresh(at, group, before)
			if err != nil {
				return nil, err
			}
			changes = append(changes, c)
			continue
		}
		op := x.entries[free[carrier]]
		e := x.effects[op.ID]
		// An activity marked the former instant, not the corrected one.
		e.Moves, e.Anchor = group, nil
		data, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		changes = append(changes, PlannedChange{Kind: "move", At: at, PartID: op.Target.ID, Data: data, Supersedes: op.ID, BeforeID: before})
		free = slices.Delete(free, carrier, carrier+1)
	}
	for _, id := range free {
		op := x.entries[id]
		last = append(last, PlannedChange{Kind: "cancel", At: now.UTC(), PartID: op.Target.ID, Data: json.RawMessage(`{}`), Supersedes: id})
	}
	out := slices.Concat(first, changes, last)
	return out, nil
}
