package workshop

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// ActiveSpan records a proven active gear interval [Start, End). A zero End
// means active until further notice. Unproven periods must be omitted.
type ActiveSpan struct {
	GearID string    `json:"gearId"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end,omitzero"`
}

// DueWindow is the range of local days in which an estimated limit is
// likely reached if usage continues as in the sample. From and Through are
// the first instants of its first and last day, both inclusive.
type DueWindow struct {
	From    time.Time `json:"from"`
	Through time.Time `json:"through"`
}

// ConditionForecast estimates a usage limit only. A calendar limit keeps
// its exact DueAt and has no window. An estimate's DueAt is its window's
// first day.
type ConditionForecast struct {
	Metric    Metric     `json:"metric"`
	DailyRate float64    `json:"dailyRate"`
	DueAt     time.Time  `json:"dueAt,omitzero"`
	DueWindow *DueWindow `json:"dueWindow,omitempty"`
}

// TaskForecast reports the sample and its shortfall: MissingDays and
// MissingUses are what the spec minimum still lacks, and both are zero for
// a task without a usage limit, which never gets an estimate. When an
// estimate comes before every exact deadline, Estimated is set, DueWindow
// spans the earliest estimated range (ending no later than an exact
// deadline inside it) and DueAt is the window's first day.
type TaskForecast struct {
	TaskID           string              `json:"taskId"`
	AsOf             time.Time           `json:"asOf"`
	From             time.Time           `json:"from"`
	ThroughExclusive time.Time           `json:"throughExclusive"`
	Active           bool                `json:"active"`
	EligibleDays     int                 `json:"eligibleDays"`
	Uses             int                 `json:"uses"`
	MissingDays      int                 `json:"missingDays"`
	MissingUses      int                 `json:"missingUses"`
	Conditions       []ConditionForecast `json:"conditions,omitempty"`
	DueAt            time.Time           `json:"dueAt,omitzero"`
	DueWindow        *DueWindow          `json:"dueWindow,omitempty"`
	Estimated        bool                `json:"estimated"`
}

const (
	forecastDays = 90
	minimumDays  = 28
	minimumUses  = 5
	// The half width of a due window is at least this many days and this
	// share of the projected time.
	minimumSpreadDays     = 3
	minimumSpreadFraction = 0.1
)

type forecastWindow struct {
	zone        *time.Location
	asOf, today time.Time
	boundary    [forecastDays + 1]time.Time
}

// forecastBasis keeps the consumption of each eligible day of the sample
// next to the totals, so a projection can measure how regular usage is.
type forecastBasis struct {
	active   bool
	days     int
	eligible [forecastDays]bool
	daily    map[Metric]*[forecastDays]float64
	totals   map[Metric]Evidence
}

// Forecast projects each open task using the same account snapshot as its
// status. The sample covers complete local days, independent of service dates.
// Exact deadlines retain their task zone even when usage estimates are paused.
func (x UsageIndex) Forecast(asOf time.Time, zone *time.Location, tasks []TaskStatus, active []ActiveSpan, mounts []Span) ([]TaskForecast, error) {
	if asOf.IsZero() || zone == nil {
		return nil, fmt.Errorf("forecast requires a date and zone")
	}
	y, m, d := asOf.In(zone).Date()
	w := forecastWindow{zone: zone, asOf: asOf, today: time.Date(y, m, d, 0, 0, 0, 0, time.UTC)}
	for i := range w.boundary {
		w.boundary[i] = timezone.DayBoundary(w.today.AddDate(0, 0, i-forecastDays), zone)
	}
	intervals, err := eligibleSpans(active, mounts)
	if err != nil {
		return nil, err
	}
	basis := make(map[Target]forecastBasis)
	out := make([]TaskForecast, 0, len(tasks))
	for _, task := range tasks {
		if task.State == Completed {
			continue
		}
		sample, ok := basis[task.Target]
		if !ok {
			sample = w.sample(intervals[task.Target], x.byTarget[task.Target])
			basis[task.Target] = sample
		}
		out = append(out, w.project(task, sample))
	}
	return out, nil
}

// ForecastRotations forecasts the swap of each running rotation as a task
// on its mounted member: the interval is the task's single usage condition.
// Paused groups and members without progress get none.
func (x UsageIndex) ForecastRotations(asOf time.Time, zone *time.Location, views []RotationView, active []ActiveSpan, mounts []Span) error {
	var tasks []TaskStatus
	progress := map[string]*RotationInstallProgress{}
	for _, v := range views {
		pr := v.activeProgress()
		if pr == nil {
			continue
		}
		c := ConditionStatus{Metric: pr.Metric, Limit: pr.Limit,
			State: pr.State, Minimum: pr.Minimum, Complete: pr.Complete}
		if pr.Remaining != nil {
			c.Remaining = *pr.Remaining
		}
		id := "rotation:" + v.ID
		tasks = append(tasks, TaskStatus{ID: id, Target: Target{PartTarget, v.ActivePartID}, State: pr.State, Conditions: []ConditionStatus{c}})
		progress[id] = pr
	}
	if len(tasks) == 0 {
		return nil
	}
	forecasts, err := x.Forecast(asOf, zone, tasks, active, mounts)
	if err != nil {
		return err
	}
	for i := range forecasts {
		progress[forecasts[i].TaskID].Forecast = &forecasts[i]
	}
	return nil
}

// ActiveSpans lists the proven active periods of each gear. The takeover
// knows only that legacy gear was active at that instant, yet the
// activities recorded with it before prove it in use since the first of
// them: that period extends back to it. A dated status before the
// takeover takes precedence.
func (x UsageIndex) ActiveSpans(p Projection) []ActiveSpan {
	legacy := map[string]bool{}
	if p.Legacy != nil {
		for _, s := range p.Legacy.Statuses {
			if s.Target.Kind == GearTarget && s.State == StatusActive && s.Source == "takeover" && s.At.Equal(p.Legacy.At) {
				legacy[s.Target.ID] = true
			}
		}
	}
	var active []ActiveSpan
	for id, spans := range p.Lifecycle.active {
		for i, span := range spans {
			a := ActiveSpan{GearID: id, Start: span.Start, End: span.End}
			if i == 0 && legacy[id] && span.Start.Equal(p.Legacy.At) {
				for _, u := range x.byTarget[Target{GearTarget, id}] {
					if u.StartedAt.Before(a.Start) {
						a.Start = u.StartedAt
					}
				}
			}
			active = append(active, a)
		}
	}
	return active
}

// Intersect effective mounts with active periods once per snapshot. This also
// handles transfers between gear items during the observation window.
func eligibleSpans(active []ActiveSpan, mounts []Span) (map[Target][]ActiveSpan, error) {
	out := make(map[Target][]ActiveSpan)
	for _, a := range active {
		if a.GearID == "" || a.Start.IsZero() || (!a.End.IsZero() && !a.End.After(a.Start)) {
			return nil, fmt.Errorf("invalid active interval")
		}
		t := Target{GearTarget, a.GearID}
		out[t] = append(out[t], a)
	}
	for t, spans := range out {
		if err := orderActive(spans); err != nil {
			return nil, fmt.Errorf("gear %s: %w", t.ID, err)
		}
	}
	for _, m := range mounts {
		if m.GearID == "" || m.PartID == "" || m.Start.IsZero() || (!m.End.IsZero() && !m.End.After(m.Start)) {
			return nil, fmt.Errorf("invalid forecast mount")
		}
		spans := out[Target{GearTarget, m.GearID}]
		t := Target{PartTarget, m.PartID}
		for _, s := range spans[firstActive(spans, m.Start):] {
			if !m.End.IsZero() && !s.Start.Before(m.End) {
				break
			}
			w := m.Window().Clip(Window{s.Start, s.End})
			out[t] = append(out[t], ActiveSpan{s.GearID, w.Start, w.End})
		}
	}
	for t, spans := range out {
		if t.Kind != PartTarget {
			continue
		}
		if err := orderActive(spans); err != nil {
			return nil, fmt.Errorf("part %s: %w", t.ID, err)
		}
	}
	return out, nil
}

func orderActive(spans []ActiveSpan) error {
	slices.SortFunc(spans, func(a, b ActiveSpan) int { return a.Start.Compare(b.Start) })
	for i := 1; i < len(spans); i++ {
		if spans[i-1].End.IsZero() || spans[i-1].End.After(spans[i].Start) {
			return fmt.Errorf("overlapping active intervals")
		}
	}
	return nil
}

func firstActive(spans []ActiveSpan, at time.Time) int {
	return sort.Search(len(spans), func(i int) bool { return spans[i].End.IsZero() || spans[i].End.After(at) })
}

func (w *forecastWindow) sample(spans []ActiveSpan, uses []*Use) forecastBasis {
	sample := forecastBasis{totals: make(map[Metric]Evidence), daily: make(map[Metric]*[forecastDays]float64)}
	i := firstActive(spans, w.asOf)
	sample.active = i < len(spans) && !spans[i].Start.After(w.asOf)
	for day := range forecastDays {
		start, end := w.boundary[day], w.boundary[day+1]
		i := firstActive(spans, start)
		if start.Before(end) && i < len(spans) && spans[i].Start.Before(end) {
			sample.days++
			sample.eligible[day] = true
		}
	}
	for _, metric := range usageMetrics {
		sample.daily[metric] = new([forecastDays]float64)
	}
	for _, u := range uses {
		if u.StartedAt.Before(w.boundary[0]) || !u.StartedAt.Before(w.boundary[forecastDays]) {
			continue
		}
		i := firstActive(spans, u.StartedAt)
		if i == len(spans) || spans[i].Start.After(u.StartedAt) || spans[i].GearID != u.GearID {
			continue
		}
		day := sort.Search(forecastDays, func(d int) bool { return w.boundary[d+1].After(u.StartedAt) })
		for _, metric := range usageMetrics {
			e := sample.totals[metric]
			r := u.Reading(metric)
			e.add(r, u.Provisional)
			sample.totals[metric] = e
			if r.Source != Missing && r.Source != Conflicting {
				sample.daily[metric][day] += r.Value
			}
		}
	}
	return sample
}

func (w *forecastWindow) project(task TaskStatus, b forecastBasis) TaskForecast {
	uses := int(b.totals[Uses].Minimum)
	f := TaskForecast{
		TaskID: task.ID, AsOf: w.asOf, From: w.boundary[0], ThroughExclusive: w.boundary[forecastDays],
		Active: b.active, EligibleDays: b.days, Uses: uses, DueAt: task.DueAt,
	}
	var window *DueWindow
	usage := false
	for _, c := range task.Conditions {
		p := ConditionForecast{Metric: c.Metric, DueAt: c.DueAt}
		if c.Metric != ElapsedDays {
			usage = true
			p = w.projectUsage(c, b)
			if est := p.DueWindow; est != nil && task.State != Due && task.State != Overdue {
				if window == nil {
					window = &DueWindow{From: est.From, Through: est.Through}
				} else {
					window.From = earlier(window.From, est.From)
					window.Through = earlier(window.Through, est.Through)
				}
			}
		}
		f.Conditions = append(f.Conditions, p)
	}
	if usage {
		f.MissingDays, f.MissingUses = max(0, minimumDays-b.days), max(0, minimumUses-uses)
	}
	// An exact deadline on or before the window's first day decides alone;
	// one inside the window cuts it short.
	if window != nil && (task.DueAt.IsZero() || window.From.Before(task.DueAt)) {
		if !task.DueAt.IsZero() && task.DueAt.Before(window.Through) {
			window.Through = task.DueAt
		}
		f.DueWindow, f.DueAt, f.Estimated = window, window.From, true
	}
	return f
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// projectUsage estimates when the remaining amount is used up at the
// sample's daily rate and spreads that day into a window. The spread is one
// standard deviation of the usage summed over the projected days, from the
// variance of the eligible days' consumption (rest days count as zero), as
// a number of days: sqrt(T) * sd / rate for T projected days. It is at
// least minimumSpreadDays and minimumSpreadFraction of T, rounded up to
// whole days and applied to both sides of the projected day. The window
// starts no earlier than tomorrow.
func (w *forecastWindow) projectUsage(c ConditionStatus, b forecastBasis) ConditionForecast {
	p := ConditionForecast{Metric: c.Metric}
	e := b.totals[c.Metric]
	if b.days == 0 || e.Provisional || e.Missing != 0 || e.Conflicts != 0 || !validAmount(e.Value) {
		return p
	}
	p.DailyRate = e.Value / float64(b.days)
	if !b.active || b.days < minimumDays || b.totals[Uses].Minimum < minimumUses || !c.Complete || c.Remaining <= 0 || p.DailyRate <= 0 {
		return p
	}

	// Divide by the exact sample rate. Rounding the intermediate rate can
	// move an integral number of days just past the day boundary.
	duration := new(big.Rat).SetFloat64(c.Remaining)
	duration.Mul(duration, big.NewRat(int64(b.days), 1))
	duration.Quo(duration, new(big.Rat).SetFloat64(e.Value))
	days, remainder := new(big.Int).QuoRem(duration.Num(), duration.Denom(), new(big.Int))
	if remainder.Sign() > 0 {
		days.Add(days, big.NewInt(1))
	}
	last := int64(CalendarDays(w.today, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), time.UTC))
	if !days.IsInt64() || days.Int64() > last {
		return p
	}
	projected := days.Int64()
	exact, _ := duration.Float64()
	var squares float64
	for day, eligible := range b.eligible {
		if eligible {
			d := b.daily[c.Metric][day] - p.DailyRate
			squares += d * d
		}
	}
	spread := math.Sqrt(exact) * math.Sqrt(squares/float64(b.days-1)) / p.DailyRate
	spread = max(spread, minimumSpreadDays, minimumSpreadFraction*exact)
	// Absorb float noise, so an exact minimum stays that many days.
	half := int64(math.Ceil(spread - 1e-9))
	if math.IsInf(spread, 0) || math.IsNaN(spread) || half > last {
		half = last
	}
	from, through := max(1, projected-half), min(last, projected+half)
	p.DueWindow = &DueWindow{
		From:    timezone.DayBoundary(w.today.AddDate(0, 0, int(from)), w.zone),
		Through: timezone.DayBoundary(w.today.AddDate(0, 0, int(through)), w.zone),
	}
	p.DueAt = p.DueWindow.From
	return p
}
