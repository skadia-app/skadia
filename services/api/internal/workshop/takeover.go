package workshop

import (
	"fmt"
	"slices"
	"time"
)

// Takeover retains the original evidence and accepted starting points.
// Period results and current usage are always rebuilt from the activity rows.
type Takeover struct {
	Rotations *RotationBaseline `json:"rotations,omitempty"`
	Inventory []Identity        `json:"inventory,omitempty"`
	At        time.Time         `json:"at"`
	Evidence  LegacyEvidence    `json:"evidence"`
	Baseline  []Change          `json:"baseline"`
	Statuses  []LegacyStatus    `json:"statuses"`
	Openings  []LegacyOpening   `json:"openings"`
	Conflicts []LegacyConflict  `json:"conflicts"`
	// CostDefaults complete legacy amounts; Evidence keeps the source rows.
	CostDefaults []LegacyCostDefault `json:"costDefaults,omitempty"`
}

func (p *Projection) applyTakeover(t *Takeover) error {
	if t.Rotations != nil {
		if err := t.Rotations.Validate(t.At); err != nil {
			return err
		}
	}
	p.Legacy = t
	p.Changes = append(p.Changes, t.Baseline...)
	p.Statuses = append(p.Statuses, t.statusChanges()...)
	for _, b := range t.Openings {
		if !b.At.Equal(t.At) || !validBalance(b.Metric, b.Value) {
			return fmt.Errorf("invalid takeover balance")
		}
		if p.Openings[b.Target] == nil {
			p.Openings[b.Target] = map[Metric]Opening{}
		}
		if _, exists := p.Openings[b.Target][b.Metric]; exists {
			return fmt.Errorf("duplicate takeover balance")
		}
		p.Openings[b.Target][b.Metric] = b.Opening
	}
	return nil
}

// statusChanges lists the statuses as the replay records them. Active on a
// legacy component means available for use. Only the recorded graph can
// establish that it was mounted. Without that proof a stated gear remains a
// hint and the part is no spare.
func (t *Takeover) statusChanges() []StatusChange {
	presumed := t.presumedGear()
	out := make([]StatusChange, 0, len(t.Statuses))
	for _, c := range t.Statuses {
		s := StatusChange{Target: c.Target, At: c.At, Order: c.Order, State: c.State, Source: c.Source}
		if s.Target.Kind == PartTarget && s.State == StatusActive {
			s.State = StatusStored
			if gear := presumed[s.Target.ID]; gear != "" && !c.Reserve {
				s.State, s.GearID = StatusUnknown, gear
			}
		}
		out = append(out, s)
	}
	return out
}

// presumedGear returns the gear the legacy record states for each part,
// directly or through the parts it sits in.
func (t *Takeover) presumedGear() map[string]string {
	items := map[string]LegacyItem{}
	for _, item := range t.Evidence.Items {
		if item.Target.Kind == PartTarget {
			items[item.Target.ID] = item
		}
	}
	out := map[string]string{}
	for id := range items {
		item := items[id]
		for range len(items) {
			if item.GearID != "" || item.ParentID == "" {
				break
			}
			item = items[item.ParentID]
		}
		out[id] = item.GearID
	}
	return out
}

// RecordedGears lists for each part every gear it was mounted at or that the
// records name for it.
func (p Projection) RecordedGears() map[string][]string {
	out := map[string][]string{}
	add := func(part, gear string) {
		gear = p.current(Target{GearTarget, gear}).ID
		if gear != "" && !slices.Contains(out[part], gear) {
			out[part] = append(out[part], gear)
		}
	}
	for _, s := range p.Timeline.Effective {
		add(s.PartID, s.GearID)
	}
	for _, s := range p.Statuses {
		if s.Target.Kind == PartTarget {
			add(s.Target.ID, s.GearID)
		}
	}
	if p.Legacy != nil {
		for part, gear := range p.Legacy.presumedGear() {
			add(part, gear)
		}
	}
	return out
}

// remap only follows typed identity fields. A label, serial number or note
// happens to resemble an ID in some archives and must survive unchanged.
func (t *Takeover) remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	for i := range t.Inventory {
		r.target(&t.Inventory[i].Definition.Target)
	}
	if t.Rotations != nil {
		r.nested(t.Rotations.Remap)
	}
	e := &t.Evidence
	r.nested(e.Services.Remap)
	for i := range e.Items {
		v := &e.Items[i]
		r.target(&v.Target)
		r.ref(GearTarget, &v.GearID)
		r.ref(PartTarget, &v.ParentID)
	}
	for i := range e.Locations {
		v := &e.Locations[i]
		r.ref(legacyLocation, &v.ID)
		r.ref(PartTarget, &v.PartID)
		r.ref(GearTarget, &v.GearID)
	}
	for i := range e.Swaps {
		v := &e.Swaps[i]
		r.ref(legacySwap, &v.ID)
		r.ref(GearTarget, &v.GearID)
		r.ref(PartTarget, &v.OldPartID, &v.NewPartID)
	}
	for i := range e.Rotations {
		v := &e.Rotations[i]
		r.ref(legacyRotationGroup, &v.ID)
		r.ref(GearTarget, &v.GearID)
	}
	for i := range e.Members {
		v := &e.Members[i]
		r.ref(legacyRotationMember, &v.ID)
		r.ref(legacyRotationGroup, &v.GroupID)
		r.ref(PartTarget, &v.PartID)
	}
	r.refs(PartTarget, e.Fills)
	for i := range e.Costs {
		v := &e.Costs[i]
		r.records(&v.Record)
		r.ref(GearTarget, &v.GearID)
		r.ref(PartTarget, &v.PartID)
		r.ref(legacyEvent, &v.ServiceID)
	}
	for i := range t.CostDefaults {
		v := &t.CostDefaults[i]
		r.records(&v.Record)
		r.ref(GearTarget, &v.PayerGearID)
	}
	for _, change := range t.Baseline {
		for i := range change.Moves {
			m := &change.Moves[i]
			r.ref(PartTarget, &m.PartID, &m.ParentID)
			r.ref(GearTarget, &m.GearID)
		}
	}
	for i := range t.Openings {
		r.target(&t.Openings[i].Target)
	}
	for i := range t.Statuses {
		r.target(&t.Statuses[i].Target)
	}
	for i := range t.Conflicts {
		r.target(&t.Conflicts[i].Target)
		r.records(&t.Conflicts[i].Record)
	}
	return r.err
}
