package workshop

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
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

func movingInterval(i *RotationInterval) *RotationInterval {
	if i == nil {
		return nil
	}
	return &RotationInterval{gearmetrics.LimitMetric(i.Metric), i.Limit}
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

func (e *Effects) taskDefaults(visit func([]catalog.TaskDefault)) {
	definition := func(d *AssemblyDefinition) {
		if d.Defaults != nil {
			visit(d.Defaults.Tasks)
		}
		if d.Template != nil {
			d.Template.VisitTasks(visit)
		}
	}
	if e.Catalog != nil {
		e.Catalog.VisitTasks(visit)
	}
	if e.Identity != nil {
		definition(&e.Identity.Definition)
	}
	if e.Legacy != nil {
		for i := range e.Legacy.Inventory {
			definition(&e.Legacy.Inventory[i].Definition)
		}
	}
}

// measureByMovingTime applies the rule to the suggestions the effects carry.
func (e *Effects) measureByMovingTime() {
	e.taskDefaults(func(tasks []catalog.TaskDefault) {
		for i := range tasks {
			tasks[i].Conditions = mergeElapsed(tasks[i].Conditions, func(c *catalog.TaskCondition) (*Metric, *float64) {
				return (*Metric)(&c.Metric), &c.Limit
			})
		}
	})
}

// LimitsElapsedTime reports a limit on elapsed time. A new change must name
// moving time instead of having its limit reinterpreted.
func (e *Effects) LimitsElapsedTime() bool {
	found := false
	check := func(m Metric) { found = found || gearmetrics.LimitMetric(m) != m }
	if e.Service != nil && e.Service.Task != nil {
		for _, c := range e.Service.Task.Conditions {
			check(c.Metric)
		}
	}
	if e.Rotation != nil && e.Rotation.Group.Interval != nil {
		check(e.Rotation.Group.Interval.Metric)
	}
	e.taskDefaults(func(tasks []catalog.TaskDefault) {
		for _, t := range tasks {
			for _, c := range t.Conditions {
				check(Metric(c.Metric))
			}
		}
	})
	return found
}
