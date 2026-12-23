// Package gearmetrics defines the usage readings of equipment and parts once:
// their keys, their order, what their values count and where each applies.
package gearmetrics

import "slices"

type Metric string

const (
	DistanceM      Metric = "distance_m"
	MovingTimeS    Metric = "moving_time_s"
	ElapsedTimeS   Metric = "elapsed_time_s"
	ElevationGainM Metric = "elevation_gain_m"
	ElevationLossM Metric = "elevation_loss_m"
	Uses           Metric = "activity_count"
	UseDays        Metric = "use_days"
	ElapsedDays    Metric = "elapsed_days"
)

// Kind is what a stored value counts, always in its base unit.
type Kind string

const (
	Distance  Kind = "distance"  // Metres travelled.
	Elevation Kind = "elevation" // Metres climbed or descended.
	Duration  Kind = "duration"  // Seconds.
	Count     Kind = "count"     // Whole uses.
	Days      Kind = "days"      // Whole calendar days.
)

// Purpose is a place that accepts some of the metrics.
type Purpose uint8

const (
	// Counter adds up over activities and can carry an opening balance.
	Counter Purpose = 1 << iota
	// Interval is a maintenance limit.
	Interval
	// Rotation is a limit for swapping the parts of a rotation.
	Rotation
	// Derived is read from the dates of the activities. It is reported with the
	// counters, but nobody can enter it: a balance does not say when it arose.
	Derived
)

// Names lists the purposes in the keys shared with the web application.
func (p Purpose) Names() []string {
	var out []string
	for i, name := range []string{"counter", "interval", "rotation", "derived"} {
		if p&(1<<i) != 0 {
			out = append(out, name)
		}
	}
	return out
}

type Definition struct {
	Metric   Metric
	Kind     Kind
	Purposes Purpose
}

// The order applies to every listing.
var definitions = []Definition{
	{DistanceM, Distance, Counter | Interval | Rotation},
	{ElevationGainM, Elevation, Counter | Interval | Rotation},
	{ElevationLossM, Elevation, Counter | Interval | Rotation},
	{MovingTimeS, Duration, Counter | Interval | Rotation},
	// Hours of use are moving time. Elapsed time stays readable where it was
	// recorded and takes no new limits.
	{ElapsedTimeS, Duration, Counter},
	{Uses, Count, Counter | Interval},
	{UseDays, Days, Derived},
	{ElapsedDays, Days, Interval},
}

func Definitions() []Definition { return slices.Clone(definitions) }

// For lists the metrics of one purpose in their common order.
func For(p Purpose) []Metric {
	var out []Metric
	for _, d := range definitions {
		if d.Purposes&p != 0 {
			out = append(out, d.Metric)
		}
	}
	return out
}

func find(m Metric) (Definition, bool) {
	i := slices.IndexFunc(definitions, func(d Definition) bool { return d.Metric == m })
	if i < 0 {
		return Definition{}, false
	}
	return definitions[i], true
}

// Is reports whether a metric serves the purpose.
func (m Metric) Is(p Purpose) bool {
	d, ok := find(m)
	return ok && d.Purposes&p != 0
}

// LimitMetric is the metric a recorded limit is measured on: hours are moving
// time, also for limits set while elapsed time was still offered.
func LimitMetric(m Metric) Metric {
	if m == ElapsedTimeS {
		return MovingTimeS
	}
	return m
}

// Whole reports whether the metric only takes whole numbers.
func (m Metric) Whole() bool {
	d, _ := find(m)
	return d.Kind == Count || d.Kind == Days
}

// Unit is the base unit named in maintenance responses, empty if unknown.
func (m Metric) Unit() string {
	d, _ := find(m)
	switch d.Kind {
	case Distance, Elevation:
		return "m"
	case Duration:
		return "s"
	case Count:
		return "count"
	case Days:
		return "days"
	}
	return ""
}
