package database

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (b *bikePlan) correctSides() bool {
	changed := false
	for i, e := range b.effects {
		at := b.ops[i].At
		for j, m := range e.Moves {
			side := workshop.PartSide(m.BikePosition)
			if side == "" || m.CorrectSide {
				continue
			}
			d := b.after.DefinitionAt(workshopPart(m.PartID), at)
			if value := d.Options["position.left_right"]; value != "" && value != side {
				if b.ask(bikeQuestion("bikeSideMismatch", at, bikeSpan(m, at), "", "", "correct")) == "correct" {
					e.Moves[j].CorrectSide = true
					changed = true
				}
			}
		}
	}
	return changed
}

// A clarification must remain connected to its original installation.
// Cancellation and retyping can change the evidence without adding a move.
func (b *bikePlan) checkHistory() {
	for _, c := range b.conflicts() {
		b.ask(conflictQuestion(c))
	}
	b.checkRecordedPositions()
	b.checkPairCorrections()
}

func (b *bikePlan) checkRecordedPositions() {
	edits := map[workshop.Target][]time.Time{}
	for _, o := range b.after.Operations {
		if o.Kind == "edit" {
			edits[o.Target] = append(edits[o.Target], o.At)
		}
		b.checkPair(o)
	}
	for _, omission := range b.after.NewBikeOmissions(b.registry, b.before) {
		issue := bikeQuestion("bikePlace", omission.Start, omission.Mount, "", "")
		if !omission.End.IsZero() {
			issue.Parameters["end"] = omission.End
		}
		b.ask(issue)
	}
	for _, d := range b.after.Timeline.Direct {
		if (d.PositionReason == "precision" || d.PositionReason == "pair") && !d.ContinuesMount() {
			b.ask(bikeQuestion("bikePlace", d.Start, d, "", ""))
		}
		b.checkPosition(d, d.Start)
		changes := edits[workshopPart(d.PartID)]
		if d.BikePosition != "" {
			changes = slices.Concat(changes, edits[directParent(d)])
		}
		for _, at := range changes {
			if at.After(d.Start) && d.Window().Contains(at) {
				b.checkPosition(d, at)
			}
		}
	}
}

func (b *bikePlan) checkPosition(d workshop.DirectSpan, at time.Time) {
	def := b.after.DefinitionAt(workshopPart(d.PartID), at)
	family := workshop.BikePart(b.registry, def)
	// A remote or crank arm has no pre-position history. A retype or restore must
	// not introduce an attachment with an unspecified side.
	if d.BikePosition == "" {
		if family == workshop.BikeRemote || family == workshop.BikeArm {
			b.ask(bikeQuestion("bikePlace", at, d, "", ""))
		}
		return
	}
	if !d.ContinuesMount() {
		parent := b.after.DefinitionAt(directParent(d), at)
		if _, ok := workshop.BikePlace(b.registry, parent, def, d.Slot, d.BikePosition); !ok {
			b.ask(bikeQuestion("bikePlace", at, d, "", ""))
			return
		}
	}
	side := workshop.PartSide(d.BikePosition)
	if family == "" || family != workshop.BikePositionFamily(d.BikePosition) {
		b.ask(bikeQuestion("bikePlace", at, d, "", ""))
	} else if side != "" {
		if v := def.Options["position.left_right"]; v != "" && v != side {
			b.ask(bikeQuestion("bikeSideMismatch", at, d, "", ""))
		}
		if q, ok := def.Numbers["quantity"]; ok && q != 1 {
			b.ask(bikeQuestion("bikePair", at, d, "", ""))
		}
	}
}

func (b *bikePlan) hasReplacement(op workshop.Operation, m workshop.Move) bool {
	holder := b.after.Lifecycle.AtOrder(workshopPart(m.PartID), op.At, op.Order)
	return slices.ContainsFunc(b.after.RecordedMoves(op.ID), func(other workshop.Move) bool {
		if other.PartID == m.PartID || workshop.BikeSide(other.BikePosition) == "" || other.BikePosition == m.BikePosition || other.PositionReason != "mount" && other.PositionReason != "transfer" {
			return false
		}
		replacement := b.after.Lifecycle.AtOrder(workshopPart(other.PartID), op.At, op.Order)
		return holder.GearID != "" && holder.GearID == replacement.GearID || holder.ParentID != "" && holder.ParentID == replacement.ParentID
	})
}

// A correction may move the split in time, but may not turn one half
// into an independent replacement. Cancelling removes the whole event.
func (b *bikePlan) checkPairCorrections() {
	for _, op := range b.ops {
		if op.Kind != "move" || op.Supersedes == "" {
			continue
		}
		for _, m := range b.before.RecordedMoves(op.Supersedes) {
			if m.PositionReason == "pair" && !slices.ContainsFunc(b.after.RecordedMoves(op.ID), func(v workshop.Move) bool { return v.PartID == m.PartID && v.PositionReason == "pair" }) {
				b.ask(bikeQuestion("bikePair", op.At, bikeSpan(m, op.At), "", ""))
			}
		}
	}
}

func (s *workshopSnapshot) bikeHistoryIssues(after workshop.Projection, ops []workshop.Operation) []WorkshopIssue {
	if !slices.ContainsFunc(ops, func(op workshop.Operation) bool {
		switch op.Kind {
		case "move", "edit", "merge", "conversion", "cancel", "approve":
			return true
		}
		return false
	}) {
		return nil
	}
	b := bikePlan{registry: s.catalog.WorkshopCatalog(), before: s.projection, after: after, ops: ops, asked: map[string]bool{}}
	b.checkHistory()
	return b.issues
}

func (b *bikePlan) checkPair(o workshop.Operation) {
	for _, m := range b.after.RecordedMoves(o.ID) {
		if m.PositionReason == "pair" && !b.hasReplacement(o, m) {
			b.ask(bikeQuestion("bikePair", o.At, bikeSpan(m, o.At), "", ""))
		}
	}
}
