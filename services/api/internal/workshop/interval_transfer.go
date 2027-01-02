package workshop

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// Recurring intervals belong to the position, so a compatible part without a
// record of its own continues those of the part it replaces. The editor in
// frontend/src/components/gear/workshop applies the same rule; both are
// tested with testdata/interval_transfer.json.

// TakesOverIntervals reports whether a part takes over the recurring intervals
// of old by itself. One that was used or maintained has its own state.
func (l ServiceLedger) TakesOverIntervals(r catalog.Registry, old, part AssemblyDefinition, lifetime map[Metric]Counter) bool {
	for _, c := range lifetime {
		if c.Value > 0 {
			return false
		}
	}
	return TypesFit(r, old, part) &&
		!slices.ContainsFunc(l.Tasks, func(t ServiceTask) bool { return t.Target == part.Target }) &&
		!slices.ContainsFunc(l.Series, func(s ServiceSeries) bool { return s.Target == part.Target })
}

// Recurring reports whether the task is an interval another part can continue.
func (t ServiceTask) Recurring() bool {
	return !t.OneOff && t.Date == "" && len(t.Conditions) > 0 && !t.InvalidDefinition
}

// Continue returns the interval for a part that takes it over at an instant.
// It counts from then, also days, whatever the part was before.
func (t ServiceTask) Continue(at time.Time, zone string) TaskDefinition {
	return TaskDefinition{Key: t.Key, Name: t.Name, Start: at, StartStated: true, Zone: zone, WarningPercent: t.WarningPercent, Conditions: slices.Clone(t.Conditions)}
}

// SameInterval compares the limits of recurring tasks without changing their
// display order. A missing warning uses the catalog default.
func (t TaskDefinition) SameInterval(other TaskDefinition) bool {
	if catalog.WarningPercent(t.WarningPercent) != catalog.WarningPercent(other.WarningPercent) || len(t.Conditions) != len(other.Conditions) {
		return false
	}
	counts := make(map[MaintenanceCondition]int, len(t.Conditions))
	for _, c := range t.Conditions {
		counts[c]++
	}
	for _, c := range other.Conditions {
		if counts[c] == 0 {
			return false
		}
		counts[c]--
	}
	return true
}
