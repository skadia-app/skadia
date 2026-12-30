package database

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (b *bikePlan) crankRemoval(part workshop.AssemblyDefinition, parent string, at time.Time) bool {
	switch workshop.BikePart(b.registry, part) {
	case workshop.BikeCrank, workshop.BikeArm:
		return true
	}
	return parent != "" && workshop.IsCrankMeter(b.registry, part, b.after.DefinitionAt(workshopPart(parent), at))
}

// Pair cranksets at their bike or, in storage, on their immediate frame.
// The arm's own seat, in contrast, never crosses a crankset boundary.
func (b *bikePlan) cranksetsAt(at time.Time, steps []bikeStep) {
	var questions []bikeTransfer
	for _, pair := range b.cranksetPairs(at, steps) {
		questions = append(questions, b.crankChildren(at, steps, pair[0], pair[1], "")...)
	}
	if len(questions) > 0 {
		b.applyTransfers(steps[len(steps)-1].index, questions)
	}
}

func (b *bikePlan) cranksetPairs(at time.Time, steps []bikeStep) [][2]string {
	type seat struct {
		holder workshop.Target
		before bool
	}
	seats := map[seat]string{}
	var result [][2]string
	remember := func(t workshop.Target, id string, before bool) {
		if other := seats[seat{t, !before}]; other != "" && other != id {
			if before {
				result = append(result, [2]string{id, other})
			} else {
				result = append(result, [2]string{other, id})
			}
		}
		seats[seat{t, before}] = id
	}
	for _, s := range b.after.Timeline.Effective {
		if !s.End.Equal(at) && !s.Start.Equal(at) {
			continue
		}
		if workshop.BikePart(b.registry, b.after.DefinitionAt(workshopPart(s.PartID), at)) != workshop.BikeCrank {
			continue
		}
		if b.carrierOperation(steps, s, s.Start.Equal(at)) >= 0 {
			remember(workshopGear(s.GearID), s.PartID, s.End.Equal(at))
		}
	}
	for _, d := range b.after.Timeline.Direct {
		if b.storedCrankBoundary(d, at, steps) {
			remember(workshopPart(d.ParentID), d.PartID, d.End.Equal(at))
		}
	}
	return result
}

// A stored frame has no effective gear. Read the actual holder immediately
// before removal or just after installation, excluding intermediate moves.
func (b *bikePlan) storedCrankBoundary(d workshop.DirectSpan, at time.Time, steps []bikeStep) bool {
	if d.ParentID == "" || d.Start.Equal(d.End) {
		return false
	}
	position := d.BikePosition
	if position == "" {
		position = workshop.BikePart(b.registry, b.after.DefinitionAt(workshopPart(d.PartID), at))
	}
	if position != workshop.BikeCrank {
		return false
	}
	var order int64
	switch {
	case d.Start.Equal(at) && stepIndex(steps, d.StartOrder) >= 0:
		order = d.StartOrder
	case d.End.Equal(at) && stepIndex(steps, d.EndOrder) >= 0:
		order = d.EndOrder - 1
	default:
		return false
	}
	return b.after.Lifecycle.AtOrder(workshopPart(d.PartID), at, order).GearID == ""
}

func stepIndex(steps []bikeStep, order int64) int {
	return slices.IndexFunc(steps, func(s bikeStep) bool { return s.order == order })
}

func (b *bikePlan) crankMetersAt(at time.Time, steps []bikeStep) {
	var questions []bikeTransfer
	for _, swap := range workshop.CrankExchanges(b.after.Timeline, at, steps[0].order, steps[len(steps)-1].order) {
		i := stepIndex(steps, swap.Old.EndOrder)
		if i < 0 || stepIndex(steps, swap.New.StartOrder) < 0 {
			continue
		}
		if b.correctingCrank(swap, b.ops[steps[i].index]) {
			continue
		}
		questions = append(questions, b.crankChildren(at, steps, swap.Old.PartID, swap.New.PartID, swap.Old.BikePosition)...)
	}
	if len(questions) > 0 {
		b.applyTransfers(steps[len(steps)-1].index, questions)
	}
}

// A retained meter has no move of its own. Its original decision applies
// only while the same attachments enter the corrected exchange.
func (b *bikePlan) correctingCrank(swap workshop.CrankExchange, op workshop.Operation) bool {
	key := b.before.RecordedCrankExchange(op.Supersedes)
	if key == "" {
		return false
	}
	old := b.crankMeterSources(b.before, key, swap.Old.PartID)
	next := b.crankMeterSources(b.after, key, swap.Old.PartID)
	if !maps.Equal(old, next) {
		b.ask(crankBlocked(op, op.At))
	}
	return true
}

type crankMeterSource struct {
	slot  string
	start time.Time
}

func (b *bikePlan) crankMeterSources(p workshop.Projection, key, arm string) map[string]crankMeterSource {
	sources := map[string]crankMeterSource{}
	for _, op := range p.Operations {
		if op.Kind != "move" || p.RecordedCrankExchange(op.ID) != key {
			continue
		}
		for _, d := range p.Timeline.Direct {
			if d.ParentID == arm && d.ContainsOrder(op.At, op.Order-1) && workshop.IsPowerMeter(b.registry, p.DefinitionAt(workshopPart(d.PartID), op.At)) {
				sources[d.PartID] = crankMeterSource{d.Slot, d.Start}
			}
		}
		break
	}
	return sources
}

func (b *bikePlan) crankChildren(at time.Time, steps []bikeStep, old, next, side string) []bikeTransfer {
	var questions []bikeTransfer
	var equipped []string
	places := map[string]string{}
	arms := side == ""
	code := "bikeCrankMeter"
	if arms {
		code = "bikeCrankArm"
	}
	gear := b.after.Lifecycle.At(workshopPart(next), at).GearID
	for _, d := range b.after.Timeline.Direct {
		if (d.ParentID != old && d.ParentID != next) || !d.ContainsOrder(at, steps[len(steps)-1].order) {
			continue
		}
		part := b.after.DefinitionAt(workshopPart(d.PartID), at)
		family := workshop.BikePart(b.registry, part)
		if arms && family != workshop.BikeArm || !arms && !workshop.IsPowerMeter(b.registry, part) {
			continue
		}
		if d.ParentID == next {
			equipped = append(equipped, d.PartID)
			places[d.PartID] = cmp.Or(d.BikePosition, d.Slot)
			continue
		}
		if !d.ContainsOrder(at, steps[0].order-1) {
			continue
		}
		if _, j := b.at(at, d.PartID); j >= 0 {
			continue
		}
		issue := bikeQuestion(code, at, d, old, next, "stay")
		issue.Parameters["gearId"] = gear
		issue.Parameters["position"] = cmp.Or(side, d.BikePosition)
		issue.Key += ":" + gear + ":" + side
		q := bikeTransfer{issue: issue, source: d, moves: map[string]workshop.Move{}}
		b.transferChoices(&q, workshop.Span{PartID: next, Start: at}, part, family)
		questions = append(questions, q)
	}
	for _, q := range questions {
		if len(equipped) > 0 {
			q.issue.Parameters["equipped"] = equipped
			q.issue.Parameters["equippedPositions"] = places
		}
	}
	return questions
}

// A retired carrier may keep existing attachments. Show the consequence
// for every retained arm and meter, including meters one level further down.
func (b *bikePlan) retiredCranks() error {
	for _, op := range b.ops {
		if op.Kind != "status" || op.Target.Kind != workshop.PartTarget {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return err
		}
		if e.State != workshop.StatusRetired {
			continue
		}
		family := workshop.BikePart(b.registry, b.after.DefinitionAt(op.Target, op.At))
		if family != workshop.BikeArm && family != workshop.BikeCrank {
			continue
		}
		b.confirmCrankContents(op)
	}
	return nil
}

func (b *bikePlan) confirmCrankContents(op workshop.Operation) {
	for _, d := range b.after.Timeline.Direct {
		if d.ParentID == "" || !d.Window().Contains(op.At) {
			continue
		}
		part := b.after.DefinitionAt(workshopPart(d.PartID), op.At)
		if workshop.BikePart(b.registry, part) != workshop.BikeArm && !workshop.IsPowerMeter(b.registry, part) {
			continue
		}
		parent := workshopPart(d.ParentID)
		if parent != op.Target && (workshop.BikePart(b.registry, b.after.DefinitionAt(parent, op.At)) != workshop.BikeArm || b.after.Lifecycle.At(parent, op.At).ParentID != op.Target.ID) {
			continue
		}
		b.ask(bikeQuestion("bikeCrankRetire", op.At, d, op.Target.ID, "", "stay"))
	}
}
