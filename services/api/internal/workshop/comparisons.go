package workshop

import (
	"time"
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
		start, end, err := CivilRange(p.From, p.Through, zone)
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
