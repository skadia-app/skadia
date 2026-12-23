package workshop

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// Hours of use are moving time. Limits recorded while elapsed time was still
// offered keep their number of hours and are measured on moving time from now
// on. The journal itself stays as it was written: only the replayed state
// changes, and recorded readings and balances of elapsed time are never
// turned into moving time.

// movingConditions measures elapsed limits on moving time. If the task also
// limits moving time, the lower limit is the one that is due first.
func movingConditions(in []MaintenanceCondition) []MaintenanceCondition {
	return mergeElapsed(in, func(c *MaintenanceCondition) (*Metric, *float64) { return &c.Metric, &c.Limit })
}

func mergeElapsed[C any](in []C, fields func(*C) (*Metric, *float64)) []C {
	elapsed := func(c C) bool { m, _ := fields(&c); return gearmetrics.LimitMetric(*m) != *m }
	if !slices.ContainsFunc(in, elapsed) {
		return in
	}
	out := make([]C, 0, len(in))
	for _, c := range in {
		metric, limit := fields(&c)
		*metric = gearmetrics.LimitMetric(*metric)
		i := slices.IndexFunc(out, func(o C) bool { m, _ := fields(&o); return *m == *metric })
		if i < 0 || *metric != MovingTimeS {
			out = append(out, c)
		} else if _, kept := fields(&out[i]); *limit < *kept {
			out[i] = c // With the reminder that belongs to this limit.
		}
	}
	return out
}
