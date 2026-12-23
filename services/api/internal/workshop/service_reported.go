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
func (r reportedIntervals) usage(a ServiceTask, x UsageIndex, asOf time.Time) (map[Metric]float64, error) {
	d, ok := r.intervals[a.ID]
	if !ok || asOf.Before(r.at) {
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
