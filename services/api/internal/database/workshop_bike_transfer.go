package database

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type bikeTransfer struct {
	issue  WorkshopIssue
	source workshop.DirectSpan
	moves  map[string]workshop.Move
}

func (b *bikePlan) transferChoices(q *bikeTransfer, next workshop.Span, part workshop.AssemblyDefinition, family string) {
	parent := b.after.DefinitionAt(workshopPart(next.PartID), next.Start)
	labels := map[string]catalog.Labels{}
	add := func(answer, position string, slot catalog.WorkshopSlot) {
		m := workshop.Move{PartID: q.source.PartID, ParentID: next.PartID, Slot: slot.Key, BikePosition: position}
		if !b.transferFits(parent, part, &m, next.Start) {
			// A meter already on the replacement arm can occupy a slot
			// that is unsuitable for the incoming meter.
			if q.issue.Code == "bikeCrankMeter" && slot.Key != "" {
				labels[slot.Key] = slot.Labels
			}
			return
		}
		// The named destination travels in the answer, even when only
		// one slot is free. A refresh cannot retarget an earlier choice.
		if slot.Key != "" && (family == "" || parent.Template != nil && catalog.IsPersonal(parent.Template.Key)) {
			answer += ":" + slot.Key
			labels[slot.Key] = slot.Labels
		}
		q.issue.Choices = append(q.issue.Choices, answer)
		q.moves[answer] = m
	}
	for _, slot := range b.transferSlots(parent, family) {
		switch {
		case family == workshop.BikeShifter && q.source.BikePosition == "":
			add("transferLeft", workshop.BikeLeft, slot)
			add("transferRight", workshop.BikeRight, slot)
		case family == workshop.BikeShifter || family == workshop.BikeRemote || family == workshop.BikeArm:
			add("transfer", q.source.BikePosition, slot)
		default:
			add("transfer", family, slot)
		}
	}
	if len(labels) > 0 {
		q.issue.Parameters["transferSlots"] = labels
	}
	q.issue.Choices = append(q.issue.Choices, "store")
}

func (b *bikePlan) transferSlots(parent workshop.AssemblyDefinition, family string) []catalog.WorkshopSlot {
	if family != "" && (parent.Template == nil || !catalog.IsPersonal(parent.Template.Key)) {
		return workshop.BikeSlots(b.registry, parent)
	}
	var slots []catalog.WorkshopSlot
	if parent.Template != nil {
		slots = parent.Template.Slots
	}
	if family == "" {
		// Unrelated accessories can also fit without a named position.
		return append(slices.Clip(slots), catalog.WorkshopSlot{})
	}
	return slots
}

func (b *bikePlan) transferFits(parent, part workshop.AssemblyDefinition, m *workshop.Move, at time.Time) bool {
	if workshop.BikeSlotOmitted(b.after, parent.Target, m.Slot, at) {
		return false
	}
	if m.BikePosition != "" {
		m.PositionReason = "transfer"
		_, ok := workshop.BikePlace(b.registry, parent, part, m.Slot, m.BikePosition)
		return ok
	}
	issues := workshop.CheckCompatibility(b.registry, parent, part, m.Slot)
	return !slices.ContainsFunc(issues, func(i workshop.AssemblyIssue) bool { return i.Blocking })
}

// Plan all exchanges together. A child of another outgoing carrier may
// vacate a slot in this very exchange. Reserve only fixed attachments and
// confirmed destinations, independently of the order of the questions.
func (b *bikePlan) applyTransfers(index int, questions []bikeTransfer) {
	at := b.ops[index].At
	occupied := map[string]workshop.Move{}
	deciding := map[string]bool{}
	for _, d := range b.after.Timeline.Direct {
		if d.ParentID != "" && d.Window().Contains(at) {
			occupied[d.PartID] = bikeMoveAt(d)
		}
	}
	for _, q := range questions {
		deciding[q.source.PartID] = true
		answer := b.answers[q.issue.Key]
		if answer != "stay" {
			delete(occupied, q.source.PartID)
		}
		if m, ok := q.moves[answer]; ok {
			occupied[m.PartID] = m
		}
	}
	for _, q := range questions {
		b.filterTransfers(&q, occupied, deciding, at)
		answer := b.ask(q.issue)
		if answer == "store" {
			b.store(index, q.source)
		} else if m, ok := q.moves[answer]; ok {
			b.write(index, m)
		}
	}
}

// If every suitable slot is taken, an existing occupant on the same
// side can still be removed explicitly. Replay raises the blocking
// displacement question before this move can be saved.
func (b *bikePlan) filterTransfers(q *bikeTransfer, occupied map[string]workshop.Move, deciding map[string]bool, at time.Time) {
	free := map[string]bool{}
	replaces := map[string]bool{}
	q.issue.Choices = slices.DeleteFunc(q.issue.Choices, func(answer string) bool {
		if answer == "store" {
			return false
		}
		m := q.moves[answer]
		if answer == "stay" {
			m = bikeMoveAt(q.source)
		}
		available, replacement := b.transferCapacity(m, occupied, deciding, at)
		if answer == "stay" {
			return !available
		}
		if available {
			free[m.BikePosition] = true
		}
		replaces[answer] = replacement
		return !available && !replacement
	})
	q.issue.Choices = slices.DeleteFunc(q.issue.Choices, func(answer string) bool {
		return replaces[answer] && free[q.moves[answer].BikePosition]
	})
}

func (b *bikePlan) transferCapacity(m workshop.Move, occupied map[string]workshop.Move, deciding map[string]bool, at time.Time) (available, replacement bool) {
	parent := b.after.DefinitionAt(workshopPart(m.ParentID), at)
	part := b.after.DefinitionAt(workshopPart(m.PartID), at)
	for _, other := range occupied {
		if !b.transferCollision(parent, part, m, other, at) {
			continue
		}
		if deciding[other.PartID] || m.BikePosition == "" || m.BikePosition != other.BikePosition {
			return false, false
		}
		if _, j := b.at(at, other.PartID); j >= 0 {
			return false, false
		}
		replacement = true
	}
	return !replacement, replacement
}

func (b *bikePlan) transferCollision(parent, part workshop.AssemblyDefinition, m, other workshop.Move, at time.Time) bool {
	if m.PartID == other.PartID || m.ParentID == "" || m.ParentID != other.ParentID || m.Slot == "" {
		return false
	}
	if m.Slot == other.Slot {
		occupant := b.after.DefinitionAt(workshopPart(other.PartID), at)
		return !workshop.TakesSeveral(parent, part, m.Slot) || !workshop.TakesSeveral(parent, occupant, m.Slot)
	}
	if parent.Template == nil {
		return false
	}
	a, _ := parent.Template.Slot(m.Slot)
	z, _ := parent.Template.Slot(other.Slot)
	return a.Alternative != "" && a.Alternative == z.Alternative
}
