package workshop

import "time"

// reportedIntervals reads the consumption the account's own records stated
// for each imported interval when the takeover happened. Those records often
// lack a proven interval start, so the value can keep a reminder visible but
// never confirms that the work is due.
type reportedIntervals struct {
	at        time.Time
	intervals map[string]LegacyServiceInterval
	parts     map[string]LegacyItem
	work      map[string]LegacyServiceEvent
	lastLog   map[string]time.Time
}

func newReportedIntervals(p Projection) reportedIntervals {
	var r reportedIntervals
	if p.Legacy == nil || len(p.Legacy.Evidence.Services.Intervals) == 0 {
		return r
	}
	r.at = p.Legacy.At
	r.intervals = make(map[string]LegacyServiceInterval, len(p.Legacy.Evidence.Services.Intervals))
	for _, d := range p.Legacy.Evidence.Services.Intervals {
		r.intervals[LegacyTaskID(d.ID)] = d
	}
	r.work = make(map[string]LegacyServiceEvent, len(p.Legacy.Evidence.Services.Events))
	r.lastLog = map[string]time.Time{}
	for _, e := range p.Legacy.Evidence.Services.Events {
		r.work[e.ID] = e
		if e.At.After(r.lastLog[e.IntervalID]) {
			r.lastLog[e.IntervalID] = e.At
		}
	}
	r.parts = map[string]LegacyItem{}
	for _, item := range p.Legacy.Evidence.Items {
		if item.Target.Kind == PartTarget {
			r.parts[item.Target.ID] = item
		}
	}
	return r
}

// usage adds the uses since the takeover to the recorded consumption. It is
// empty when the records stated none or the evaluation predates them.
func (r reportedIntervals) usage(a ServiceTask, last ServiceEvent, x UsageIndex, asOf time.Time) (map[Metric]float64, error) {
	d, ok := r.intervals[a.ID]
	if !ok || asOf.Before(r.at) || r.removedLog(d, last) {
		return nil, nil
	}
	// Only the original interval can inherit the reminder. Work already
	// recorded at takeover belongs to it, but a new service resets it.
	if last.ID != "" {
		original := r.work[last.ID]
		if !last.Legacy || last.At.After(r.at) || original.IntervalID != d.ID || !original.At.Equal(last.At) {
			return nil, nil
		}
	} else if !a.UnknownStart && (!a.Start.Before(r.at) || !a.Start.Equal(d.LastServiceAt)) {
		// The snapshot cannot isolate usage since a different stated start.
		return nil, nil
	}
	item := r.parts[d.PartID]
	if d.Metric == ElapsedDays {
		since := d.LastServiceAt
		if since.IsZero() {
			since = item.InstalledAt
		}
		if since.IsZero() {
			return nil, nil
		}
		zone, err := LoadZone(a.Zone)
		if err != nil {
			return nil, err
		}
		return map[Metric]float64{ElapsedDays: float64(max(0, CalendarDays(since, asOf, zone)))}, nil
	}
	total := item.Values[d.Metric]
	if total == nil || !validAmount(*total) {
		return nil, nil
	}
	value := *total
	if d.LastValue != nil && validAmount(*d.LastValue) {
		value = max(0, value-*d.LastValue)
	}
	counters, err := x.Counters(CounterQuery{Target: a.Target, Mode: Running, Start: r.at, End: asOf.Add(time.Nanosecond)})
	if err != nil {
		return nil, err
	}
	return map[Metric]float64{d.Metric: value + counters[d.Metric].Minimum}, nil
}

// Once a recorded service has been removed or moved, the consumption
// cached for it cannot stand in for the preceding interval.
func (r reportedIntervals) removedLog(d LegacyServiceInterval, last ServiceEvent) bool {
	at := r.lastLog[d.ID]
	return !at.IsZero() && (last.ID == "" || last.At.Before(at))
}
