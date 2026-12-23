package workshop

import (
	"fmt"
	"iter"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

type CounterMode string

const (
	Period   CounterMode = "period"
	Lifetime CounterMode = "lifetime"
	Running  CounterMode = "running"
)

// Opening covers all uses strictly before At for one target and metric.
// Source identifies the original record or method, even after an import.
type Opening struct {
	Target    Target    `json:"target"`
	At        time.Time `json:"at"`
	Value     float64   `json:"value"`
	Source    string    `json:"source"`
	Estimated bool      `json:"estimated"`
}

// CounterQuery selects [Start, End), with zero boundaries left open. Running
// requires the actual start of the service, rotation or mounting interval.
// Confirmed contains only shares confirmed for that interval at each opening.
// Openings are never credited to a Period, but usage they hold without a known
// time may belong to one that begins before them.
// Gaps marks unresolved history in the selected window, per metric.
type CounterQuery struct {
	Target           Target
	Mode             CounterMode
	Start, End       time.Time
	GearID, Position string
	Openings         map[Metric]Opening
	Confirmed        map[Metric]float64
	Gaps             map[Metric]bool
}

// Matches includes evidence covered by an opening for individual inspection.
func (q CounterQuery) Matches(u Use) bool {
	return u.Target == q.Target && !u.Suppressed &&
		(q.GearID == "" || q.GearID == u.GearID) && (q.Position == "" || q.Position == u.Position) &&
		Window{q.Start, q.End}.Contains(u.StartedAt)
}

type CounterSource string

const (
	FromActivities   CounterSource = "activities"
	FromOpening      CounterSource = "opening"
	FromConfirmation CounterSource = "confirmation"
)

// Evidence accounts for a metric's recorded contributions and omissions.
// Minimum excludes provisional assignments, which still count in Value.
type Evidence struct {
	Value       float64 `json:"value"`
	Minimum     float64 `json:"minimum"`
	Missing     int     `json:"missing"`
	Conflicts   int     `json:"conflicts"`
	Provisional bool    `json:"provisional"`
}

// Certainty tells how a total is to be read. An estimate also carries the
// smaller amount the evidence proves; a minimum is that proven amount.
type Certainty string

const (
	CertaintyExact    Certainty = "exact"
	CertaintyEstimate Certainty = "estimate"
	CertaintyMinimum  Certainty = "minimum"
)

// MetricCertainty qualifies one metric on its own. HistoryGap marks time
// without known usage; MissingReadings counts known uses that lack only this
// metric.
type MetricCertainty struct {
	Certainty       Certainty `json:"certainty"`
	HistoryGap      bool      `json:"historyGap"`
	MissingReadings int       `json:"missingReadings"`
}

// Counter separates the displayed total from the minimum supported by the
// evidence. Before remains inspectable even when covered by an opening.
// Unattributed is the portion of a credited balance without matching uses.
type Counter struct {
	Value        float64       `json:"value"`
	Minimum      float64       `json:"minimum"`
	Unattributed float64       `json:"unattributed"`
	Source       CounterSource `json:"source"`
	Complete     bool          `json:"complete"`
	Conflict     bool          `json:"conflict"`
	Estimated    bool          `json:"estimated"`
	Provisional  bool          `json:"provisional"`
	MetricCertainty
	Opening   *Opening `json:"opening,omitempty"`
	Confirmed *float64 `json:"confirmed,omitempty"`
	Before    Evidence `json:"before"`
	After     Evidence `json:"after"`
}

// UsageIndex retains references to the resolved uses. Reuse it for all
// views of one immutable account snapshot.
type UsageIndex struct {
	byTarget map[Target][]*Use
	zone     *time.Location
}

// NewUsageIndex takes the uses in the order of ResolveUsage. zone decides the
// local date of a use.
func NewUsageIndex(uses []Use, zone *time.Location) UsageIndex {
	x := UsageIndex{byTarget: make(map[Target][]*Use), zone: zone}
	for i := range uses {
		u := &uses[i]
		if !u.Suppressed {
			x.byTarget[u.Target] = append(x.byTarget[u.Target], u)
		}
	}
	return x
}

// Uses lists the uses behind Counters for the same query.
func (x UsageIndex) Uses(q CounterQuery) iter.Seq[*Use] {
	return func(yield func(*Use) bool) {
		for _, u := range x.byTarget[q.Target] {
			if q.Matches(*u) && !yield(u) {
				return
			}
		}
	}
}

var usageMetrics = gearmetrics.For(gearmetrics.Counter)

// usageGaps marks every additive metric as unresolved.
func usageGaps() map[Metric]bool {
	gaps := make(map[Metric]bool, len(usageMetrics))
	for _, m := range usageMetrics {
		gaps[m] = true
	}
	return gaps
}

// opened reports whether the interval begins before the metric's balance.
func (q CounterQuery) opened(metric Metric) bool {
	opening, ok := q.Openings[metric]
	return ok && q.Start.Before(opening.At)
}

// useDays counts the local dates with at least one use. A balance carries
// none, so usage without activities makes the count a minimum.
func (x UsageIndex) useDays(q CounterQuery, gap bool) Counter {
	var c Counter
	// Uses come in time order, so each date is one run.
	var day, confirmed int64
	first := true
	for u := range x.Uses(q) {
		d := civilDay(u.StartedAt, x.zone)
		if first || d != day {
			c.After.Value++
			day, confirmed, first = d, d-1, false
		}
		if !u.Provisional && confirmed != d {
			c.After.Minimum++
			confirmed = d
		}
	}
	c.After.Provisional = c.After.Minimum < c.After.Value
	c.resolve(q.Mode, q.End, gap)
	return c
}

func (e *Evidence) add(r Reading, provisional bool) {
	e.Provisional = e.Provisional || provisional
	switch r.Source {
	case Missing:
		e.Missing++
	case Conflicting:
		e.Conflicts++
	default:
		e.Value += r.Value
		if !provisional {
			e.Minimum += r.Value
		}
	}
}

func (c *Counter) resolve(mode CounterMode, end time.Time, gap bool) {
	c.Source = FromActivities
	c.Value = c.Before.Value + c.After.Value
	c.Minimum = c.Before.Minimum + c.After.Minimum
	c.Provisional = c.Before.Provisional || c.After.Provisional
	c.Conflict = c.After.Conflicts != 0 || c.Before.Conflicts != 0
	if c.Opening != nil {
		switch {
		case !end.IsZero() && end.Before(c.Opening.At):
			// A later balance cannot be projected back onto an earlier interval.
			gap = true
		case mode == Lifetime:
			c.Source = FromOpening
			c.Estimated = c.Opening.Estimated
			c.Conflict = c.Conflict || c.Before.Value > c.Opening.Value
			c.credit(c.Opening.Value)
		case c.Confirmed == nil:
			gap = true
		case c.Before.Value > *c.Confirmed || *c.Confirmed > c.Opening.Value:
			c.Conflict = true
		default:
			c.Source = FromConfirmation
			c.credit(*c.Confirmed)
		}
	}
	c.qualify(gap)
}

// qualify is the one rule for how far a counter can be trusted.
func (c *Counter) qualify(gap bool) {
	c.Complete = !gap && !c.Provisional && !c.Estimated && !c.Conflict && c.After.Missing == 0
	c.MetricCertainty = MetricCertainty{Certainty: CertaintyExact, HistoryGap: gap, MissingReadings: c.After.Missing}
	switch {
	case c.Complete:
	case c.Estimated || c.Provisional:
		c.Certainty = CertaintyEstimate
	default:
		c.Certainty = CertaintyMinimum
	}
}

func (c *Counter) credit(balance float64) {
	c.Unattributed = max(0, balance-c.Before.Value)
	c.Value = balance + c.After.Value
	if !c.Estimated {
		c.Minimum = max(c.Before.Minimum, balance) + c.After.Minimum
	}
}

func (q CounterQuery) validate() error {
	if !q.Target.valid() {
		return fmt.Errorf("invalid counter target")
	}
	if !q.End.IsZero() && q.End.Before(q.Start) {
		return fmt.Errorf("invalid counter interval")
	}
	switch q.Mode {
	case Period:
	case Lifetime:
		if !q.Start.IsZero() || q.GearID != "" || q.Position != "" {
			return fmt.Errorf("lifetime requires all locations and history")
		}
	case Running:
		if q.Start.IsZero() {
			return fmt.Errorf("running counter requires a start")
		}
	default:
		return fmt.Errorf("invalid counter mode %q", q.Mode)
	}
	for m := range q.Gaps {
		if !m.Is(gearmetrics.Counter) {
			return fmt.Errorf("unknown gap metric %q", m)
		}
	}
	for m, b := range q.Openings {
		if b.Target != q.Target || b.At.IsZero() || b.Source == "" || !validBalance(m, b.Value) {
			return fmt.Errorf("invalid opening for %s", m)
		}
	}
	if q.Mode == Running {
		for m, v := range q.Confirmed {
			if !q.Start.Before(q.Openings[m].At) || !validBalance(m, v) {
				return fmt.Errorf("invalid confirmed share for %s", m)
			}
		}
	}
	return nil
}

func validBalance(m Metric, v float64) bool {
	return m.Is(gearmetrics.Counter) && validAmount(v) && (!m.Whole() || (v == math.Trunc(v) && v <= 1<<53))
}
