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
// StartUnknown marks an interval whose first evidence may postdate its start;
// every metric then has a gap.
type CounterQuery struct {
	Target           Target
	Mode             CounterMode
	Start, End       time.Time
	GearID, Position string
	Openings         map[Metric]Opening
	Confirmed        map[Metric]float64
	Gaps             map[Metric]bool
	StartUnknown     bool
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
	openingSets openingSets
	byTarget    map[Target][]*Use
	zone        *time.Location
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

// WithOpeningGaps returns a view of the same uses with the discarded
// balances of one projection. Preview and recorded views stay independent.
func (x UsageIndex) WithOpeningGaps(p Projection) UsageIndex {
	x.openingSets = p.openingSets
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

// Counters reports every additive metric and the days of use, including
// measured zeroes for targets with no eligible activity and no unresolved
// history. A balance for usage without activities leaves every metric without
// a balance of its own a minimum.
func (x UsageIndex) Counters(q CounterQuery) (map[Metric]Counter, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	totals := make([]Counter, len(usageMetrics))
	for i, metric := range usageMetrics {
		if q.Mode != Period && q.opened(metric) {
			opening := q.Openings[metric]
			totals[i].Opening = &opening
			if share, ok := q.Confirmed[metric]; ok && q.Mode == Running {
				totals[i].Confirmed = &share
			}
		}
	}
	for u := range x.Uses(q) {
		for i, metric := range usageMetrics {
			c := &totals[i]
			e := &c.After
			if c.Opening != nil && u.StartedAt.Before(c.Opening.At) {
				e = &c.Before
			}
			e.add(u.Reading(metric), u.Provisional)
		}
	}
	unproven := false
	out := make(map[Metric]Counter, len(usageMetrics)+1)
	for i, metric := range usageMetrics {
		c := totals[i]
		var covered openingUsage
		if q.opened(metric) {
			covered = x.coveredUsage(q.Openings[metric], metric, q.Start, c.Confirmed)
		}
		c.resolve(q.Mode, q.End, x.gap(q, metric) || q.Mode == Period && covered.untimed, covered)
		if !validAmount(c.Value) || !validAmount(c.Minimum) {
			return nil, fmt.Errorf("overflow in %s counter", metric)
		}
		// A confirmed share says how much of the balance the interval holds.
		unproven = unproven || covered.untimed && (c.Source != FromConfirmation || c.Unattributed > 0)
		out[metric] = c
	}
	if unproven {
		// Usage before the records began counts for every metric, not only for
		// those whose balance someone noted.
		for metric, c := range out {
			if !q.opened(metric) {
				c.qualify(true)
				out[metric] = c
			}
		}
	}
	out[UseDays] = x.useDays(q, x.gap(q, Uses) || unproven)
	return out, nil
}

func (x UsageIndex) gap(q CounterQuery, metric Metric) bool {
	if q.StartUnknown || q.Gaps[metric] {
		return true
	}
	// Periods count recorded uses only. A preview may also supply a
	// replacement opening in place of the discarded balance.
	if _, replaced := q.Openings[metric]; q.Mode == Period || replaced {
		return false
	}
	set := x.openingSets[openingKey{q.Target, metric}]
	return set != nil && set.selected == noOpening && q.Start.Before(set.discardedAt)
}

// opened reports whether the interval begins before the metric's balance.
func (q CounterQuery) opened(metric Metric) bool {
	opening, ok := q.Openings[metric]
	return ok && q.Start.Before(opening.At)
}

// openingUsage includes the whole target, even when the displayed counter
// selects a particular gear or position. A share splits this same balance.
type openingUsage struct {
	untimed  bool // Any excess may belong to a period beginning before the opening.
	conflict bool
	credit   float64
}

func (x UsageIndex) coveredUsage(opening Opening, metric Metric, since time.Time, share *float64) openingUsage {
	var total, earlier, within Evidence
	for u := range x.Uses(CounterQuery{Target: opening.Target, End: opening.At}) {
		r := u.Reading(metric)
		total.add(r, u.Provisional)
		if share == nil {
			continue
		}
		if u.StartedAt.Before(since) {
			earlier.add(r, u.Provisional)
		} else {
			within.add(r, u.Provisional)
		}
	}
	usage := openingUsage{
		untimed: opening.Value > total.Value && !sameCounterAmount(metric, opening.Value, total.Value),
		credit:  opening.Value,
	}
	if share != nil {
		usage.credit, usage.conflict = checkedShare(metric, *share, opening.Value, earlier.Minimum, within.Minimum)
	} else if total.Value > opening.Value {
		usage.conflict = !sameCounterAmount(metric, opening.Value, total.Value)
		if !usage.conflict {
			usage.credit = total.Value
		}
	}
	return usage
}

// Compare the residual to zero so the legacy roundoff allowance stays at
// one millionth of a base unit instead of growing with a lifetime total.
func sameCounterAmount(metric Metric, a, b float64) bool {
	return a == b || !metric.Whole() && sameLegacyTotal(0, a-b)
}

// Missing and provisional readings cannot disprove either amount. A field
// rounded to a proven boundary credits that boundary, never less than the
// evidence or more than the remaining balance.
func checkedShare(metric Metric, share, balance, earlier, within float64) (float64, bool) {
	remaining := balance - earlier
	if metric.Whole() {
		return share, share < within || share > remaining
	}
	if remaining < within && !sameCounterAmount(metric, remaining, within) {
		return 0, true
	}
	boundary := max(within, min(share, remaining))
	if sameCounterAmount(metric, share, boundary) || displayedBoundary(metric, share, boundary) {
		return boundary, false
	}
	return 0, true
}

// The journal stores base units without the input unit. Accept only the
// actual round trip of a boundary through a supported field, not arbitrary
// nearby values. Keep in sync with metricInput and misfittingShare.
func displayedBoundary(metric Metric, share, boundary float64) bool {
	matches := func(display float64, toBase func(float64) float64) bool {
		if display <= 0 {
			return false
		}
		// Three decimals, or three significant digits below 0.1. Round
		// the original float, including halfway cases, as the field does.
		scale := 1000.
		if display < 0.1 {
			scale = math.Pow10(2 - int(math.Floor(math.Log10(display))))
		}
		n := math.Floor(display * scale)
		if math.FMA(display, scale, -n) >= 0.5 {
			n++
		}
		return sameCounterAmount(metric, share, toBase(n/scale))
	}
	inUnits := func(unit float64) bool {
		return matches(boundary/unit, func(v float64) float64 { return v * unit })
	}
	switch metric {
	case DistanceM:
		return inUnits(1000) || inUnits(1609.344)
	case MovingTimeS, ElapsedTimeS:
		return inUnits(3600)
	case ElevationGainM, ElevationLossM:
		const feetPerMeter = 3.280839895
		return inUnits(1) || matches(boundary*feetPerMeter, func(v float64) float64 { return v / feetPerMeter })
	}
	return false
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
	c.resolve(q.Mode, q.End, gap, openingUsage{})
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

func (c *Counter) resolve(mode CounterMode, end time.Time, gap bool, covered openingUsage) {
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
			c.Conflict = c.Conflict || covered.conflict
			c.credit(covered.credit)
		case c.Confirmed == nil:
			gap = true
		case covered.conflict:
			c.Conflict = true
		default:
			c.Source = FromConfirmation
			c.credit(covered.credit)
		}
	}
	c.qualify(gap)
}

// qualify is the one rule for how far a counter can be trusted.
func (c *Counter) qualify(gap bool) {
	missing := c.After.Missing
	if c.Source == FromActivities {
		// Only a credited opening or share covers earlier omissions.
		missing += c.Before.Missing
	}
	c.Complete = !gap && !c.Provisional && !c.Estimated && !c.Conflict && missing == 0
	c.MetricCertainty = MetricCertainty{Certainty: CertaintyExact, HistoryGap: gap, MissingReadings: missing}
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
