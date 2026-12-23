package workshop

import (
	"fmt"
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
