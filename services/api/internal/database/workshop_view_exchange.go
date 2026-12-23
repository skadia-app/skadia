package database

import (
	"cmp"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopExchange is what one operation changed at one place: the part that
// left it, the part that came, or both for a replacement. GearID is the
// device the place belonged to at that instant, empty for an assembly in
// storage; ParentID and Slot name the place itself and Position the one it
// has on the device.
type WorkshopExchange struct {
	GearID        string `json:"gearId,omitempty"`
	ParentID      string `json:"parentId,omitempty"`
	Slot          string `json:"slot,omitempty"`
	Position      string `json:"position,omitempty"`
	RemovedPartID string `json:"removedPartId,omitempty"`
	MountedPartID string `json:"mountedPartId,omitempty"`
	// RemovedSince and RemovedTotals cover the mounting that ended.
	RemovedSince  time.Time      `json:"removedSince,omitzero"`
	RemovedTotals WorkshopTotals `json:"removedTotals,omitempty"`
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

// exchanges describes the operations of the page that moved parts, and names
// the batch a corrected operation was first recorded in. A correction is a
// request of its own; without its first batch it would fall apart from the
// entries it was recorded with.
func (x *workshopSelection) exchanges() error {
	v := x.v
	shown := map[string]bool{}
	for _, op := range slices.Concat(v.Operations, v.Audit) {
		shown[op.ID] = true
	}
	// A corrected or cancelled version moves nothing any more, and a
	// correction takes the order of the entry it replaces.
	var ops []workshop.Operation
	for _, op := range x.projection.Operations {
		if shown[op.ID] {
			ops = append(ops, op)
		}
	}
	if len(ops) == 0 {
		return nil
	}
	versions := make(map[string]workshop.Operation, len(x.history))
	for _, op := range x.history {
		versions[op.ID] = op
	}
	type boundary struct {
		at    time.Time
		order int64
	}
	ended, begun := map[boundary][]workshop.DirectSpan{}, map[boundary][]workshop.DirectSpan{}
	for _, d := range x.projection.Timeline.Direct {
		start := boundary{d.Start.UTC(), d.StartOrder}
		begun[start] = append(begun[start], d)
		if !d.End.IsZero() {
			end := boundary{d.End.UTC(), d.EndOrder}
			ended[end] = append(ended[end], d)
		}
	}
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
	for _, op := range ops {
		first := op
		for first.Supersedes != "" {
			first = versions[first.Supersedes]
		}
		if first.RequestID != "" && first.RequestID != op.RequestID {
			if v.Batches == nil {
				v.Batches = map[string]string{}
			}
			v.Batches[op.ID] = first.RequestID
		}
		key := boundary{op.At.UTC(), op.Order}
		list := x.pairExchanges(op, ended[key], begun[key])
		for i := range list {
			if err := x.readExchange(&list[i], op.At, rides[list[i].GearID]); err != nil {
				return err
			}
		}
		if len(list) > 0 {
			if v.Exchanges == nil {
				v.Exchanges = map[string][]WorkshopExchange{}
			}
			v.Exchanges[op.ID] = list
		}
	}
	return nil
}

// pairExchanges joins the part that left a place with the one that took it.
// Parts recorded without a position are joined only where a single part left
// and a single one came below the same parent; anything else stays apart.
func (x *workshopSelection) pairExchanges(op workshop.Operation, ended, begun []workshop.DirectSpan) []WorkshopExchange {
	type parent struct{ gear, part string }
	of := func(d workshop.DirectSpan) parent { return parent{d.GearID, d.ParentID} }
	out := make([]WorkshopExchange, len(ended), len(ended)+len(begun))
	came := slices.Clone(begun)
	pair := func(i int, fits func(workshop.DirectSpan) bool) bool {
		j := slices.IndexFunc(came, fits)
		if j < 0 {
			return false
		}
		if placed := x.place(came[j], op, false); out[i].Slot == "" {
			out[i].Slot, out[i].Position = placed.Slot, placed.Position
		}
		out[i].MountedPartID = came[j].PartID
		came = slices.Delete(came, j, j+1)
		return true
	}
	var left []int
	for i, d := range ended {
		out[i] = x.place(d, op, true)
		out[i].RemovedPartID, out[i].RemovedSince = d.PartID, d.Start
		for _, m := range x.mounts[d.PartID] {
			if m.End.Equal(op.At) {
				out[i].RemovedSince = m.Start
			}
		}
		if d.Slot == "" || !pair(i, func(c workshop.DirectSpan) bool { return of(c) == of(d) && c.Slot == d.Slot }) {
			left = append(left, i)
		}
	}
	removed, mounted := map[parent]int{}, map[parent]int{}
	for _, i := range left {
		removed[of(ended[i])]++
	}
	for _, c := range came {
		mounted[of(c)]++
	}
	for _, i := range left {
		d := ended[i]
		if removed[of(d)] == 1 && mounted[of(d)] == 1 {
			pair(i, func(c workshop.DirectSpan) bool {
				return of(c) == of(d) && c.PartID != d.PartID && (c.Slot == "" || d.Slot == "")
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
			Openings: x.projection.Openings[workshopPart(e.RemovedPartID)]})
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
