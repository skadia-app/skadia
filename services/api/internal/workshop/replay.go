package workshop

import (
	"cmp"
	"errors"
	"fmt"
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

// Projection is rebuilt from the live versions. It is never a second
// writable representation of the journal.
type Projection struct {
	Services    ServiceLedger
	Costs       CostLedger
	versions    map[Target][]identityVersion
	Definitions map[Target]AssemblyDefinition
	Assembly    AssemblyHistory
	Identities  map[Target]*Identity
	Catalog     *gear.PersonalCatalog
	shares      map[shareKey]map[Metric]float64
	Anchors     []AnchoredChange
	Operations  []Operation
	journal     decodedJournal
	Changes     []Change
	Statuses    []StatusChange
	Openings    map[Target]map[Metric]Opening
	Timeline    Timeline
	Lifecycle   Lifecycle
	Zone        string
}

// nameEntries completes the entries that are known by their place only.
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

func replayInventoryAndCare(history []Operation) (Projection, error) {
	p, err := replayJournal(history)
	return p, p.nameEntries(err)
}

func replayJournal(history []Operation) (Projection, error) {
	var p Projection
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
	for _, item := range shares {
		key := item.key
		for m, v := range item.balances {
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
	if err := p.indexIdentities(effects); err != nil {
		return p, err
	}
	steps, err := inventorySteps(recorded, effects)
	if err != nil {
		return p, err
	}
	if err = p.replayInventory(steps); err != nil {
		return p, err
	}
	return p, p.replayCare()
}

// An unknown place only stands in for missing evidence. A mounting or status
// recorded for an earlier time answers it; cancelling that entry reopens it.
// Likewise a part in use before it was entered was no longer new by then.
func (p *Projection) settlePlaces(recorded []Operation, effects map[string]Effects) {
	first := map[Target]Operation{}
	note := func(t Target, op Operation) {
		if prev, ok := first[t]; !ok || compareBoundary(op.At, op.Order, prev.At, prev.Order) < 0 {
			first[t] = op
		}
	}
	for _, op := range recorded {
		e := effects[op.ID]
		if e.State != "" {
			note(op.Target, op)
		}
		for _, m := range e.Moves {
			note(Target{PartTarget, m.PartID}, op)
		}
	}
	p.Statuses = slices.DeleteFunc(p.Statuses, func(s StatusChange) bool {
		op, ok := first[s.Target]
		return ok && (s.GearID != "" || s.State == StatusNew) && compareBoundary(op.At, op.Order, s.At, s.Order) < 0
	})
}

type identityVersion struct {
	at       time.Time
	identity *Identity
	// change is the operation that stated it.
	change string
}

// Index the technical state at the effective date, independent of the order
// in which changes were entered.
func (p *Projection) indexIdentities(effects map[string]Effects) error {
	p.versions = make(map[Target][]identityVersion)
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
	for _, op := range p.Operations {
		item := effects[op.ID].Identity
		if item == nil || op.Kind == "create" || op.Kind == "approve" {
			continue
		}
		t := op.Target
		if v := p.versions[t]; op.Kind == "edit" && (len(v) == 0 || op.At.Before(v[0].at)) {
			return contradiction(fmt.Errorf("edit precedes declaration"), op.entry())
		}
		p.versions[t] = append(p.versions[t], identityVersion{op.At, item, op.ID})
		p.Identities[t] = item
	}
	return nil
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
