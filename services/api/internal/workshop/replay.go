package workshop

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

type AnchoredChange struct {
	OperationID string
	Target      Target
	At          time.Time
	ActivityAnchor
}

type shareKey struct {
	Target Target
	Since  time.Time
}

// Confirmed returns only the amount attributed to this uninterrupted interval.
// A new mounting or service cannot inherit the previous counter's share.
func (p Projection) Confirmed(t Target, since time.Time) map[Metric]float64 {
	return p.shares[shareKey{t, since.UTC()}]
}

// current follows a merge to the record that holds the history today. A
// merged record is never the primary of another one, see validateMerges.
func (p Projection) current(t Target) Target {
	if primary, merged := p.Merges[t]; merged {
		return primary
	}
	return t
}

// holder also follows a gear that was converted to a part.
func (p Projection) holder(t Target) Target {
	t = p.current(t)
	if id := p.Redirects[t.ID]; t.Kind == GearTarget && id != "" {
		return p.current(Target{PartTarget, id})
	}
	return t
}

// Projection is rebuilt from the live versions. It is never a second
// writable representation of the journal.
type Projection struct {
	// Merges maps each merged record to its primary.
	Merges      map[Target]Target
	transfers   []identityTransfer
	Rotations   []RotationGroup
	Services    ServiceLedger
	Costs       CostLedger
	Conversions []Conversion
	Redirects   map[string]string
	versions    map[Target][]identityVersion
	Definitions map[Target]AssemblyDefinition
	Assembly    AssemblyHistory
	Identities  map[Target]*Identity
	Catalog     *gear.PersonalCatalog
	shares      map[shareKey]map[Metric]float64
	Anchors     []AnchoredChange
	Legacy      *Takeover
	Operations  []Operation
	journal     decodedJournal
	Changes     []Change
	Statuses    []StatusChange
	Openings    map[Target]map[Metric]Opening
	Timeline    Timeline
	Lifecycle   Lifecycle
	Zone        string
}

// nameEntries completes the entries that are known by their place only. What
// the takeover found belongs to the takeover itself.
func (p Projection) nameEntries(err error) error {
	e, ok := errors.AsType[*ContradictionError](err)
	if !ok {
		return err
	}
	for i := range e.Entries {
		entry := &e.Entries[i]
		at := slices.IndexFunc(p.Operations, func(op Operation) bool {
			if entry.OperationID != "" {
				return op.ID == entry.OperationID
			}
			return op.Order == entry.order && op.At.Equal(entry.at)
		})
		if at < 0 && entry.OperationID == "" && !entry.at.IsZero() {
			at = slices.IndexFunc(p.Operations, func(op Operation) bool { return op.Kind == "takeover" })
		}
		if at < 0 {
			continue
		}
		entry.OperationID = p.Operations[at].ID
		if entry.Target == (Target{}) {
			entry.Target = p.Operations[at].Target
		}
	}
	return err
}

func Replay(history []Operation) (Projection, error) {
	p, err := replayInventoryAndCare(history)
	if err == nil && p.hasRotations() {
		p.Rotations, err = replayRotations(p.journal, p.rotationBaseline(), nil)
	}
	return p, err
}

func replayInventoryAndCare(history []Operation) (Projection, error) {
	p, err := replayJournal(history)
	return p, p.nameEntries(err)
}

func replayJournal(history []Operation) (Projection, error) {
	var p Projection
	p.Redirects = map[string]string{}
	p.Identities = map[Target]*Identity{}
	p.shares = make(map[shareKey]map[Metric]float64)
	type share struct {
		id       string
		key      shareKey
		at       time.Time
		balances map[Metric]float64
	}
	var shares []share
	manual := map[Target]map[Metric]ContradictingEntry{}
	var err error
	if p.journal, err = openJournal(history); err != nil {
		return p, err
	}
	p.Operations = p.journal.active
	p.Openings = make(map[Target]map[Metric]Opening)
	// Only historically inserted moves require a comparison with the
	// previously recorded slots. Append the common chronological case in O(1).
	recorded := slices.Clone(p.Operations)
	slices.SortFunc(recorded, func(a, b Operation) int { return cmp.Compare(a.Sequence, b.Sequence) })
	effects := p.journal.effects
	for _, op := range recorded {
		e := effects[op.ID]
		if m := e.Merge; m != nil {
			if p.Merges == nil {
				p.Merges = map[Target]Target{}
			}
			t := m.transfer(op.Target)
			if t.zone, err = LoadZone(p.Zone); err != nil {
				return p, err
			}
			if p.Merges[op.Target] != (Target{}) || op.Target.Kind == GearTarget && p.Redirects[op.Target.ID] != "" {
				return p, contradiction(fmt.Errorf("duplicate merge"), op.entry())
			}
			p.Merges[op.Target] = t.Target
			p.transfers = append(p.transfers, t)
		}
		if v := e.Conversion; v != nil {
			if p.Redirects[v.SourceGearID] != "" || p.Merges[Target{GearTarget, v.SourceGearID}] != (Target{}) {
				return p, contradiction(fmt.Errorf("duplicate conversion"), op.entry())
			}
			if v.Action != "keep" {
				t := v.transfer()
				if t.zone, err = LoadZone(p.Zone); err != nil {
					return p, err
				}
				p.Redirects[v.SourceGearID] = v.PartID
				p.transfers = append(p.transfers, t)
			}
			p.Conversions = append(p.Conversions, *v)
		}
		if i := e.Identity; i != nil && (op.Kind == "create" || op.Kind == "approve") {
			if p.Identities[op.Target] != nil {
				return p, contradiction(fmt.Errorf("duplicate inventory declaration"), op.entry())
			}
			p.Identities[op.Target] = i
			state := StatusActive
			if op.Target.Kind == PartTarget {
				state = StatusStored
				if i.Condition == "new" {
					state = StatusNew
				}
			}
			if i.PresumedGearID != "" {
				state = StatusUnknown
			}
			p.Statuses = append(p.Statuses, StatusChange{Target: op.Target, At: op.At, Order: op.Order, State: state, Source: op.Source, GearID: i.PresumedGearID})
		}
		if e.Catalog != nil {
			p.Catalog = e.Catalog
		}
		if e.Anchor != nil {
			p.Anchors = append(p.Anchors, AnchoredChange{op.ID, op.Target, op.At, *e.Anchor})
		}
		if e.Legacy != nil {
			if err := p.applyTakeover(e.Legacy); err != nil {
				return p, err
			}
		}
		if e.Zone != "" {
			p.Zone = e.Zone
		}
		if e.State != "" {
			p.Statuses = append(p.Statuses, StatusChange{Target: op.Target, At: op.At, Order: op.Order, State: e.State, Source: op.Source})
		}
		if op.Kind == "share" {
			shares = append(shares, share{op.ID, shareKey{op.Target, e.Since.UTC()}, op.At, e.Balances})
			continue
		}
		for metric, value := range e.Balances {
			if p.Openings[op.Target] == nil {
				p.Openings[op.Target] = map[Metric]Opening{}
			}
			// An explicit opening replaces a carried balance without changing
			// the archived evidence. Cancellation reveals that balance again.
			if manual[op.Target] == nil {
				manual[op.Target] = map[Metric]ContradictingEntry{}
			}
			if other, exists := manual[op.Target][metric]; exists {
				return p, contradiction(fmt.Errorf("conflicting opening for %s on %s", metric, op.Target.ID), op.entry(), other)
			}
			manual[op.Target][metric] = op.entry()
			p.Openings[op.Target][metric] = Opening{Target: op.Target, At: op.At, Value: value, Estimated: e.Estimated, Source: op.Source}
		}
	}
	p.settlePlaces(recorded, effects)
	ownOpenings := maps.Clone(p.Openings)
	for _, t := range p.transfers {
		if err := t.applyOpenings(&p); err != nil {
			return p, err
		}
	}
	for _, item := range shares {
		key := item.key
		for _, t := range p.transfers {
			if key.Target == t.Source {
				key.Target = t.Target
			}
		}
		for m, v := range item.balances {
			// A merge that kept the other record's opening discards the
			// shares that split the discarded one.
			if own, ok := ownOpenings[item.key.Target][m]; ok && key != item.key && own.At.Equal(item.at) && !sameOpening(own, p.Openings[key.Target][m]) {
				continue
			}
			if p.shares[key] == nil {
				p.shares[key] = map[Metric]float64{}
			}
			// A share splits the opening recorded at the same instant. Name
			// the share when that opening was corrected or cancelled.
			if _, exists := p.shares[key][m]; exists {
				return p, &DependentOperationError{OperationID: item.id, Reason: fmt.Sprintf("duplicate share for %s on %s", m, key.Target.ID)}
			}
			if !p.Openings[key.Target][m].At.Equal(item.at) {
				return p, &DependentOperationError{OperationID: item.id, Reason: fmt.Sprintf("share for %s on %s has no opening at its time", m, key.Target.ID)}
			}
			p.shares[key][m] = v
		}
	}
	projected, err := p.indexIdentities(effects)
	if err != nil {
		return p, err
	}
	steps, err := inventorySteps(&p, recorded, effects, projected)
	if err != nil {
		return p, err
	}
	if len(p.transfers) > 0 {
		changes := make([]Change, len(steps))
		for i, step := range steps {
			changes[i] = step.Change
		}
		for _, v := range p.Conversions {
			if v.Action != "keep" {
				v.TransferChildren(changes)
			}
		}
		for _, t := range p.transfers {
			if t.merge {
				rewriteMoves(changes, t)
			}
		}
		for i, c := range changes {
			steps[i].Change = c
		}
	}
	if err = p.replayInventory(steps); err != nil {
		return p, err
	}
	err = p.replayCare()
	if err == nil {
		err = p.validateMerges(recorded, effects)
	}
	for _, span := range p.Timeline.Direct {
		if p.Redirects[span.GearID] != "" {
			return p, contradiction(fmt.Errorf("unresolved child on conversion source"), entryAt(span.Start, span.StartOrder, Target{PartTarget, span.PartID}))
		}
	}
	return p, err
}

// An unknown place only stands in for missing evidence. A mounting or status
// recorded for an earlier time answers it; cancelling that entry reopens it.
// Likewise a part in use before it was entered was no longer new by then, and
// a retirement the takeover could not date began with the recorded one, even
// a later one.
func (p *Projection) settlePlaces(recorded []Operation, effects map[string]Effects) {
	first := map[Target]Operation{}
	stated := map[Target][]StatusChange{}
	note := func(t Target, op Operation) {
		if prev, ok := first[t]; !ok || compareBoundary(op.At, op.Order, prev.At, prev.Order) < 0 {
			first[t] = op
		}
	}
	for _, op := range recorded {
		e := effects[op.ID]
		if e.State != "" {
			note(op.Target, op)
			stated[op.Target] = append(stated[op.Target], StatusChange{At: op.At, Order: op.Order, State: e.State})
		}
		for _, m := range e.Moves {
			note(Target{PartTarget, m.PartID}, op)
		}
	}
	for _, history := range stated {
		slices.SortFunc(history, func(a, b StatusChange) int { return compareBoundary(a.At, a.Order, b.At, b.Order) })
	}
	p.Statuses = slices.DeleteFunc(p.Statuses, func(s StatusChange) bool {
		if s.Target.Kind == PartTarget && s.State == StatusRetired && s.Source == legacyUndated {
			history := stated[s.Target]
			ended := func(i int) bool {
				return i >= 0 && i < len(history) && (history[i].State == StatusRetired || history[i].State == StatusConsumed)
			}
			i := statusIndex(history, s.At, math.MaxInt64)
			return ended(i) || ended(i+1)
		}
		op, ok := first[s.Target]
		return ok && (s.GearID != "" || s.State == StatusNew) && compareBoundary(op.At, op.Order, s.At, s.Order) < 0
	})
}

// CheckShares checks only shares whose value or effective opening changes for
// a metric. Corrections restate the whole entry, including any older
// discrepancies, and cancelling an opening can bring back an earlier one.
func (p Projection) CheckShares(before Projection, added []Operation, usage UsageIndex) error {
	if len(p.shares) == 0 || !slices.ContainsFunc(added, func(op Operation) bool {
		return op.Kind == "share" || op.Kind == "opening" || op.Kind == "cancel"
	}) {
		return nil
	}
	for _, share := range p.Operations {
		if share.Kind != "share" {
			continue
		}
		e, target := p.journal.effects[share.ID], p.holder(share.Target)
		for _, m := range slices.Sorted(maps.Keys(e.Balances)) {
			opening, value := p.Openings[target][m], e.Balances[m]
			kept, ok := p.Confirmed(target, e.Since)[m]
			if !ok || kept != value {
				continue
			}
			previous, existed := before.Confirmed(target, e.Since)[m]
			if existed && previous == value && sameOpening(before.Openings[target][m], opening) {
				continue
			}
			if usage.coveredUsage(opening, m, e.Since, &value).conflict {
				return &DependentOperationError{OperationID: share.ID, Reason: fmt.Sprintf("share for %s on %s conflicts with its opening or recorded usage", m, target.ID)}
			}
		}
	}
	return nil
}

type identityVersion struct {
	at       time.Time
	identity *Identity
	// change is the operation that stated it, empty for legacy metadata.
	change string
}

// Index the technical state at the effective date, independent of the order
// in which changes were entered. Legacy metadata supplies a starting value.
func (p *Projection) indexIdentities(effects map[string]Effects) (map[string][]AssemblyDefinition, error) {
	p.versions = make(map[Target][]identityVersion)
	if p.Legacy != nil {
		for i := range p.Legacy.Inventory {
			item := &p.Legacy.Inventory[i]
			t := item.Definition.Target
			if p.Identities[t] != nil || t.ID == "" || item.TypeKey != item.Definition.TypeKey {
				return nil, fmt.Errorf("invalid original identity")
			}
			p.versions[t] = []identityVersion{{identity: item}}
			p.Identities[t] = item
		}
	}
	// The declaration states what an item has always been; only a fill
	// begins with its first filling.
	for _, op := range p.Operations {
		item := effects[op.ID].Identity
		if item == nil || op.Kind != "create" && op.Kind != "approve" {
			continue
		}
		v := identityVersion{identity: item, change: op.ID}
		if item.Definition.isFill() {
			v.at = op.At
		}
		p.versions[op.Target] = append(p.versions[op.Target], v)
		p.Identities[op.Target] = item
	}
	return p.indexIdentityChanges(effects)
}

// A move can update several parts at once. Pass their projected definitions
// to the assembly replay separately so the journal keeps the original data.
func (p *Projection) indexIdentityChanges(effects map[string]Effects) (map[string][]AssemblyDefinition, error) {
	projected := make(map[string][]AssemblyDefinition)
	copies := p.bikeIdentityCopies()
	for _, op := range p.Operations {
		e := effects[op.ID]
		for _, m := range e.Moves {
			t := Target{PartTarget, m.PartID}
			if item := moveIdentity(p.Identities[t], m); item != nil {
				p.recordIdentity(t, op, item)
				projected[op.ID] = append(projected[op.ID], item.Definition)
			}
		}
		item := e.Identity
		if item == nil || op.Kind == "create" || op.Kind == "approve" {
			continue
		}
		t := op.Target
		if v := p.versions[t]; op.Kind == "edit" && (len(v) == 0 || op.At.Before(v[0].at)) {
			return nil, contradiction(fmt.Errorf("edit precedes declaration"), op.entry())
		}
		if fields := copies[op.ID]; fields != (bikeFields{}) {
			item = fields.inherit(item, p.Identities[t])
			projected[op.ID] = []AssemblyDefinition{item.Definition}
		}
		p.recordIdentity(t, op, item)
	}
	return projected, nil
}

func (p *Projection) recordIdentity(t Target, op Operation, item *Identity) {
	p.versions[t] = append(p.versions[t], identityVersion{op.At, item, op.ID})
	p.Identities[t] = item
}

func (p Projection) IdentityAt(t Target, at time.Time) *Identity {
	versions := p.versions[t]
	for _, version := range slices.Backward(versions) {
		if !version.at.After(at) {
			return version.identity
		}
	}
	return nil
}

// IdentityBefore is what a recorded change of the master data replaced. For
// one that is no longer in force it is what applies at its instant instead.
func (p Projection) IdentityBefore(op Operation) *Identity {
	versions := p.versions[op.Target]
	i := slices.IndexFunc(versions, func(v identityVersion) bool { return v.change == op.ID })
	switch {
	case i > 0:
		return versions[i-1].identity
	case i == 0:
		return nil
	}
	return p.IdentityAt(op.Target, op.At)
}

// DefinitionAt is the technical state in force at an instant, today's for a
// target without a recorded identity then.
func (p Projection) DefinitionAt(t Target, at time.Time) AssemblyDefinition {
	if i := p.IdentityAt(t, at); i != nil {
		return i.Definition
	}
	return p.Definitions[t]
}
