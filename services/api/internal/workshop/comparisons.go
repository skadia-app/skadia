package workshop

import (
	"cmp"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

type CostPeriod struct {
	From    string `json:"from"`
	Through string `json:"through"`
}

type ComparisonMetric struct {
	Value       float64 `json:"value"`
	Minimum     float64 `json:"minimum"`
	Complete    bool    `json:"complete"`
	Estimated   bool    `json:"estimated"`
	Provisional bool    `json:"provisional"`
	Conflict    bool    `json:"conflict"`
	MetricCertainty
}

type PeriodComparison struct {
	Period       CostPeriod                  `json:"period"`
	Start        time.Time                   `json:"start"`
	End          time.Time                   `json:"end"`
	CalendarDays int                         `json:"calendarDays"`
	Usage        map[Metric]ComparisonMetric `json:"usage"`
	Costs        CostReport                  `json:"costs"`
}

// ComparePeriods uses workshop-local calendar dates and the same absolute
// boundaries for usage and bookings in each period.
func (l Ledger) ComparePeriods(target Target, first, second CostPeriod, zone *time.Location, usage UsageIndex, openings map[Metric]Opening, gaps map[Metric]bool) ([2]PeriodComparison, error) {
	var results [2]PeriodComparison
	for i, p := range [2]CostPeriod{first, second} {
		start, end, err := timezone.CivilRange(p.From, p.Through, zone)
		if err != nil {
			return [2]PeriodComparison{}, err
		}
		counters, err := usage.Counters(CounterQuery{Target: target, Mode: Period, Start: start, End: end, Openings: openings, Gaps: gaps})
		if err != nil {
			return [2]PeriodComparison{}, err
		}
		results[i] = PeriodComparison{
			Period: p, Start: start, End: end, CalendarDays: CalendarDays(start, end, zone),
			Usage: comparisonUsage(counters),
			Costs: l.costReport(CostQuery{Target: target, Start: start, End: end}, counters),
		}
	}
	return results, nil
}

type LifetimeStatus string

const (
	LifetimeActive   LifetimeStatus = "active"
	LifetimeStored   LifetimeStatus = "stored"
	LifetimeRetired  LifetimeStatus = "retired"
	LifetimeConsumed LifetimeStatus = "consumed"
	LifetimeUnknown  LifetimeStatus = "unknown"
)

// LifetimePart supplies the lifecycle facts at the comparison date. End is
// the known retirement or depletion time. HistoryComplete describes the
// coverage of lifecycle and installation history across all locations, not
// that of single metrics.
type LifetimePart struct {
	PartID, TypeID string
	// TypePath lists TypeID and its parent types, the most specific first.
	TypePath        []string
	Status          LifetimeStatus
	End             time.Time
	RemovalReason   string
	HistoryComplete bool
	Openings        map[Metric]Opening
	Gaps            map[Metric]bool
}

// LifetimeRow is complete when its history is; each usage metric states its
// own certainty.
type LifetimeRow struct {
	PartID         string                      `json:"partId"`
	TypeID         string                      `json:"typeId"`
	Status         LifetimeStatus              `json:"status"`
	End            time.Time                   `json:"end,omitzero"`
	RemovalReason  string                      `json:"removalReason,omitempty"`
	Completed      bool                        `json:"completed"`
	Complete       bool                        `json:"complete"`
	MountedSeconds float64                     `json:"mountedSeconds"`
	Positions      []Span                      `json:"positions"`
	Usage          map[Metric]ComparisonMetric `json:"usage"`
	Costs          CostReport                  `json:"costs"`
}

type AverageLifetimeCost struct {
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
}

// LifetimeAverage covers the Count lifetimes of PartIDs, which are of the type
// or of one derived from it. UsageCount holds how many of them know a metric
// exactly and therefore form its average.
type LifetimeAverage struct {
	TypeID         string                `json:"typeId"`
	Count          int                   `json:"count"`
	PartIDs        []string              `json:"partIds"`
	MountedSeconds float64               `json:"mountedSeconds"`
	Usage          map[Metric]float64    `json:"usage"`
	UsageCount     map[Metric]int        `json:"usageCount"`
	Costs          []AverageLifetimeCost `json:"costs"`
}

type LifetimeComparison struct {
	Rows     []LifetimeRow     `json:"rows"`
	Averages []LifetimeAverage `json:"averages"`
}

// CompareLifetimes retains every selected part that was mounted by the
// comparison date; unused stock has no life to compare. Averages use
// completed lifetimes with full lifecycle coverage. There is one per type,
// and a type includes the parts of the types derived from it. The average of a
// metric skips parts that do not know it exactly. A currency average needs a
// known total in that currency for every eligible part.
func (l Ledger) CompareLifetimes(parts []LifetimePart, asOf time.Time, timeline Timeline, usage UsageIndex) (LifetimeComparison, error) {
	if asOf.IsZero() {
		return LifetimeComparison{}, fmt.Errorf("lifetime comparison requires an as-of date")
	}
	positions := make(map[string][]Span)
	for _, span := range timeline.Effective {
		positions[span.PartID] = append(positions[span.PartID], span)
	}
	out := LifetimeComparison{Rows: make([]LifetimeRow, 0, len(parts)), Averages: []LifetimeAverage{}}
	seen, types := make(map[string]bool), make(map[string][]LifetimeRow)
	for _, part := range parts {
		if part.PartID == "" || part.TypeID == "" || seen[part.PartID] {
			return LifetimeComparison{}, fmt.Errorf("invalid or duplicate lifetime part %q", part.PartID)
		}
		seen[part.PartID] = true
		switch part.Status {
		case LifetimeActive, LifetimeStored, LifetimeUnknown:
			if !part.End.IsZero() {
				return LifetimeComparison{}, fmt.Errorf("open lifetime %q has an end", part.PartID)
			}
		case LifetimeRetired, LifetimeConsumed:
			if part.End.After(asOf) {
				return LifetimeComparison{}, fmt.Errorf("lifetime %q ends after comparison date", part.PartID)
			}
		default:
			return LifetimeComparison{}, fmt.Errorf("invalid lifetime status for %q", part.PartID)
		}
		first := func(span Span) bool { return span.Start.Before(cmp.Or(part.End, asOf)) }
		if !slices.ContainsFunc(positions[part.PartID], first) {
			continue
		}
		row, err := l.lifetimeRow(part, asOf, positions[part.PartID], usage)
		if err != nil {
			return LifetimeComparison{}, err
		}
		out.Rows = append(out.Rows, row)
		for _, typeID := range typePath(part) {
			types[typeID] = append(types[typeID], row)
		}
	}
	slices.SortFunc(out.Rows, compareLives)
	for _, typeID := range slices.Sorted(maps.Keys(types)) {
		slices.SortFunc(types[typeID], compareLives)
		if avg := averageLifetimes(typeID, types[typeID]); avg.Count > 0 {
			out.Averages = append(out.Averages, avg)
		}
	}
	return out, nil
}

func compareLives(a, b LifetimeRow) int {
	return cmp.Or(cmp.Compare(a.TypeID, b.TypeID), a.End.Compare(b.End), cmp.Compare(a.PartID, b.PartID))
}

// typePath is the type path of a part, at least its own type.
func typePath(part LifetimePart) []string {
	if len(part.TypePath) == 0 {
		return []string{part.TypeID}
	}
	return part.TypePath
}

func (l Ledger) lifetimeRow(part LifetimePart, asOf time.Time, spans []Span, usage UsageIndex) (LifetimeRow, error) {
	closed := part.Status == LifetimeRetired || part.Status == LifetimeConsumed
	target := Target{Kind: PartTarget, ID: part.PartID}
	end := asOf
	usageEnd := end.Add(time.Nanosecond)
	if !part.End.IsZero() {
		end, usageEnd = part.End, part.End
	}
	counters, err := usage.Counters(CounterQuery{
		Target: target, Mode: Lifetime, End: usageEnd, Openings: part.Openings, Gaps: part.Gaps,
	})
	if err != nil {
		return LifetimeRow{}, fmt.Errorf("lifetime %q: %w", part.PartID, err)
	}
	row := LifetimeRow{
		PartID: part.PartID, TypeID: part.TypeID, Status: part.Status, End: part.End,
		RemovalReason: part.RemovalReason, Completed: closed,
		Complete:  part.HistoryComplete && part.Status != LifetimeUnknown && (!closed || !part.End.IsZero()),
		Positions: []Span{}, Usage: comparisonUsage(counters),
		// Costs to date: undated charges of the part are part of its life.
		Costs: l.costReport(CostQuery{Target: target, End: asOf.Add(time.Nanosecond), lifetime: true}, counters),
	}
	for _, span := range spans {
		if !span.Start.Before(end) {
			continue
		}
		mounted := Window{End: end}.Clip(span.Window())
		row.Positions = append(row.Positions, span)
		row.MountedSeconds += mounted.End.Sub(mounted.Start).Seconds()
	}
	return row, nil
}

func comparisonUsage(counters map[Metric]Counter) map[Metric]ComparisonMetric {
	out := make(map[Metric]ComparisonMetric, len(counters))
	for metric, counter := range counters {
		out[metric] = counter.comparison()
	}
	return out
}

func (c Counter) comparison() ComparisonMetric {
	return ComparisonMetric{
		Value: c.Value, Minimum: c.Minimum, Complete: c.Complete,
		Estimated: c.Estimated, Provisional: c.Provisional, Conflict: c.Conflict,
		MetricCertainty: c.MetricCertainty,
	}
}

func averageLifetimes(typeID string, rows []LifetimeRow) LifetimeAverage {
	out := LifetimeAverage{
		TypeID: typeID, Usage: make(map[Metric]float64), UsageCount: make(map[Metric]int), Costs: []AverageLifetimeCost{},
	}
	type currencySample struct {
		total *big.Rat
		count int
	}
	currencies := make(map[string]currencySample)
	for _, row := range rows {
		if !row.Completed || !row.Complete {
			continue
		}
		out.Count++
		out.PartIDs = append(out.PartIDs, row.PartID)
		out.MountedSeconds += (row.MountedSeconds - out.MountedSeconds) / float64(out.Count)
		for metric, reading := range row.Usage {
			if !reading.Complete {
				continue
			}
			out.UsageCount[metric]++
			out.Usage[metric] += (reading.Value - out.Usage[metric]) / float64(out.UsageCount[metric])
		}
		for _, cost := range row.Costs.Totals {
			if !cost.Complete {
				continue
			}
			sample := currencies[cost.Currency]
			if sample.total == nil {
				sample.total = new(big.Rat)
			}
			sample.total.Add(sample.total, costAmount(cost.Amount))
			sample.count++
			currencies[cost.Currency] = sample
		}
	}
	for _, code := range slices.Sorted(maps.Keys(currencies)) {
		sample := currencies[code]
		if sample.count == out.Count {
			sample.total.Quo(sample.total, big.NewRat(int64(sample.count), 1))
			out.Costs = append(out.Costs, AverageLifetimeCost{Currency: code, Amount: costDecimal(sample.total, 18)})
		}
	}
	return out
}
