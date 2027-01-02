package database

import (
	"cmp"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopExchange is what one operation changed at one place: the part that
// left it, the part that came, or both for a replacement. GearID is the
// device the place belonged to at that instant, empty for an assembly in
// storage; ParentID and Slot name the place itself and Position the one it
// has on the device.
type WorkshopExchange struct {
	GearID        string         `json:"gearId,omitempty"`
	ParentID      string         `json:"parentId,omitempty"`
	Slot          string         `json:"slot,omitempty"`
	SlotLabels    catalog.Labels `json:"slotLabels,omitempty"`
	Position      string         `json:"position,omitempty"`
	RemovedPartID string         `json:"removedPartId,omitempty"`
	MountedPartID string         `json:"mountedPartId,omitempty"`
	// Moves of temporary occupants covered by this replacement, even across pages.
	IntermediateOperationIDs []string `json:"intermediateOperationIds,omitempty"`
	// RemovedSince and RemovedTotals cover the mounting that ended.
	RemovedSince        time.Time      `json:"removedSince,omitzero"`
	RemovedSinceUnknown bool           `json:"removedSinceUnknown,omitempty"`
	RemovedTotals       WorkshopTotals `json:"removedTotals,omitempty"`
	// GearTotals is the device's own reading at the change.
	GearTotals WorkshopTotals `json:"gearTotals,omitempty"`
	// Before and After are the device's activities around the change.
	Before *WorkshopActivityRef `json:"before,omitempty"`
	After  *WorkshopActivityRef `json:"after,omitempty"`
}

type WorkshopActivityRef struct {
	ActivityID string    `json:"activityId"`
	StartedAt  time.Time `json:"startedAt"`
}

type exchangeBatch struct {
	request string
	at      time.Time
}

// A correction stays in its original request. Include its other active
// operations at this instant even when a filter or page cuts the request.
func (x *workshopSelection) exchangeBatches(shown map[string]bool) map[exchangeBatch][]workshop.Operation {
	versions := make(map[string]workshop.Operation, len(x.history))
	for _, op := range x.history {
		versions[op.ID] = op
	}
	batch := func(op workshop.Operation) exchangeBatch {
		first := op
		for first.Supersedes != "" {
			first = versions[first.Supersedes]
		}
		return exchangeBatch{cmp.Or(first.RequestID, op.RequestID), op.At.UTC()}
	}
	selected := map[exchangeBatch][]workshop.Operation{}
	for _, op := range slices.Concat(x.v.Operations, x.v.Audit) {
		shown[op.ID] = true
		selected[batch(op)] = nil
	}
	for _, op := range x.projection.Operations {
		key := batch(op)
		if _, ok := selected[key]; !ok {
			continue
		}
		selected[key] = append(selected[key], op)
		if shown[op.ID] && key.request != op.RequestID {
			if x.v.Batches == nil {
				x.v.Batches = map[string]string{}
			}
			x.v.Batches[op.ID] = key.request
		}
	}
	return selected
}

func (x *workshopSelection) exchanges() error {
	if len(x.v.Operations)+len(x.v.Audit) == 0 {
		return nil
	}
	if _, err := x.mountStarts(); err != nil {
		return err
	}
	shown := map[string]bool{}
	ended, begun, children := indexExchanges(x.projection.Timeline.Direct)
	rides := x.exchangeRides()
	for batch, ops := range x.exchangeBatches(shown) {
		changes := map[string][]WorkshopExchange{}
		var bikes bikeExchanges
		for _, op := range ops {
			key := exchangeBoundary{batch.at, op.Order}
			left, came := x.carriedPositions(op, ended[key], begun[key], children)
			left = bikes.collect(x, op, left, true)
			came = bikes.collect(x, op, came, false)
			if shown[op.ID] {
				changes[op.ID] = x.pairExchanges(op, left, came)
			}
		}
		bikes.appendTo(changes, shown)
		for id, list := range changes {
			if len(list) == 0 {
				continue
			}
			if err := x.recordExchanges(id, batch.at, list, rides); err != nil {
				return err
			}
		}
	}
	return nil
}

func (x *workshopSelection) recordExchanges(id string, at time.Time, list []WorkshopExchange, rides map[string][]WorkshopActivityRef) error {
	for i := range list {
		if err := x.readExchange(&list[i], at, rides[list[i].GearID]); err != nil {
			return err
		}
	}
	if x.v.Exchanges == nil {
		x.v.Exchanges = map[string][]WorkshopExchange{}
	}
	x.v.Exchanges[id] = list
	return nil
}

// A bike position belongs to the bike regardless of which carrier brings
// it. Keep journal order and discard occupants that both arrived and left
// inside this request. A stored remote keeps its local place on its own handlebar.
type bikeExchange struct {
	WorkshopExchange
	opID string
}

type bikeExchangePlace struct{ gear, position, parent, slot string }

func (e bikeExchange) place() bikeExchangePlace {
	if workshop.IsBikeArmPosition(e.Position) {
		return bikeExchangePlace{position: e.Position, parent: e.ParentID}
	}
	if e.GearID == "" {
		return bikeExchangePlace{position: e.Position, parent: e.ParentID, slot: e.Slot}
	}
	return bikeExchangePlace{gear: e.GearID, position: e.Position}
}

type bikeExchanges struct {
	left, came   []bikeExchange
	intermediate map[bikeExchangePlace][]string
}

func (b *bikeExchanges) collect(x *workshopSelection, op workshop.Operation, spans []workshop.DirectSpan, ends bool) []workshop.DirectSpan {
	return slices.DeleteFunc(spans, func(d workshop.DirectSpan) bool {
		if d.BikePosition == "" {
			return false
		}
		e := x.place(d, op, ends)
		if e.GearID == "" && !workshop.IsBikeRemotePosition(e.Position) && !workshop.IsBikeArmPosition(e.Position) {
			return false
		}
		if ends {
			b.remove(bikeExchange{x.removal(op, d, e), op.ID})
		} else {
			e.MountedPartID = d.PartID
			b.came = append(b.came, bikeExchange{e, op.ID})
		}
		return true
	})
}

func (b *bikeExchanges) remove(out bikeExchange) {
	i := slices.IndexFunc(b.came, func(in bikeExchange) bool {
		return out.place() == in.place() && out.RemovedPartID == in.MountedPartID
	})
	if i >= 0 {
		if b.intermediate == nil {
			b.intermediate = make(map[bikeExchangePlace][]string)
		}
		place := out.place()
		b.intermediate[place] = append(b.intermediate[place], b.came[i].opID, out.opID)
		b.came = slices.Delete(b.came, i, i+1)
		return
	}
	b.left = append(b.left, out)
}

// A shared side alone cannot identify a replacement. Keep transfers as
// separate departures and arrivals for the same part, then pair only a
// single remaining departure with a single arrival at that place.
func (b bikeExchanges) remoteReplacements() map[string]string {
	// Only departures and arrivals without a counterpart can be a swap.
	parts := map[string]bikeExchange{}
	for _, e := range b.left {
		if workshop.IsBikeRemotePosition(e.Position) {
			parts[e.RemovedPartID] = e
		}
	}
	if len(parts) == 0 {
		return nil
	}
	for _, e := range b.came {
		if !workshop.IsBikeRemotePosition(e.Position) {
			continue
		}
		if _, moved := parts[e.MountedPartID]; moved {
			delete(parts, e.MountedPartID)
		} else {
			parts[e.MountedPartID] = e
		}
	}
	type occupants struct{ removed, mounted []string }
	byPlace := map[bikeExchangePlace]occupants{}
	for id, e := range parts {
		at := byPlace[e.place()]
		if e.RemovedPartID != "" {
			at.removed = append(at.removed, id)
		} else {
			at.mounted = append(at.mounted, id)
		}
		byPlace[e.place()] = at
	}
	pairs := map[string]string{}
	for _, at := range byPlace {
		if len(at.removed) == 1 && len(at.mounted) == 1 {
			pairs[at.removed[0]] = at.mounted[0]
		}
	}
	return pairs
}

// Prefer the departure's entry. A page showing only the arrival still
// needs the whole replacement, including the outgoing mounting's readings.
func (b bikeExchanges) appendTo(changes map[string][]WorkshopExchange, shown map[string]bool) {
	remotes := b.remoteReplacements()
	for _, out := range b.left {
		i := slices.IndexFunc(b.came, func(in bikeExchange) bool {
			if workshop.IsBikeRemotePosition(out.Position) {
				return remotes[out.RemovedPartID] == in.MountedPartID
			}
			return out.place() == in.place() && out.RemovedPartID != in.MountedPartID
		})
		if i >= 0 {
			in := b.came[i]
			out.MountedPartID = in.MountedPartID
			out.IntermediateOperationIDs = slices.Compact(b.intermediate[out.place()])
			if out.ParentID != in.ParentID {
				out.ParentID, out.Slot = "", ""
			}
			if !shown[out.opID] {
				out.opID = in.opID
			}
			b.came = slices.Delete(b.came, i, i+1)
		}
		if shown[out.opID] {
			changes[out.opID] = append(changes[out.opID], out.WorkshopExchange)
		}
	}
	for _, in := range b.came {
		if shown[in.opID] {
			changes[in.opID] = append(changes[in.opID], in.WorkshopExchange)
		}
	}
}

type exchangeBoundary struct {
	at    time.Time
	order int64
}

func indexExchanges(direct []workshop.DirectSpan) (map[exchangeBoundary][]workshop.DirectSpan, map[exchangeBoundary][]workshop.DirectSpan, map[string][]workshop.DirectSpan) {
	ended, begun := map[exchangeBoundary][]workshop.DirectSpan{}, map[exchangeBoundary][]workshop.DirectSpan{}
	children := map[string][]workshop.DirectSpan{}
	for _, d := range direct {
		if d.ParentID != "" {
			children[d.ParentID] = append(children[d.ParentID], d)
		}
		start := exchangeBoundary{d.Start.UTC(), d.StartOrder}
		if d.ContinuesMount() {
			// A clarification ends only the earlier description of the same
			// attachment. A confirmed pair yields just the replaced side.
			ended[start] = slices.DeleteFunc(ended[start], func(old workshop.DirectSpan) bool {
				return old.PartID == d.PartID
			})
			if d.PositionReason == "pair" {
				other := d
				other.BikePosition = workshop.BikeLeft
				if d.BikePosition == workshop.BikeLeft {
					other.BikePosition = workshop.BikeRight
				}
				ended[start] = append(ended[start], other)
			}
		} else {
			begun[start] = append(begun[start], d)
		}
		if !d.End.IsZero() {
			end := exchangeBoundary{d.End.UTC(), d.EndOrder}
			ended[end] = append(ended[end], d)
		}
	}
	return ended, begun, children
}

func (x *workshopSelection) exchangeRides() map[string][]WorkshopActivityRef {
	rides := map[string][]WorkshopActivityRef{}
	for _, u := range x.usage.uses {
		if u.Target.Kind == workshop.GearTarget && !u.Suppressed {
			rides[u.GearID] = append(rides[u.GearID], WorkshopActivityRef{ActivityID: u.ActivityID, StartedAt: u.StartedAt})
		}
	}
	for _, list := range rides {
		slices.SortFunc(list, func(a, b WorkshopActivityRef) int {
			return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.ActivityID, b.ActivityID))
		})
	}
	return rides
}

// A change of carrier can replace a bike position without directly moving
// either occupant. Follow only the unchanged attachments below moved parts.
func (x *workshopSelection) carriedPositions(op workshop.Operation, left, came []workshop.DirectSpan, children map[string][]workshop.DirectSpan) ([]workshop.DirectSpan, []workshop.DirectSpan) {
	seen := map[string]bool{}
	queue := slices.Concat(left, came)
	for len(queue) > 0 {
		parent := queue[0].PartID
		queue = queue[1:]
		if seen[parent] {
			continue
		}
		seen[parent] = true
		for _, d := range children[parent] {
			if !d.SpansChange(op.At, op.Order) {
				continue
			}
			queue = append(queue, d)
			switch workshop.BikePositionFamily(d.BikePosition) {
			case "", workshop.BikeArm:
				// Arm replacements belong to the same crankset, even in storage.
				continue
			}
			before := x.projection.Lifecycle.AtOrder(workshopPart(d.PartID), op.At, op.Order-1).GearID
			after := x.projection.Lifecycle.AtOrder(workshopPart(d.PartID), op.At, op.Order).GearID
			if before == after {
				continue
			}
			if before != "" {
				left = append(left, d)
			}
			if after != "" {
				came = append(came, d)
			}
		}
	}
	return left, came
}

func sameExchangePlace(from, to workshop.DirectSpan) bool {
	if from.PartID == to.PartID || directParent(from) != directParent(to) {
		return false
	}
	if from.BikePosition != "" || to.BikePosition != "" {
		return from.BikePosition == to.BikePosition
	}
	return from.Slot != "" && from.Slot == to.Slot
}

func (x *workshopSelection) removal(op workshop.Operation, d workshop.DirectSpan, e WorkshopExchange) WorkshopExchange {
	e.RemovedPartID, e.RemovedSince = d.PartID, d.MountedSince()
	for _, m := range x.mounts[d.PartID] {
		if m.GearID == e.GearID && m.End.Equal(op.At) && d.MountedSince().Before(op.At) {
			e.RemovedSince = m.Start
			e.RemovedSinceUnknown = x.legacyStarts.unknown(d.PartID, m.Start, workshopGear(m.GearID), x.position(d.PartID, m.Start))
			return e
		}
	}
	// The direct attachment can predate the assembly's time on the bike.
	if original, ok := spanAt(x.direct[d.PartID], e.RemovedSince); ok {
		e.RemovedSinceUnknown = x.legacyStarts.unknown(d.PartID, e.RemovedSince, directParent(original), original.Slot)
	}
	return e
}

// pairExchanges joins the part that left a place with the one that took it.
// Parts recorded without a position are joined only where a single part left
// and a single one came below the same parent; anything else stays apart.
func (x *workshopSelection) pairExchanges(op workshop.Operation, ended, begun []workshop.DirectSpan) []WorkshopExchange {
	out := make([]WorkshopExchange, len(ended), len(ended)+len(begun))
	came := slices.Clone(begun)
	pair := func(i int, fits func(workshop.DirectSpan) bool) bool {
		j := slices.IndexFunc(came, fits)
		if j < 0 {
			return false
		}
		if placed := x.place(came[j], op, false); out[i].Slot == "" {
			out[i].Slot, out[i].Position, out[i].SlotLabels = placed.Slot, placed.Position, placed.SlotLabels
		}
		out[i].MountedPartID = came[j].PartID
		came = slices.Delete(came, j, j+1)
		return true
	}
	var left []int
	for i, d := range ended {
		out[i] = x.removal(op, d, x.place(d, op, true))
		matched := pair(i, func(c workshop.DirectSpan) bool {
			return sameExchangePlace(d, c)
		})
		if !matched && d.BikePosition == "" {
			left = append(left, i)
		}
	}
	removed, mounted := map[workshop.Target]int{}, map[workshop.Target]int{}
	for _, i := range left {
		removed[directParent(ended[i])]++
	}
	for _, c := range came {
		mounted[directParent(c)]++
	}
	for _, i := range left {
		d := ended[i]
		if removed[directParent(d)] == 1 && mounted[directParent(d)] == 1 {
			pair(i, func(c workshop.DirectSpan) bool {
				return c.BikePosition == "" && directParent(c) == directParent(d) && c.PartID != d.PartID && (c.Slot == "" || d.Slot == "")
			})
		}
	}
	for _, d := range came {
		e := x.place(d, op, false)
		e.MountedPartID = d.PartID
		out = append(out, e)
	}
	return out
}

// place names where a span attaches its part as the operation ends or
// begins it.
func (x *workshopSelection) place(d workshop.DirectSpan, op workshop.Operation, ends bool) WorkshopExchange {
	order := op.Order
	if ends {
		order--
	}
	e := WorkshopExchange{ParentID: d.ParentID, Slot: d.Slot, Position: d.Slot}
	e.GearID = x.projection.Lifecycle.AtOrder(workshopPart(d.PartID), op.At, order).GearID
	if d.BikePosition != "" {
		e.Position = d.BikePosition
		return e
	}
	if side := x.meterArmSide(d, op.At, order); side != "" {
		e.Position = side
		return e
	}
	// A personal meter slot may share a key with a standard arm side.
	if workshop.IsBikeArmPosition(d.Slot) {
		holder := x.projection.DefinitionAt(directParent(d), op.At)
		if holder.Template != nil {
			slot, _ := holder.Template.Slot(d.Slot)
			e.SlotLabels = slot.Labels
		}
	}
	for _, s := range x.effective[d.PartID] {
		boundary := s.Start
		if ends {
			boundary = s.End
		}
		if s.GearID == e.GearID && s.Position != "" && boundary.Equal(op.At) {
			e.Position = s.Position
		}
	}
	return e
}

func (x *workshopSelection) readExchange(e *WorkshopExchange, at time.Time, rides []WorkshopActivityRef) error {
	var err error
	if e.RemovedPartID != "" && e.RemovedSince.Before(at) {
		e.RemovedTotals, err = x.usage.index.Counters(workshop.CounterQuery{Target: workshopPart(e.RemovedPartID), Mode: workshop.Period, Start: e.RemovedSince, End: at,
			StartUnknown: e.RemovedSinceUnknown, Openings: x.projection.Openings[workshopPart(e.RemovedPartID)]})
		if err != nil {
			return err
		}
	}
	if e.GearID == "" {
		return nil
	}
	gear := workshopGear(e.GearID)
	e.GearTotals, err = x.usage.index.Counters(workshop.CounterQuery{Target: gear, Mode: workshop.Lifetime, End: at, Openings: x.projection.Openings[gear]})
	if err != nil {
		return err
	}
	next, _ := slices.BinarySearchFunc(rides, at, func(r WorkshopActivityRef, at time.Time) int { return r.StartedAt.Compare(at) })
	if next > 0 {
		e.Before = &rides[next-1]
	}
	if next < len(rides) {
		e.After = &rides[next]
	}
	return nil
}
