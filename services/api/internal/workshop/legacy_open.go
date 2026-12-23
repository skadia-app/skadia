package workshop

import (
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// LegacyReview compares the review points of the takeover with today's
// history. The takeover lists its points once; whether one still needs the
// user follows from what has been recorded since, so cancelling an answer
// opens the point again.
type LegacyReview struct {
	p         Projection
	usage     UsageIndex
	conflicts []AssignmentConflict
	places    map[string][]placeEvent
	direct    map[string][]DirectSpan
	effective map[string][]Span
	items     map[Target]LegacyItem
	locations map[string]LegacyLocation
	starts    map[string][]time.Time // of the recorded locations of a part
	lifetimes map[Target]map[Metric]Counter
	swaps     map[string]LegacySwap
}

// placeEvent says where a part went or which status it got. The user stated
// it, unless the takeover derived it from the older records.
type placeEvent struct {
	at     time.Time
	order  int64
	stated bool
}

// NewLegacyReview needs the usage and the assignment conflicts of the same
// projection.
func (p Projection) NewLegacyReview(usage UsageIndex, conflicts []AssignmentConflict) *LegacyReview {
	r := &LegacyReview{p: p, usage: usage, conflicts: conflicts, places: map[string][]placeEvent{}, direct: map[string][]DirectSpan{},
		effective: map[string][]Span{}, items: map[Target]LegacyItem{}, locations: map[string]LegacyLocation{}, swaps: map[string]LegacySwap{},
		starts: map[string][]time.Time{}, lifetimes: map[Target]map[Metric]Counter{}}
	if p.Legacy == nil {
		return r
	}
	for _, c := range p.Changes {
		for _, m := range c.Moves {
			r.places[m.PartID] = append(r.places[m.PartID], placeEvent{c.At, c.Order, !strings.HasPrefix(c.ID, "legacy:")})
		}
	}
	carried := map[StatusChange]bool{}
	for _, l := range p.Legacy.Statuses {
		carried[StatusChange{Target: l.Target, At: l.At.UTC(), Order: l.Order, Source: l.Source}] = true
	}
	for _, s := range p.Statuses {
		// A confirmed proposal only names the gear and proves no place.
		if s.Target.Kind != PartTarget || s.State == StatusUnknown {
			continue
		}
		derived := carried[StatusChange{Target: s.Target, At: s.At.UTC(), Order: s.Order, Source: s.Source}]
		id := r.p.holder(s.Target).ID
		r.places[id] = append(r.places[id], placeEvent{s.At, s.Order, !derived})
	}
	for _, events := range r.places {
		slices.SortStableFunc(events, func(a, b placeEvent) int { return compareBoundary(a.at, a.order, b.at, b.order) })
	}
	for _, d := range p.Timeline.Direct {
		r.direct[d.PartID] = append(r.direct[d.PartID], d)
	}
	for _, s := range p.Timeline.Effective {
		r.effective[s.PartID] = append(r.effective[s.PartID], s)
	}
	e := p.Legacy.Evidence
	for _, item := range e.Items {
		r.items[item.Target] = item
	}
	for _, l := range e.Locations {
		r.locations[l.ID] = l
		r.starts[l.PartID] = append(r.starts[l.PartID], l.Start)
	}
	for _, s := range e.Swaps {
		r.swaps[s.ID] = s
	}
	return r
}

func (r *LegacyReview) part(id string) string { return r.p.holder(Target{PartTarget, id}).ID }
func (r *LegacyReview) gear(id string) string { return r.p.holder(Target{GearTarget, id}).ID }

// Open reports whether a point still needs the user.
func (r *LegacyReview) Open(c LegacyConflict) bool {
	if r.p.Legacy == nil {
		return false
	}
	target, point := r.p.holder(c.Target), LegacyPointOf(c.Code)
	switch point.Action {
	case LegacyActionNone:
		return false
	case LegacyActionBooking:
		return r.p.Costs.LegacyCostOpen(c)
	case LegacyActionMount:
		return !r.settled(c)
	}
	switch c.Code {
	case "activity_status_conflict":
		return target.Kind == GearTarget && slices.ContainsFunc(r.conflicts, func(a AssignmentConflict) bool { return a.GearID == target.ID })
	case "status_conflict":
		if target.Kind == PartTarget {
			return !r.stated(target.ID)
		}
		return !slices.ContainsFunc(r.p.Statuses, func(s StatusChange) bool { return r.p.holder(s.Target) == target })
	case LegacyInvalidTotal:
		return !r.readingStated(c, target)
	case "balance_conflict":
		return r.balanceOpen(c, target)
	}
	return true
}

// settled reports whether the history answers what a mount record left open.
func (r *LegacyReview) settled(c LegacyConflict) bool {
	part := r.part(c.Target.ID)
	switch c.Code {
	case "unconfirmed_mount", "parent_conflict", "parent_cycle":
		// Today's place is open, also when a dated location is behind it.
		return r.stated(part)
	case LegacyUnfitPlace:
		return r.stated(part) || !r.unfit(part)
	}
	if l, ok := r.locations[c.Record.ID]; ok && c.Record.Kind == legacyLocation {
		return r.answered(r.part(l.PartID), r.gear(l.GearID), Window{l.Start, l.End})
	}
	if s, ok := r.swaps[c.Record.ID]; ok && c.Record.Kind == legacySwap {
		if c.Code == "missing_removal" || c.Code == "overlap" || c.Code == "mount_conflict" {
			// The swap mounted the part; its next recorded place ends that.
			end := time.Time{}
			for _, start := range r.starts[c.Target.ID] {
				if start.After(s.At) && (end.IsZero() || start.Before(end)) {
					end = start
				}
			}
			return r.answered(r.part(c.Target.ID), r.gear(s.GearID), Window{s.At, end})
		}
		return r.swapSettled(c, s)
	}
	item := r.items[c.Target]
	if item.InstalledAt.IsZero() {
		// Today's place without a date.
		return r.stated(part)
	}
	// Two parts hold one position today. That the part was on the gear
	// before does not tell where it is.
	return (c.Code != "slot_conflict" || r.stated(part)) && r.answered(part, r.gear(item.GearID), Window{item.InstalledAt, item.RemovedAt})
}

func (r *LegacyReview) swapSettled(c LegacyConflict, s LegacySwap) bool {
	valid := !s.At.IsZero() && !s.At.After(r.p.Legacy.At)
	side := func(id string, incoming bool) bool {
		_, known := r.items[Target{PartTarget, id}]
		switch {
		case !known:
			// The other part was deleted or never named: whatever filled the
			// position answers for it.
			return valid && r.occupied(r.gear(s.GearID), s.Slot, s.At, !incoming)
		case !valid:
			return r.stated(r.part(id))
		case incoming:
			return r.answeredAt(r.part(id), r.gear(s.GearID), s.At, s.At)
		}
		return r.answeredBefore(r.part(id), r.gear(s.GearID), s.At)
	}
	if c.Target.Kind == PartTarget {
		return side(c.Target.ID, s.NewPartID == c.Target.ID)
	}
	return side(s.OldPartID, false) && side(s.NewPartID, true)
}

// unfit reports whether the part still sits, or sat, where its type does not
// go. The types as corrected since decide.
func (r *LegacyReview) unfit(part string) bool {
	d := r.p.Definitions[Target{PartTarget, part}]
	return slices.ContainsFunc(r.direct[part], func(s DirectSpan) bool {
		code := parentIssue(catalog.Registry{}, r.p.Definitions[directParent(s.ParentID, s.GearID)], d)
		return code != "" && !strings.HasPrefix(code, "unknown")
	}) || slices.ContainsFunc(r.effective[part], func(s Span) bool {
		return outerGearIssue(catalog.Registry{}, r.p.Definitions[Target{GearTarget, s.GearID}], d) != ""
	})
}

// stated reports whether the user recorded a place or status of the part.
func (r *LegacyReview) stated(part string) bool {
	return slices.ContainsFunc(r.places[part], func(e placeEvent) bool { return e.stated })
}

// answered reports whether the part's place is known all through a claimed
// mounting: a recorded mounting covers it, or the user stated within the
// window where the part went instead. Every remaining gap keeps the point.
func (r *LegacyReview) answered(part, gear string, w Window) bool {
	if w.End.IsZero() || w.End.After(r.p.Legacy.At) {
		w.End = r.p.Legacy.At
	}
	if w.Start.IsZero() || w.End.Before(w.Start) {
		return r.stated(part)
	}
	if !r.answeredAt(part, gear, w.Start, w.Start) {
		return false
	}
	for _, e := range r.places[part] {
		if e.at.After(w.Start) && e.at.Before(w.End) && !r.answeredAt(part, gear, e.at, w.Start) {
			return false
		}
	}
	// The assembly the part sits in can leave the gear on its own.
	for _, s := range r.effective[part] {
		if s.End.After(w.Start) && s.End.Before(w.End) && !r.answeredAt(part, gear, s.End, w.Start) {
			return false
		}
	}
	return true
}

func (r *LegacyReview) answeredAt(part, gear string, at, since time.Time) bool {
	last, known := r.last(part, func(e placeEvent) bool { return !e.at.After(at) })
	if slices.ContainsFunc(r.direct[part], func(d DirectSpan) bool { return d.Window().Contains(at) }) {
		return known && last.stated || slices.ContainsFunc(r.effective[part], func(s Span) bool { return s.GearID == gear && s.Window().Contains(at) })
	}
	return known && last.stated && !last.at.Before(since)
}

// answeredBefore concerns the time that ends at an instant, as before a swap.
func (r *LegacyReview) answeredBefore(part, gear string, at time.Time) bool {
	last, known := r.last(part, func(e placeEvent) bool { return e.at.Before(at) })
	return known && last.stated || slices.ContainsFunc(r.effective[part], func(s Span) bool {
		return s.GearID == gear && s.Start.Before(at) && (s.End.IsZero() || !s.End.Before(at))
	})
}

func (r *LegacyReview) last(part string, match func(placeEvent) bool) (placeEvent, bool) {
	for _, e := range slices.Backward(r.places[part]) {
		if match(e) {
			return e, true
		}
	}
	return placeEvent{}, false
}

func (r *LegacyReview) occupied(gear, slot string, at time.Time, before bool) bool {
	return slices.ContainsFunc(r.p.Timeline.Effective, func(s Span) bool {
		if s.GearID != gear || s.Position != slot {
			return false
		}
		if before {
			return s.Start.Before(at) && (s.End.IsZero() || !s.End.Before(at))
		}
		return s.Window().Contains(at)
	})
}

// readingStated reports whether the user recorded a counter reading. The
// takeover carries stored totals under the kind of their record.
func (r *LegacyReview) readingStated(c LegacyConflict, target Target) bool {
	opening, ok := r.p.Openings[target][c.Metric]
	return ok && !slices.ContainsFunc(r.p.Legacy.Openings, func(o LegacyOpening) bool {
		return r.p.holder(o.Target) == target && o.Metric == c.Metric && o.Source == opening.Source
	})
}

// balanceOpen repeats the takeover's comparison with today's activities; a
// recorded counter reading settles it in any case.
func (r *LegacyReview) balanceOpen(c LegacyConflict, target Target) bool {
	if r.readingStated(c, target) {
		return false
	}
	stored := r.items[c.Target].Values[c.Metric]
	if stored == nil {
		return true
	}
	if r.lifetimes[target] == nil {
		counters, err := r.usage.Counters(CounterQuery{Target: target, Mode: Lifetime, End: r.p.Legacy.At})
		if err != nil {
			return true
		}
		r.lifetimes[target] = counters
	}
	now := r.lifetimes[target][c.Metric]
	return now.Conflict || now.Value > *stored && !sameLegacyTotal(*stored, now.Value)
}
