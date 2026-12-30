package workshop

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Change replaces all listed direct mounts atomically. Order identifies the
// operation's place among other operations at the same instant.
type Change struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Order int64     `json:"order"`
	Moves []Move    `json:"moves"`
}

// Move attaches a part to gear or a parent part. Omit both to detach it.
// A nested Slot is local to its parent and is the default effective position.
// The optional Positions map projects each allowed effective parent position
// to the corresponding slot on the gear.
// Exclusive applies to both the local slot and any projected gear slot.
// BikePosition names the independently checked position on a bike. It
// affects usage, never the slot that the part or its children occupy.
// PositionReason is empty for moves recorded before this distinction.
// Stated has no meaning any more. Recorded entries may still carry it.
type Move struct {
	CrankExchange  string            `json:"crankExchange,omitempty"`
	CrankStorage   bool              `json:"crankStorage,omitempty"`
	PartID         string            `json:"partId"`
	GearID         string            `json:"gearId,omitempty"`
	ParentID       string            `json:"parentId,omitempty"`
	Slot           string            `json:"slot,omitempty"`
	BikePosition   string            `json:"bikePosition,omitempty"`
	PositionReason string            `json:"positionReason,omitempty"`
	CorrectSide    bool              `json:"correctSide,omitempty"`
	Exclusive      bool              `json:"exclusive,omitempty"`
	Stated         bool              `json:"stated,omitempty"`
	Positions      map[string]string `json:"positions,omitempty"`

	// A confirmed empty selection is distinct from an unspecified one.
	RemoteFunctions []any `json:"remoteFunctions,omitzero"`
	// names translates parent positions like Positions, for gear without a
	// recorded layout. They are derived in every replay and claim no slot.
	names map[string]string
	// A local key alone cannot document the side of a shifter.
	shifter     bool
	armPosition string
}

// DirectSpan records a physical attachment over [Start, End). At a boundary
// instant compare the respective order too. A zero End means still attached.
type DirectSpan struct {
	PartID         string    `json:"partId"`
	GearID         string    `json:"gearId,omitempty"`
	ParentID       string    `json:"parentId,omitempty"`
	Slot           string    `json:"slot,omitempty"`
	BikePosition   string    `json:"bikePosition,omitempty"`
	PositionReason string    `json:"positionReason,omitempty"`
	Start          time.Time `json:"start"`
	StartOrder     int64     `json:"startOrder"`
	End            time.Time `json:"end,omitzero"`
	EndOrder       int64     `json:"endOrder,omitempty"`
	// A dated clarification opens a new recorded section of the same mount.
	continuedFrom time.Time
	stored        bool // an explicit storage stop ended this direct attachment
}

// MountedSince dates the physical attachment, including any earlier
// sections whose position had not been documented yet.
func (s DirectSpan) MountedSince() time.Time { return cmp.Or(s.continuedFrom, s.Start) }

// ContinuesMount distinguishes a clarification from a replacement, even
// when the clarification is dated to the very instant of installation.
func (s DirectSpan) ContinuesMount() bool { return !s.continuedFrom.IsZero() }

// ContainsOrder reports the attachment immediately after an ordered change.
func (s DirectSpan) ContainsOrder(at time.Time, order int64) bool {
	return compareBoundary(s.Start, s.StartOrder, at, order) <= 0 &&
		(s.End.IsZero() || compareBoundary(s.End, s.EndOrder, at, order) > 0)
}

// SpansChange reports whether this attachment remains in place across an
// ordered change, including between changes with the same timestamp.
func (s DirectSpan) SpansChange(at time.Time, order int64) bool {
	return compareBoundary(s.Start, s.StartOrder, at, order) < 0 &&
		(s.End.IsZero() || compareBoundary(s.End, s.EndOrder, at, order) > 0)
}

// Span records continuous use at a gear position over [Start, End).
// A zero End means open. Activities observe all changes at their start.
type Span struct {
	PartID   string    `json:"partId"`
	GearID   string    `json:"gearId"`
	Position string    `json:"position,omitempty"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
}

func (s DirectSpan) Window() Window { return Window{s.Start, s.End} }

func (s Span) Window() Window { return Window{s.Start, s.End} }

// Timeline lists physical mounts and their effective connections to gear.
type Timeline struct {
	Direct    []DirectSpan `json:"direct"`
	Effective []Span       `json:"effective"`
	// Activities see only the final state at an instant. Retain the effect
	// of ordered changes that may otherwise disappear with zero-length spans.
	boundaries map[partInstant]mountBoundary
}

type partInstant struct {
	part string
	at   time.Time
}

type mountBoundary uint8

const (
	documentPosition mountBoundary = iota + 1
	newMount
	interruptMount
)

// A real interruption at an instant takes precedence over any further
// descriptions of the mounting at that same instant.
func (t *Timeline) recordBoundary(part string, at time.Time, kind mountBoundary) {
	if t.boundaries == nil {
		t.boundaries = make(map[partInstant]mountBoundary)
	}
	key := partInstant{part, at}
	t.boundaries[key] = max(t.boundaries[key], kind)
}

// ContinuesAt applies the recorded reason at a boundary on the same gear.
// Only entries without an explicit decision use the legacy place comparison.
func (t Timeline) ContinuesAt(part string, at time.Time, legacy bool) bool {
	switch t.boundaries[partInstant{part, at.UTC()}] {
	case documentPosition:
		return true
	case newMount, interruptMount:
		return false
	}
	return legacy
}

// BuildTimeline replays the current versions of one account's changes. The
// caller verifies ownership and existence. A parent without a mount is in
// storage. Times are returned in UTC, sorted by start, order and part ID.
func BuildTimeline(changes []Change) (Timeline, error) {
	ordered := slices.Clone(changes)
	for i := range ordered {
		ordered[i].At = ordered[i].At.UTC()
	}
	slices.SortFunc(ordered, func(a, b Change) int {
		return cmp.Or(compareBoundary(a.At, a.Order, b.At, b.Order), cmp.Compare(a.ID, b.ID))
	})

	var timeline Timeline
	seen := make(map[string]bool, len(ordered))
	graph := mountGraph{parts: make(map[string]*mount), slots: make(map[mountSlot]*mount)}
	for i, change := range ordered {
		if change.ID == "" || change.At.IsZero() {
			return Timeline{}, fmt.Errorf("change %q requires an ID and time", change.ID)
		}
		if seen[change.ID] {
			return Timeline{}, fmt.Errorf("duplicate change %q", change.ID)
		}
		seen[change.ID] = true
		if i > 0 && change.At.Equal(ordered[i-1].At) && change.Order == ordered[i-1].Order {
			return Timeline{}, fmt.Errorf("changes %q and %q have the same time and order", ordered[i-1].ID, change.ID)
		}
		if len(change.Moves) > 0 {
			if err := graph.apply(change, &timeline); err != nil {
				return Timeline{}, fmt.Errorf("change %q: %w", change.ID, err)
			}
		}
		if i+1 == len(ordered) || !change.At.Equal(ordered[i+1].At) {
			graph.finishCranks(change.At, &timeline)
		}
	}

	// Ordered moves at the same instant are observable by other operations,
	// but no activity can start between them.
	timeline.Effective = slices.DeleteFunc(timeline.Effective, func(s Span) bool {
		return s.Start.Equal(s.End)
	})
	timeline.Effective = timeline.joinSpans(timeline.Effective)
	slices.SortFunc(timeline.Effective, func(a, b Span) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.PartID, b.PartID))
	})
	slices.SortFunc(timeline.Direct, func(a, b DirectSpan) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.StartOrder, b.StartOrder), cmp.Compare(a.PartID, b.PartID))
	})
	return timeline, nil
}

// FirstMounts tells when each part was first in use: its earliest mounting,
// at gear or in an assembly.
func (t Timeline) FirstMounts() map[string]time.Time {
	first := map[string]time.Time{}
	note := func(part string, at time.Time) {
		if prev, ok := first[part]; !ok || at.Before(prev) {
			first[part] = at
		}
	}
	for _, s := range t.Effective {
		note(s.PartID, s.Start)
	}
	for _, d := range t.Direct {
		note(d.PartID, d.Start)
	}
	return first
}

// joinSpans joins uses without a gap at the same position, as when two
// legacy entries at one instant take a part off and put it back. A recorded
// removal into storage or a change of side interrupts that use.
func (t Timeline) joinSpans(spans []Span) []Span {
	slices.SortFunc(spans, func(a, b Span) int {
		return cmp.Or(cmp.Compare(a.PartID, b.PartID), a.Start.Compare(b.Start))
	})
	out := spans[:0]
	for _, s := range spans {
		if n := len(out); n > 0 && out[n-1].PartID == s.PartID && out[n-1].GearID == s.GearID && out[n-1].Position == s.Position && out[n-1].End.Equal(s.Start) &&
			t.boundaries[partInstant{s.PartID, s.Start}] != interruptMount {
			out[n-1].End = s.End
			continue
		}
		out = append(out, s)
	}
	return out
}

// AttachedBefore reports whether the part is physically attached, to gear
// or a parent part, just before the change at (at, order) takes effect.
// A detach in that change is a real removal only then.
func (t Timeline) AttachedBefore(partID string, at time.Time, order int64) bool {
	for _, d := range t.Direct {
		if d.PartID != partID || compareBoundary(d.Start, d.StartOrder, at, order) >= 0 {
			continue
		}
		if d.End.IsZero() || compareBoundary(d.End, d.EndOrder, at, order) >= 0 {
			return true
		}
	}
	return false
}

type mount struct {
	move               Move
	since              ContradictingEntry // change that brought the part to its place
	direct, effective  int                // indexes of open spans, or -1
	visiting, resolved bool
	gear, position     string
}

type mountSlot struct {
	gear, parent, slot string
}

type mountGraph struct {
	parts      map[string]*mount
	ordered    []*mount // first appearance order for reproducible conflict reporting
	slots      map[mountSlot]*mount
	shared     bool // accepts several parts at an exclusive slot
	stored     []string
	meterSides map[string]string
}

func (g *mountGraph) apply(change Change, t *Timeline) error {
	changed := make(map[string]bool, len(change.Moves))
	for _, m := range change.Moves {
		if changed[m.PartID] {
			return contradiction(fmt.Errorf("part %q moved twice", m.PartID), entryAt(change.At, change.Order, Target{PartTarget, m.PartID}))
		}
		changed[m.PartID] = true
		if err := m.validate(); err != nil {
			return contradiction(fmt.Errorf("part %q: %w", m.PartID, err), entryAt(change.At, change.Order, Target{PartTarget, m.PartID}))
		}
		p := g.parts[m.PartID]
		if p == nil {
			p = &mount{direct: -1, effective: -1}
			g.parts[m.PartID] = p
			g.ordered = append(g.ordered, p)
		}
		g.noteCrankMove(p.move, m)
		p.replace(m, change, t)
	}

	// A move can change the root and projected positions of an entire subtree.
	// Resolve only after all direct edges in this operation have been replaced.
	clear(g.slots)
	for _, p := range g.ordered {
		p.resolved = false
	}
	for _, p := range g.ordered {
		if err := g.resolve(p); err != nil {
			return contradiction(err, g.involved(err, p, change)...)
		}
		p.recordEffective(change.At, t)
	}
	return nil
}

func (g *mountGraph) noteCrankMove(old, m Move) {
	if m.CrankStorage {
		g.stored = append(g.stored, m.PartID)
	}
	if old.armPosition != m.armPosition {
		if g.meterSides == nil {
			g.meterSides = map[string]string{}
		}
		if _, seen := g.meterSides[m.PartID]; !seen {
			g.meterSides[m.PartID] = old.armPosition
		}
	}
}

// A transfer may be recorded after its old holder was put away at the
// very same instant. Only attachments that stayed on that holder share
// its storage stop. Compare meter sides across the whole instant too.
func (g *mountGraph) finishCranks(at time.Time, t *Timeline) {
	for id, before := range g.meterSides {
		if p := g.parts[id]; before != p.move.armPosition {
			t.recordBoundary(id, at, interruptMount)
			// A local slot on the crankset can spell the same as the arm side.
			p.recordEffective(at, t)
		}
	}
	clear(g.meterSides)
	if len(g.stored) == 0 {
		return
	}
	children := map[string][]string{}
	for _, p := range g.ordered {
		if parent := p.move.ParentID; parent != "" && t.Direct[p.direct].Start.Before(at) {
			children[parent] = append(children[parent], p.move.PartID)
		}
	}
	for i := 0; i < len(g.stored); i++ {
		id := g.stored[i]
		g.stored = append(g.stored, children[id]...)
		delete(children, id)
		t.recordBoundary(id, at, interruptMount)
	}
	g.stored = g.stored[:0]
}

// involved lists what brought the parts to their places that a change cannot
// bring together: the part, a second one at its position, and the assemblies
// they sit in. A change that moved none of them, such as another layout, is
// named itself.
func (g *mountGraph) involved(err error, p *mount, change Change) []ContradictingEntry {
	parts := []string{p.move.PartID}
	if conflict, ok := errors.AsType[*slotConflictError](err); ok {
		parts = []string{conflict.moves[1].PartID, conflict.moves[0].PartID}
	}
	var out []ContradictingEntry
	seen := map[string]bool{}
	for _, id := range parts {
		for m := g.parts[id]; m != nil && !seen[m.move.PartID]; m = g.parts[m.move.ParentID] {
			seen[m.move.PartID] = true
			out = append(out, m.since)
		}
	}
	if !slices.ContainsFunc(out, func(e ContradictingEntry) bool { return e.order == change.Order && e.at.Equal(change.At) }) {
		out = append(out, entryAt(change.At, change.Order, Target{}))
	}
	return out
}

func (p *mount) replace(m Move, change Change, t *Timeline) {
	old := p.move
	p.move = m
	samePlace := old.GearID == m.GearID && old.ParentID == m.ParentID && old.Slot == m.Slot
	if samePlace && old.BikePosition == m.BikePosition {
		return
	}
	p.since = entryAt(change.At, change.Order, Target{PartTarget, m.PartID})
	var continuedFrom time.Time
	switch {
	case m.PositionReason == "storage" || old.BikePosition != "" && m.BikePosition != "" && old.BikePosition != m.BikePosition:
		t.recordBoundary(m.PartID, change.At, interruptMount)
	case samePlace && p.direct >= 0 && (m.PositionReason == "precision" || m.PositionReason == "pair"):
		continuedFrom = t.Direct[p.direct].MountedSince()
		t.recordBoundary(m.PartID, change.At, documentPosition)
	case m.PositionReason == "transfer" && old.BikePosition == "" && m.BikePosition != "":
		t.recordBoundary(m.PartID, change.At, documentPosition)
	case m.PositionReason == "mount":
		t.recordBoundary(m.PartID, change.At, newMount)
	}
	if p.direct >= 0 {
		t.Direct[p.direct].End = change.At
		t.Direct[p.direct].EndOrder = change.Order
		t.Direct[p.direct].stored = m.CrankStorage
		p.direct = -1
	}
	if m.GearID != "" || m.ParentID != "" {
		p.direct = len(t.Direct)
		t.Direct = append(t.Direct, DirectSpan{
			PartID: m.PartID, GearID: m.GearID, ParentID: m.ParentID, Slot: m.Slot,
			BikePosition: m.BikePosition, PositionReason: m.PositionReason, continuedFrom: continuedFrom,
			Start: change.At, StartOrder: change.Order,
		})
	}
}

func (p *mount) recordEffective(at time.Time, t *Timeline) {
	// A custom name or projection can happen to spell a standard side.
	// Keep it on the direct attachment, but never count it as evidence.
	position := cmp.Or(p.move.BikePosition, p.move.armPosition)
	if position == "" && (!p.move.shifter || BikeSide(p.position) == "") {
		position = p.position
	}
	if p.effective >= 0 {
		open := &t.Effective[p.effective]
		if open.GearID == p.gear && open.Position == position && (open.Start.Equal(at) || t.boundaries[partInstant{p.move.PartID, at}] != interruptMount) {
			return
		}
		open.End = at
		p.effective = -1
	}
	if p.gear != "" {
		p.effective = len(t.Effective)
		t.Effective = append(t.Effective, Span{
			PartID: p.move.PartID, GearID: p.gear, Position: position, Start: at,
		})
	}
}

func (m Move) validate() error {
	switch {
	case m.CrankStorage && m.PositionReason != "storage":
		return fmt.Errorf("crank storage requires a removal")
	case !m.validBikePosition():
		return fmt.Errorf("invalid bike position or mounting reason")
	case m.PartID == "":
		return fmt.Errorf("missing part ID")
	case m.GearID != "" && m.ParentID != "":
		return fmt.Errorf("cannot mount on both gear and part")
	case m.GearID == "" && m.ParentID == "" && (m.Slot != "" || m.BikePosition != ""):
		return fmt.Errorf("detach cannot specify a slot")
	case m.Exclusive && m.Slot == "":
		return fmt.Errorf("exclusive mount requires a slot")
	case m.ParentID == "" && len(m.Positions) != 0:
		return fmt.Errorf("projected slots require a parent")
	}
	for _, slot := range m.Positions {
		if slot == "" {
			return fmt.Errorf("empty projected slot")
		}
	}
	return nil
}

// place tells where on the gear a part ends up whose parent is at the given
// place. It reports false for a parent position without a projection.
func (m *Move) place(gear, position string) (string, string, bool) {
	if gear == "" {
		return m.GearID, m.Slot, true
	}
	if len(m.Positions) > 0 {
		projected := m.Positions[position]
		return gear, projected, projected != ""
	}
	return gear, cmp.Or(m.names[position], m.Slot), true
}

// Walk toward the root, then project its position back down the path. Each
// mount is resolved once per change, including disconnected assemblies.
func (g *mountGraph) resolve(p *mount) error {
	var path []*mount
	for ; p != nil && !p.resolved; p = g.parts[p.move.ParentID] {
		if p.visiting {
			return fmt.Errorf("cycle through part %q", p.move.PartID)
		}
		p.visiting = true
		path = append(path, p)
	}
	for _, child := range slices.Backward(path) {
		m := child.move
		if err := g.claim(mountSlot{gear: m.GearID, parent: m.ParentID, slot: m.Slot}, child); err != nil {
			return err
		}
		var gear, position string
		if p != nil {
			gear, position = p.gear, p.position
		}
		var ok bool
		if child.gear, child.position, ok = m.place(gear, position); !ok {
			return fmt.Errorf("part %q has no projection for parent position %q", m.PartID, position)
		}
		if child.gear != "" && len(m.Positions) > 0 {
			if err := g.claim(mountSlot{gear: child.gear, slot: child.position}, child); err != nil {
				return err
			}
		}
		child.visiting, child.resolved = false, true
		p = child
	}
	return nil
}

func (g *mountGraph) claim(key mountSlot, p *mount) error {
	if key.slot == "" {
		return nil
	}
	if other := g.slots[key]; other != nil && !g.shared && (p.move.Exclusive || other.move.Exclusive) {
		return &slotConflictError{key.slot, [2]Move{other.move, p.move}}
	}
	g.slots[key] = p
	return nil
}

// slotConflictError names two parts that hold an exclusive slot at once.
type slotConflictError struct {
	slot  string
	moves [2]Move
}

func (e *slotConflictError) Error() string {
	return fmt.Sprintf("exclusive slot %q occupied by parts %q and %q", e.slot, e.moves[0].PartID, e.moves[1].PartID)
}
