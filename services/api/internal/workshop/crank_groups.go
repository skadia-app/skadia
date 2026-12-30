package workshop

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// CrankGroup names one connected set of movements at a single instant.
// Only departing arms can carry an associated retirement.
type CrankGroup struct {
	At      time.Time
	Parts   map[string]bool
	Retired map[string]bool
}

// CrankGroups uses the final, normalized attachments. Check both boundaries
// against the request: the same timestamp can include earlier, independent
// requests, even an earlier removal and a later installation on the same side.
func (p Projection) CrankGroups(request string) []CrankGroup {
	byTime := map[time.Time][]Operation{}
	for _, op := range p.Operations {
		if op.RequestID == request && op.Kind == "move" {
			byTime[op.At] = append(byTime[op.At], op)
		}
	}
	var out []CrankGroup
	for at, ops := range byTime {
		out = append(out, p.crankGroupsAt(at, ops)...)
	}
	return out
}

func (p Projection) crankGroupsAt(at time.Time, ops []Operation) []CrankGroup {
	moved := map[string]bool{}
	orders := map[int64]bool{}
	for _, op := range ops {
		orders[op.Order] = true
		for _, m := range p.RecordedMoves(op.ID) {
			moved[m.PartID] = true
		}
	}
	var groups []CrankGroup
	for _, x := range CrankExchanges(p.Timeline, at, ops[0].Order, ops[len(ops)-1].Order) {
		old, next := x.Old.PartID, x.New.PartID
		if !orders[x.Old.EndOrder] || !orders[x.New.StartOrder] || !moved[old] || !moved[next] {
			continue
		}
		g := CrankGroup{At: at, Parts: map[string]bool{old: true, next: true}, Retired: map[string]bool{old: true}}
		p.addCrankMeters(g, old, moved, orders, ops[0].Order)
		// Moving one arm can both vacate its old seat and fill another.
		// Fold every connected component, including cycles of three or more.
		groups = slices.DeleteFunc(groups, func(h CrankGroup) bool {
			if !h.Parts[old] && !h.Parts[next] {
				return false
			}
			maps.Copy(g.Parts, h.Parts)
			maps.Copy(g.Retired, h.Retired)
			return true
		})
		groups = append(groups, g)
	}
	return groups
}

func (p Projection) addCrankMeters(g CrankGroup, old string, moved map[string]bool, orders map[int64]bool, first int64) {
	at := g.At
	for _, d := range p.Timeline.Direct {
		if !moved[d.PartID] || d.ParentID != old || !d.ContainsOrder(at, first-1) || !d.End.Equal(at) || !orders[d.EndOrder] {
			continue
		}
		if IsPowerMeter(sharedCatalog(), p.DefinitionAt(Target{PartTarget, d.PartID}, at)) {
			g.Parts[d.PartID] = true
		}
	}
}

// RecordedCrankExchange identifies a journal entry made wholly for one
// exchange. A mixed entry cannot be retimed as a whole.
func (p Projection) RecordedCrankExchange(id string) string {
	return p.journal.effects[id].crankLabel()
}

// CrankBoundary returns the journal entry that would be changed by a date
// correction. A second changed boundary or a change to the placement needs
// an explicit decision instead of a partial mounting correction.
func (p Projection) CrankBoundary(m Mounting) (Operation, time.Time, bool) {
	for _, d := range p.Lifecycle.direct[m.PartID] {
		if m.Start.IsZero() || !d.Start.Equal(m.Start) || d.Start.Equal(d.End) {
			continue
		}
		start, end := !m.From.Equal(d.Start), !m.Until.Equal(d.End)
		same := m.ParentID == d.ParentID && m.GearID == d.GearID && m.Slot == d.Slot &&
			cmp.Or(m.BikePosition, d.BikePosition) == d.BikePosition && cmp.Or(m.PositionReason, d.PositionReason) == d.PositionReason
		for _, op := range p.Operations {
			var to time.Time
			switch {
			case op.At.Equal(d.Start) && op.Order == d.StartOrder && (start || !same):
				to = m.From
			case end && op.At.Equal(d.End) && op.Order == d.EndOrder:
				to = m.Until
			default:
				continue
			}
			if p.RecordedCrankExchange(op.ID) == "" {
				continue
			}
			valid := start != end && !m.Separate && !to.IsZero() && same &&
				(m.Until.IsZero() || m.From.Before(m.Until))
			return op, to, valid
		}
	}
	return Operation{}, time.Time{}, false
}

// CrankDependent finds an unchanged operation whose basis would disappear:
// the departure of an exchange must still take its part off the recorded
// holder, and undoing an exchange cannot leave a later removal empty.
func (p Projection) CrankDependent(before Projection, added []Operation) (Operation, string) {
	cancelled := map[string]bool{}
	for _, op := range added {
		if op.Kind == "cancel" && before.RecordedCrankExchange(op.Supersedes) != "" {
			for _, m := range before.RecordedMoves(op.Supersedes) {
				cancelled[before.current(Target{PartTarget, m.PartID}).ID] = true
			}
		}
	}
	original := map[string]Operation{}
	for _, op := range before.Operations {
		if op.Kind == "move" && (len(cancelled) > 0 || before.RecordedCrankExchange(op.ID) != "") {
			original[op.ID] = op
		}
	}
	for _, op := range p.Operations {
		was, exists := original[op.ID]
		if !exists {
			continue
		}
		if id := p.changedDeparture(before, was, op, cancelled); id != "" {
			return op, id
		}
	}
	return Operation{}, ""
}

func (p Projection) changedDeparture(before Projection, was, op Operation, cancelled map[string]bool) string {
	grouped := before.RecordedCrankExchange(op.ID) != ""
	for _, m := range before.RecordedMoves(op.ID) {
		id := before.current(Target{PartTarget, m.PartID}).ID
		if !grouped && (!cancelled[id] || m.ParentID != "" || m.GearID != "") {
			continue
		}
		old := before.departure(id, was)
		now := p.departure(id, op)
		if !old.free() && (now.free() || grouped && (!old.sameSlot(now) || old.position != now.position)) {
			return id
		}
	}
	return ""
}

func (p Projection) departure(id string, op Operation) mountPlace {
	for _, d := range p.Lifecycle.direct[id] {
		if d.End.Equal(op.At) && d.EndOrder == op.Order {
			return mountPlace{d.GearID, d.ParentID, d.Slot, d.BikePosition, d.PositionReason}
		}
	}
	return mountPlace{}
}
