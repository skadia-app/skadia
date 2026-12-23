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
