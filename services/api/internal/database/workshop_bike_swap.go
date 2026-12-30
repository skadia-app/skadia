package database

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Keep the request index for writing and the journal rank for reading.
// Corrections and order anchors can make these differ at the same instant.
type bikeStep struct {
	index int
	order int64
}

func (b *bikePlan) swaps(history []workshop.Operation) error {
	return b.eachMoveInstant(history, b.swapsAt)
}

func (b *bikePlan) eachMoveInstant(history []workshop.Operation, visit func(time.Time, []bikeStep)) error {
	indices := map[string]int{}
	for i, e := range b.effects {
		if len(e.Moves) > 0 {
			indices[b.ops[i].ID] = i
		}
	}
	// Active operations are ordered by effective time, then journal rank.
	// Replay confirmed transfers between instants, never between two bikes
	// exchanging their carriers at the same instant.
	var at time.Time
	var steps []bikeStep
	for _, op := range b.after.Operations {
		i, ok := indices[op.ID]
		if !ok {
			continue
		}
		if len(steps) != 0 && !at.Equal(op.At) {
			visit(at, steps)
			if b.changed {
				if err := b.refresh(history); err != nil {
					return err
				}
			}
			steps = steps[:0]
		}
		at = op.At
		steps = append(steps, bikeStep{i, op.Order})
	}
	if len(steps) > 0 {
		visit(at, steps)
	}
	return nil
}

// A carrier can arrive on an assembly without changing its own direct
// attachment. Compare its effective gear on either side of the instant,
// ignoring a mere change of position on the same bike.
func (b *bikePlan) swapsAt(at time.Time, steps []bikeStep) {
	leaving, arriving := map[string]string{}, map[string]string{}
	for _, s := range b.after.Timeline.Effective {
		if s.End.Equal(at) {
			leaving[s.PartID] = s.GearID
		}
		if s.Start.Equal(at) {
			arriving[s.PartID] = s.GearID
		}
	}
	var questions []bikeTransfer
	index := -1
	for _, next := range b.after.Timeline.Effective {
		if !next.Start.Equal(at) || leaving[next.PartID] == next.GearID {
			continue
		}
		kind := workshop.BikeCarrier(b.registry, b.after.DefinitionAt(workshopPart(next.PartID), at))
		if kind == "" {
			continue
		}
		i := b.carrierOperation(steps, next, true)
		if i < 0 {
			continue
		}
		for _, old := range b.after.Timeline.Effective {
			if old.End.Equal(at) && old.GearID == next.GearID && arriving[old.PartID] != old.GearID &&
				workshop.BikeCarrier(b.registry, b.after.DefinitionAt(workshopPart(old.PartID), at)) == kind &&
				b.carrierOperation(steps, old, false) >= 0 {
				questions = append(questions, b.swapChildren(kind, old, next)...)
				index = max(index, i)
			}
		}
	}
	if len(questions) > 0 {
		b.applyTransfers(steps[index].index, questions)
	}
}

// Both effective gear changes must belong to this request. A recorded
// removal at the same instant, even followed by another detach, is separate.
func (b *bikePlan) carrierOperation(steps []bikeStep, span workshop.Span, arriving bool) int {
	target := workshopPart(span.PartID)
	for i, step := range slices.Backward(steps) {
		at := b.ops[step.index].At
		before := b.after.Lifecycle.AtOrder(target, at, step.order-1).GearID
		after := b.after.Lifecycle.AtOrder(target, at, step.order).GearID
		if before != after && (arriving && after == span.GearID || !arriving && before == span.GearID) {
			return i
		}
	}
	return -1
}

func (b *bikePlan) swapChildren(kind string, old, next workshop.Span) []bikeTransfer {
	at := next.Start
	var questions []bikeTransfer
	for _, d := range b.after.Timeline.Direct {
		direct := d.GearID == old.GearID
		if !d.Start.Before(at) || !d.Window().Contains(at) || (!direct && d.ParentID != old.PartID) {
			continue
		}
		if _, j := b.at(at, d.PartID); j >= 0 {
			continue
		}
		part := b.after.DefinitionAt(workshopPart(d.PartID), at)
		family := workshop.BikePart(b.registry, part)
		if kind == "frame" && family != workshop.BikeCrank && family != workshop.BikeBracket || direct && kind == "handlebar" && family != workshop.BikeShifter && family != workshop.BikeRemote {
			continue
		}
		code := "bikeHandlebar"
		if direct {
			code = "bikeDirect"
		}
		issue := bikeQuestion(code, at, d, old.PartID, next.PartID, "stay")
		issue.Parameters["gearId"] = next.GearID
		issue.Key += ":" + next.GearID + ":" + next.Position
		q := bikeTransfer{issue: issue, source: d, moves: map[string]workshop.Move{}}
		b.transferChoices(&q, next, part, family)
		questions = append(questions, q)
	}
	return questions
}

func (b *bikePlan) store(i int, d workshop.DirectSpan) {
	m := workshop.Move{PartID: d.PartID}
	def := b.after.DefinitionAt(workshopPart(d.PartID), b.ops[i].At)
	b.normalizeRemoval(&m, def, d.ParentID, b.ops[i].At, true)
	b.write(i, m)
}

func (b *bikePlan) conflicts() []workshop.BikeConflict {
	return slices.Concat(b.after.NewBikeDisplacements(b.registry, b.before), workshop.BikeConflicts(b.registry, b.before, b.after))
}

func conflictQuestion(c workshop.BikeConflict) WorkshopIssue {
	a, z := c.First, c.Second
	if z.BikePosition == "" && a.BikePosition != "" {
		a, z = z, a
	}
	issue := bikeQuestion("bikeConflict", c.Start, a, z.PartID, "")
	issue.Key += ":" + z.Start.Format(time.RFC3339Nano) + ":" + z.ParentID + ":" + z.GearID + ":" + z.Slot + ":" + z.BikePosition + ":" + c.Holder.ID
	issue.Parameters["position"] = cmp.Or(a.BikePosition, z.BikePosition)
	issue.Parameters["otherParentId"] = z.ParentID
	if c.Holder.Kind == workshop.GearTarget {
		issue.Parameters["gearId"] = c.Holder.ID
	}
	delete(issue.Parameters, "end")
	if !c.End.IsZero() {
		issue.Parameters["end"] = c.End
	}
	return issue
}

// A decision may reveal another conflict, for example when moving a child
// onto a pre-equipped handlebar. Recheck the new arrangement before offering
// further choices. Never detach a part that was just created by the request.
func (b *bikePlan) resolveConflicts() bool {
	for _, c := range b.conflicts() {
		issue := conflictQuestion(c)
		d, other := c.First, c.Second
		if issue.Target.ID != d.PartID {
			d, other = other, d
		}
		i, j := b.at(c.Start, other.PartID)
		if i < 0 {
			b.ask(issue)
			continue
		}
		b.conflictChoices(&issue, c.Start, d, other, j >= 0)
		answer := b.ask(issue)
		switch answer {
		case "store":
			b.store(i, d)
		case "storeOther":
			b.store(i, other)
		case "left", "right", "pairLeft", "pairRight":
			m := bikeMoveAt(d)
			m.PositionReason = "precision"
			if other.BikePosition == workshop.BikeRight {
				m.BikePosition = workshop.BikeLeft
			} else {
				m.BikePosition = workshop.BikeRight
			}
			if answer == "pairLeft" || answer == "pairRight" {
				m.PositionReason = "pair"
			}
			b.write(i, m)
		default:
			continue
		}
		return true
	}
	return false
}

func (b *bikePlan) conflictChoices(issue *WorkshopIssue, at time.Time, d, other workshop.DirectSpan, replacement bool) {
	canStore := func(s workshop.DirectSpan) bool {
		_, named := b.at(at, s.PartID)
		return named < 0 && b.before.Timeline.AttachedBefore(s.PartID, at, math.MaxInt64)
	}
	if canStore(d) {
		issue.Choices = append(issue.Choices, "store")
	}
	if canStore(other) {
		issue.Choices = append(issue.Choices, "storeOther")
	}
	if d.BikePosition == "" && workshop.IsBikeShifter(b.registry, b.after.DefinitionAt(workshopPart(d.PartID), at)) && canStore(d) && workshop.BikeSide(other.BikePosition) != "" {
		issue.Code = "bikeUnclear"
		left := other.BikePosition == workshop.BikeRight
		single, pair := "right", "pairRight"
		if left {
			single, pair = "left", "pairLeft"
		}
		if !d.End.Equal(at) {
			issue.Choices = append(issue.Choices, single)
			if replacement && other.Start.Equal(at) {
				issue.Choices = append(issue.Choices, pair)
			}
		}
	}
}
