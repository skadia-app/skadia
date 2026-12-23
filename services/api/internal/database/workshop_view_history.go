package database

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (x *workshopSelection) evidence() error {
	q, v := x.q, x.v
	if q.Part == "" && q.Gear == "" {
		return nil
	}
	target := workshopGear(q.Gear)
	if q.Part != "" {
		target = workshopPart(q.Part)
	}
	var interval workshop.Window
	if q.Interval != "" {
		start, err := time.Parse(time.RFC3339Nano, q.Interval)
		if err != nil {
			return invalidWorkshop(WorkshopInvalidQuery, err)
		}
		// A mounting first, then a span at a position within it.
		spans := make([]workshop.Span, 0, len(x.mounts[q.Part])+len(x.effective[q.Part]))
		for _, m := range x.mounts[q.Part] {
			spans = append(spans, m.Span)
		}
		for _, s := range append(spans, x.effective[q.Part]...) {
			if s.Start.Equal(start) && x.matchSpan(s) && v.Range.Overlaps(s.Window()) {
				interval = v.Range.Clip(s.Window())
				v.IntervalTotals, err = x.usage.index.Counters(workshop.CounterQuery{Target: target, Mode: workshop.Period, Start: interval.Start, End: interval.End,
					Openings: x.projection.Openings[target]})
				if err != nil {
					return err
				}
				break
			}
		}
		if interval.Start.IsZero() {
			return ErrWorkshopTarget
		}
	}
	// Inspect all role overrides for the requested page, without repeating
	// the assignment scan for each activity.
	type key struct{ activity, gear string }
	page := map[key]int{}
	// Preserve a suppressed parent assignment in the gear evidence only. Its
	// readings explain the exclusion, even if the legs are outside the period.
	uses := x.usage.uses
	for i := range uses {
		u := uses[i]
		if q.Order == "desc" {
			u = uses[len(uses)-1-i]
		}
		if u.Target != target || !x.matchGear(u.GearID) || !v.Range.Contains(u.StartedAt) || !interval.Contains(u.StartedAt) {
			continue
		}
		// A chosen interval decides the location, even where its
		// position was not documented yet.
		if q.Part != "" && q.Position != "" && q.Position != u.Position && interval.Start.IsZero() {
			continue
		}
		if !x.include("evidence", &v.Counts.Evidence) {
			continue
		}
		e := WorkshopEvidence{Target: u.Target, GearID: u.GearID, Position: u.Position, ActivityID: u.ActivityID,
			FirstActivityID: u.FirstActivityID, SessionID: u.SessionID, StartedAt: u.StartedAt, EndedAt: u.EndedAt, Suppressed: u.Suppressed,
			Provisional: u.Provisional, Readings: map[workshop.Metric]workshop.Reading{}}
		for _, metric := range workshop.UsageMetrics() {
			e.Readings[metric] = u.Reading(metric)
			if !u.Suppressed && u.StartedAt.Before(x.projection.Openings[target][metric].At) {
				e.CoveredByOpening = append(e.CoveredByOpening, metric)
			}
		}
		page[key{u.ActivityID, u.GearID}] = len(v.Evidence)
		v.Evidence = append(v.Evidence, e)
	}
	if len(page) > 0 {
		for _, a := range x.assignments {
			if a.DistanceMOverride == nil && a.MovingTimeSOverride == nil {
				continue
			}
			if i, ok := page[key{a.ActivityID, a.GearID}]; ok {
				e := &v.Evidence[i]
				e.Overrides = append(e.Overrides, WorkshopOverride{AssignmentID: a.AssignmentID, RoleKey: a.RoleKey, DistanceM: a.DistanceMOverride, MovingTimeS: a.MovingTimeSOverride})
			}
		}
	}
	return nil
}
