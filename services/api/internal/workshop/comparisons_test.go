package workshop

import (
	"maps"
	"slices"
	"testing"
	"time"
)

func TestCostPeriodsMatchLocalBookingsAndActivityStarts(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)
	gear := Target{Kind: GearTarget, ID: "b"}
	ledger, err := BuildLedger(LedgerInput{Postings: []CostPosting{
		{ID: "previous", Kind: CostPurchase, State: CostBooked, Target: gear, PayerGearID: gear.ID, At: at.Add(-time.Hour), Amount: "20", Currency: "EUR"},
		{ID: "next", Kind: CostService, State: CostBooked, Target: gear, PayerGearID: gear.ID, At: at, Amount: "10", Currency: "EUR"},
		{ID: "unclassified", Kind: CostPurchase, State: CostBooked, Target: gear, PayerGearID: gear.ID, At: at, Amount: "400", Currency: "ZZZ"},
		// Without a date a charge belongs to no period and leaves both rates intact.
		{ID: "undated", Kind: CostPurchase, State: CostBooked, Target: gear, PayerGearID: gear.ID, Amount: "24.5", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	distance, moving, elapsed := 10000.0, int64(1800), int64(3600)
	uses, err := ResolveUsage([]Assignment{
		{GearID: gear.ID, ActivityID: "old", StartedAt: at.Add(-time.Hour), DistanceM: &distance, MovingTimeS: &moving, ElapsedTimeS: &elapsed},
		{GearID: gear.ID, ActivityID: "new", StartedAt: at, DistanceM: &distance, ElapsedTimeS: &elapsed},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	got, err := ledger.ComparePeriods(CounterQuery{Target: gear}, CostPeriod{"2026-01-01", "2026-12-31"}, CostPeriod{"2027-01-01", "2027-12-31"}, zone, NewUsageIndex(uses, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	first, second := got[0].Costs.Totals, got[1].Costs.Totals
	if len(first) != 1 || first[0].Amount != "20" || first[0].PerKm == nil || *first[0].PerKm != "2" ||
		first[0].PerMovingHour == nil || *first[0].PerMovingHour != "40" {
		t.Fatalf("first period: %+v", first)
	}
	if len(first) != 1 || !first[0].Complete || len(got[0].Costs.Issues) != 1 || got[0].Costs.Issues[0].Code != CostIssueUnknownDate {
		t.Fatalf("first period issues: %+v", got[0].Costs)
	}
	if len(second) != 1 || second[0].Amount != "10" || second[0].Complete || second[0].PerKm != nil ||
		second[0].PerMovingHour != nil || len(got[1].Costs.Issues) != 2 ||
		got[1].Costs.Issues[0].Code != CostIssueUnknownCurrency && got[1].Costs.Issues[1].Code != CostIssueUnknownCurrency {
		t.Fatalf("second period: %+v", got[1])
	}
	for i, r := range got {
		if r.Usage[DistanceM].Value != 10000 {
			t.Fatalf("period %d usage: %+v", i, r.Usage)
		}
	}
}

// A counter reading of 5,000 km on 25 March says nothing about when the
// distance before the only recorded ride was covered. Costs per distance
// need the whole distance of the period.
func TestCostPeriodBeforeACounterReadingHasNoRate(t *testing.T) {
	day := func(month time.Month, n int) time.Time { return time.Date(2026, month, n, 8, 0, 0, 0, time.UTC) }
	bike := Target{Kind: GearTarget, ID: "bike"}
	ledger, err := BuildLedger(LedgerInput{Postings: []CostPosting{
		{ID: "purchase", Kind: CostPurchase, State: CostBooked, Target: bike, PayerGearID: bike.ID, At: day(3, 1), Amount: "500", Currency: "EUR"},
		{ID: "service", Kind: CostService, State: CostBooked, Target: bike, PayerGearID: bike.ID, At: day(4, 2), Amount: "50", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	usage := counterIndex(t, []Assignment{
		{GearID: bike.ID, ActivityID: "march", StartedAt: day(3, 20), DistanceM: new(100000.0)},
		{GearID: bike.ID, ActivityID: "april", StartedAt: day(4, 5), DistanceM: new(100000.0)},
	})
	compare := func(value float64) [2]PeriodComparison {
		t.Helper()
		openings := map[Metric]Opening{DistanceM: {Target: bike, At: day(3, 25), Value: value, Source: "manual"}}
		got, err := ledger.ComparePeriods(CounterQuery{Target: bike, Openings: openings}, CostPeriod{"2026-03-01", "2026-03-30"}, CostPeriod{"2026-04-01", "2026-04-30"}, time.UTC, usage)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := compare(5000000)
	for _, metric := range []Metric{DistanceM, UseDays} {
		if m := got[0].Usage[metric]; m.Complete || m.Certainty != CertaintyMinimum || !m.HistoryGap || m.Minimum != m.Value {
			t.Errorf("%s in March %+v, want a minimum with a gap", metric, m)
		}
		if m := got[1].Usage[metric]; !m.Complete || m.HistoryGap {
			t.Errorf("%s in April %+v, want it exact", metric, m)
		}
	}
	if d := got[0].Usage[DistanceM].Value; d != 100000 {
		t.Errorf("distance in March %v", d)
	}
	if c := got[0].Costs.Totals; len(c) != 1 || c[0].Amount != "500" || c[0].PerKm != nil {
		t.Errorf("costs in March %+v, want no rate", c)
	}
	if c := got[1].Costs.Totals; len(c) != 1 || c[0].PerKm == nil || *c[0].PerKm != "0.5" {
		t.Errorf("costs in April %+v", c)
	}
	// A reading the recorded rides explain leaves no question.
	got = compare(100000)
	if m := got[0].Usage[DistanceM]; !m.Complete || got[0].Costs.Totals[0].PerKm == nil {
		t.Errorf("explained reading: %+v %+v", m, got[0].Costs.Totals)
	}
}

// A day the date line skipped has no activities and no bookings.
func TestCostPeriodOfASkippedDayIsEmpty(t *testing.T) {
	bike := Target{Kind: GearTarget, ID: "bike"}
	for _, name := range []string{"Pacific/Apia", "Pacific/Fakaofo"} {
		zone, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2011, 12, 31, 0, 0, 0, 0, zone)
		ledger, err := BuildLedger(LedgerInput{Postings: []CostPosting{{ID: "purchase", Kind: CostPurchase, State: CostBooked, Target: bike, PayerGearID: bike.ID, At: at, Amount: "5", Currency: "EUR"}}})
		if err != nil {
			t.Fatal(err)
		}
		usage := counterIndex(t, []Assignment{{GearID: bike.ID, ActivityID: "ride", StartedAt: at, DistanceM: new(1000.0)}})
		got, err := ledger.ComparePeriods(CounterQuery{Target: bike}, CostPeriod{"2011-12-30", "2011-12-30"}, CostPeriod{"2011-12-31", "2011-12-31"}, zone, usage)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if skipped := got[0]; skipped.CalendarDays != 0 || skipped.Usage[Uses].Value != 0 || !skipped.Usage[Uses].Complete || len(skipped.Costs.Totals) != 0 {
			t.Errorf("%s: skipped day %+v", name, skipped)
		}
		if next := got[1]; next.CalendarDays != 1 || next.Usage[Uses].Value != 1 || len(next.Costs.Totals) != 1 {
			t.Errorf("%s: next day %+v", name, next)
		}
	}
}

func TestLifetimeComparisonExcludesStoredReactivatedUnusedAndIncomplete(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 10)
	closed := LifetimePart{PartID: "old", TypeID: "chain", Status: LifetimeRetired, End: end, HistoryComplete: true, RemovalReason: "wear"}
	consumed := LifetimePart{PartID: "used", TypeID: "chain", Status: LifetimeConsumed, End: end, HistoryComplete: true}
	incomplete := LifetimePart{PartID: "old-gap", TypeID: "chain", Status: LifetimeRetired, End: end}
	reactivated := LifetimePart{PartID: "reactivated", TypeID: "chain", Status: LifetimeActive, HistoryComplete: true}
	stored := LifetimePart{PartID: "stored", TypeID: "chain", Status: LifetimeStored, HistoryComplete: true}
	unused := LifetimePart{PartID: "unused", TypeID: "chain", Status: LifetimeRetired, End: end, HistoryComplete: true}
	timeline := Timeline{Effective: []Span{
		{PartID: closed.PartID, GearID: "gear-a", Position: "front", Start: start, End: end},
		{PartID: consumed.PartID, GearID: "gear-b", Position: "rear", Start: start.AddDate(0, 0, 5), End: end},
		{PartID: incomplete.PartID, GearID: "gear-a", Position: "rear", Start: start, End: end},
		{PartID: reactivated.PartID, GearID: "gear-b", Position: "front", Start: end},
	}}
	ledger, err := BuildLedger(LedgerInput{Postings: []CostPosting{
		{ID: "a", Kind: CostPurchase, State: CostBooked, Target: Target{Kind: PartTarget, ID: closed.PartID}, PayerGearID: "gear-a", At: start, Amount: "20", Currency: "EUR"},
		{ID: "b", Kind: CostPurchase, State: CostBooked, Target: Target{Kind: PartTarget, ID: consumed.PartID}, Storage: true, At: start, Amount: "40", Currency: "EUR"},
	}})
	if err != nil {
		t.Fatal(err)
	}

	got, err := ledger.CompareLifetimes([]LifetimePart{reactivated, incomplete, closed, consumed, stored, unused}, end.AddDate(0, 0, 1), timeline, UsageIndex{})
	if err != nil {
		t.Fatal(err)
	}
	// Parts that were never mounted have no life to compare.
	if slices.ContainsFunc(got.Rows, func(r LifetimeRow) bool { return r.PartID == stored.PartID || r.PartID == unused.PartID }) {
		t.Fatalf("compared unused stock: %+v", got.Rows)
	}
	if len(got.Rows) != 4 || len(got.Averages) != 1 || got.Averages[0].Count != 2 || got.Averages[0].MountedSeconds != 648000 {
		t.Fatalf("unexpected lifetime average: %+v", got.Averages)
	}
	if ids := got.Averages[0].PartIDs; !slices.Equal(ids, []string{closed.PartID, consumed.PartID}) {
		t.Fatalf("average names %v", ids)
	}
	if prices := got.Averages[0].Costs; len(prices) != 1 || prices[0].Amount != "30" {
		t.Fatalf("unexpected average costs: %+v", prices)
	}
	for _, row := range got.Rows {
		if row.PartID == closed.PartID && (!row.Complete || !row.Completed || row.RemovalReason != "wear" || len(row.Positions) != 1 || row.Positions[0].Position != "front") {
			t.Fatalf("retired row lost evidence: %+v", row)
		}
	}
}

func TestLifetimeAverageOfATypeIncludesDerivedTypes(t *testing.T) {
	var parts []LifetimePart
	var spans []Span
	for i, typeID := range []string{"front", "rear", "tire"} {
		path := []string{typeID, "tire"}
		if typeID == "tire" {
			path = path[1:]
		}
		id := typeID + "-part"
		parts = append(parts, LifetimePart{PartID: id, TypeID: typeID, TypePath: path, Status: LifetimeRetired, End: counterAt(1 + i), HistoryComplete: true})
		spans = append(spans, Span{PartID: id, GearID: "bike", Start: counterAt(0), End: counterAt(1 + i)})
	}
	got, err := Ledger{}.CompareLifetimes(parts, counterAt(9), Timeline{Effective: spans}, UsageIndex{})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, average := range got.Averages {
		counts[average.TypeID] = average.Count
	}
	if want := map[string]int{"front": 1, "rear": 1, "tire": 3}; !maps.Equal(counts, want) {
		t.Fatalf("averages %v, want %v", counts, want)
	}
}

func TestLifetimeComparisonKeepsMetricsApart(t *testing.T) {
	moving := int64(3600)
	timed := counterRow(1, "a", 30000)
	timed.MovingTimeS = &moving
	spans := []Span{
		{"timed", "a", "front", counterAt(0), counterAt(5)},
		{"untimed", "b", "front", counterAt(0), counterAt(5)},
	}
	x := counterIndex(t, []Assignment{timed, counterRow(2, "b", 10000)}, spans...)
	var parts []LifetimePart
	for _, s := range spans {
		parts = append(parts, LifetimePart{PartID: s.PartID, TypeID: "chain", Status: LifetimeRetired, End: s.End, HistoryComplete: true})
	}
	got, err := Ledger{}.CompareLifetimes(parts, counterAt(9), Timeline{Effective: spans}, x)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Averages) != 1 || got.Averages[0].Count != 2 {
		t.Fatalf("a missing reading devalued the whole history: %+v", got)
	}
	avg := got.Averages[0]
	if avg.Usage[DistanceM] != 20000 || avg.UsageCount[DistanceM] != 2 || avg.Usage[MovingTimeS] != 3600 || avg.UsageCount[MovingTimeS] != 1 {
		t.Errorf("average=%+v", avg)
	}
	untimed := got.Rows[1]
	if !untimed.Complete || untimed.Usage[DistanceM].Certainty != CertaintyExact ||
		untimed.Usage[MovingTimeS].Certainty != CertaintyMinimum || untimed.Usage[MovingTimeS].MissingReadings != 1 || untimed.Usage[MovingTimeS].HistoryGap {
		t.Errorf("row=%+v", untimed)
	}
}
