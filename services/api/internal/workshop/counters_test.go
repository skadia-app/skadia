package workshop

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

func counterAt(hour int) time.Time {
	return time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
}

func counterRow(hour int, gear string, metres float64) Assignment {
	return Assignment{ActivityID: fmt.Sprint(hour), GearID: gear, StartedAt: counterAt(hour), DistanceM: &metres}
}

func counterIndex(t testing.TB, rows []Assignment, spans ...Span) UsageIndex {
	t.Helper()
	facts, err := ResolveUsage(rows, spans)
	if err != nil {
		t.Fatal(err)
	}
	return NewUsageIndex(facts, time.UTC)
}

func countFor(t testing.TB, x UsageIndex, q CounterQuery) map[Metric]Counter {
	t.Helper()
	got, err := x.Counters(q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCounterPeriodLocationAndPosition(t *testing.T) {
	rows := []Assignment{
		counterRow(1, "a", 30000), counterRow(2, "a", 40000), counterRow(3, "b", 20000), counterRow(4, "a", 10000),
	}
	for i, gain := range []float64{600, 900, 350, 150} {
		rows[i].ElevationGainM = &gain
	}
	x := counterIndex(t, rows,
		Span{"p", "a", "front", counterAt(1), counterAt(2)},
		Span{"p", "b", "front", counterAt(3), counterAt(4)},
		Span{"p", "a", "rear", counterAt(4), time.Time{}},
	)
	for _, tc := range []struct {
		gear, position     string
		from, to           int
		metres, gain, uses float64
	}{
		{"", "", 0, 5, 60000, 1100, 3},
		{"a", "", 0, 5, 40000, 750, 2},
		{"", "front", 0, 5, 50000, 950, 2},
		{"a", "rear", 0, 5, 10000, 150, 1},
		{"", "", 3, 5, 30000, 500, 2},
		{"", "", 2, 3, 0, 0, 0},
	} {
		q := CounterQuery{Target: Target{PartTarget, "p"}, Mode: Period, GearID: tc.gear, Position: tc.position, Start: counterAt(tc.from), End: counterAt(tc.to)}
		got := countFor(t, x, q)
		if got[DistanceM].Value != tc.metres || got[ElevationGainM].Value != tc.gain || got[Uses].Value != tc.uses || !got[DistanceM].Complete {
			t.Errorf("%+v => %+v", tc, got)
		}
	}
}

func TestCounterOpeningAndRunningShare(t *testing.T) {
	target := Target{PartTarget, "chain"}
	opening := Opening{Target: target, At: counterAt(3), Value: 500000, Source: "manual"}
	for _, tc := range []struct {
		name            string
		earlier         []Assignment
		share           *float64
		want            float64
		lower, conflict bool
	}{
		{"unconfirmed", nil, nil, 60000, true, false},
		{"confirmed", nil, new(35000.), 95000, false, false},
		{"imported", []Assignment{counterRow(1, "bike", 25000)}, new(35000.), 95000, false, false},
		{"observed only", []Assignment{counterRow(1, "bike", 25000)}, nil, 85000, true, false},
		{"exceeds share", []Assignment{counterRow(1, "bike", 25000), counterRow(2, "bike", 15000)}, new(35000.), 100000, true, true},
		{"exceeds total", nil, new(500001.), 60000, true, true},
		{"zero confirmed", nil, new(0.), 60000, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := append(slices.Clone(tc.earlier), counterRow(3, "bike", 60000))
			x := counterIndex(t, rows, Span{"chain", "bike", "drive", counterAt(0), time.Time{}})
			q := CounterQuery{Target: target, Mode: Lifetime, Openings: map[Metric]Opening{DistanceM: opening}}
			all := countFor(t, x, q)
			total := all[DistanceM]
			if total.Value != 560000 || !total.Complete || total.Source != FromOpening || total.Opening == nil || *total.Opening != opening || total.Unattributed != 500000-total.Before.Value {
				t.Fatalf("lifetime=%+v", total)
			}
			// Rides nobody recorded belong to the balance, so every other metric is a minimum.
			if all[Uses].Value != float64(len(rows)) || all[Uses].Certainty != CertaintyMinimum || all[ElevationGainM].Certainty != CertaintyMinimum {
				t.Fatalf("uses=%+v", all[Uses])
			}
			q.Mode, q.Start = Running, counterAt(0)
			if tc.share != nil {
				q.Confirmed = map[Metric]float64{DistanceM: *tc.share}
			}
			running := countFor(t, x, q)
			if uses := running[Uses]; uses.Complete != (tc.name == "zero confirmed") {
				t.Errorf("running uses=%+v", uses)
			}
			got := running[DistanceM]
			if got.Value != tc.want || got.Minimum != tc.want || (got.Certainty == CertaintyMinimum) != tc.lower || got.HistoryGap != (tc.lower && !tc.conflict) || got.Complete == tc.lower || got.Conflict != tc.conflict {
				t.Errorf("running=%+v", got)
			}
			if !tc.lower && got.Source != FromConfirmation {
				t.Errorf("source=%s", got.Source)
			}
			q.Mode = Period
			if got := countFor(t, x, q)[DistanceM]; got.Value != total.Before.Value+60000 || got.Certainty != CertaintyMinimum || !got.HistoryGap || got.Opening != nil {
				t.Errorf("period=%+v", got)
			}
			q.Mode, q.Start, q.Confirmed = Running, counterAt(3), nil
			if got := countFor(t, x, q)[DistanceM]; got.Value != 60000 || !got.Complete {
				t.Errorf("new service=%+v", got)
			}
		})
	}
}

// An opening holds usage without a known time. A period or mounting that
// begins before it may contain some of it.
func TestCounterPeriodBeforeAnOpening(t *testing.T) {
	x := counterIndex(t, []Assignment{counterRow(1, "a", 10000), counterRow(3, "b", 20000), counterRow(6, "a", 5000)},
		Span{"p", "a", "front", counterAt(1), counterAt(2)}, Span{"p", "b", "front", counterAt(3), counterAt(4)}, Span{"p", "a", "front", counterAt(5), time.Time{}})
	part := Target{PartTarget, "p"}
	for _, tc := range []struct {
		name     string
		opening  float64
		from, to int
		gear     string
		value    float64
		gap      bool
	}{
		{"reaching beyond the opening", 90000, 0, 7, "", 35000, true},
		{"ending before the opening", 90000, 0, 2, "", 10000, true},
		{"at one gear", 90000, 0, 7, "a", 15000, true},
		{"without activities", 90000, 2, 3, "", 0, true},
		{"from the opening on", 90000, 5, 7, "", 5000, false},
		{"after the opening", 90000, 6, 7, "", 5000, false},
		// The uses of every gear explain the reading.
		{"nothing unknown", 30000, 0, 2, "", 10000, false},
		{"rounding", 30000 + 1e-7, 0, 2, "", 10000, false},
		{"less than recorded", 20000, 0, 2, "", 10000, false},
	} {
		got := countFor(t, x, CounterQuery{Target: part, Mode: Period, Start: counterAt(tc.from), End: counterAt(tc.to), GearID: tc.gear,
			Openings: map[Metric]Opening{DistanceM: {Target: part, At: counterAt(5), Value: tc.opening, Source: "manual"}}})
		c, days := got[DistanceM], got[UseDays]
		if c.Value != tc.value || c.Minimum != tc.value || c.Opening != nil || c.HistoryGap != tc.gap || c.Complete == tc.gap || (c.Certainty == CertaintyMinimum) != tc.gap {
			t.Errorf("%s: %+v", tc.name, c)
		}
		if days.HistoryGap != tc.gap || days.Complete == tc.gap {
			t.Errorf("%s: days of use %+v", tc.name, days)
		}
		// The usage behind the balance is unknown in every metric.
		if uses := got[Uses]; uses.HistoryGap != tc.gap || uses.Complete == tc.gap {
			t.Errorf("%s: uses %+v", tc.name, uses)
		}
	}
	if got := countFor(t, x, CounterQuery{Target: part, Mode: Period, Openings: map[Metric]Opening{DistanceM: {Target: part, At: counterAt(5), Value: 90000, Source: "manual"}}}); got[DistanceM].Certainty != CertaintyMinimum {
		t.Errorf("open period: %+v", got[DistanceM])
	}
	if _, err := x.Counters(CounterQuery{Target: part, Mode: Period, Openings: map[Metric]Opening{DistanceM: {Target: Target{GearTarget, "a"}, At: counterAt(5), Value: 1, Source: "manual"}}}); err == nil {
		t.Error("opening of another item accepted")
	}
}

func TestCounterImportedOpening(t *testing.T) {
	target := Target{PartTarget, "tyre"}
	early := counterRow(1, "bike", 30000)
	late := counterRow(3, "bike", 10000)
	x := counterIndex(t, []Assignment{early, late}, Span{"tyre", "bike", "rear", counterAt(2), time.Time{}})
	q := CounterQuery{Target: target, Mode: Lifetime, Openings: map[Metric]Opening{
		DistanceM: {Target: target, At: counterAt(2), Source: "legacy", Value: 240000, Estimated: true},
	}, Gaps: map[Metric]bool{Uses: true}}
	all := countFor(t, x, q)
	got := all[DistanceM]
	if got.Value != 250000 || got.Minimum != 10000 || got.Complete || !got.Estimated || got.Certainty != CertaintyEstimate || got.Opening.Source != "legacy" || got.Before.Value != 0 {
		t.Fatalf("imported=%+v", got)
	}
	if all[Uses].Value != 1 || all[Uses].Certainty != CertaintyMinimum {
		t.Errorf("unknown history=%+v", all[Uses])
	}
	x = counterIndex(t, []Assignment{early, late}, Span{"tyre", "bike", "rear", counterAt(1), time.Time{}})
	if got := countFor(t, x, q)[DistanceM]; got.Value != 250000 || got.Before.Value != 30000 || got.Unattributed != 210000 {
		t.Errorf("earlier evidence=%+v", got)
	}
	q.End = counterAt(1).Add(time.Minute)
	if got := countFor(t, x, q)[DistanceM]; got.Value != 30000 || got.Certainty != CertaintyMinimum || got.Source != FromActivities {
		t.Errorf("historical view=%+v", got)
	}
	q.End = time.Time{}
	q.Openings[DistanceM] = Opening{Target: target, At: counterAt(2), Source: "manual", Value: 25000}
	if got := countFor(t, x, q)[DistanceM]; !got.Conflict || got.Complete || got.Before.Value != 30000 || got.Value != 35000 {
		t.Errorf("contradiction=%+v", got)
	}
}

func TestCounterMultisportPeriodAndService(t *testing.T) {
	whole, first, last := counterRow(0, "shoes", 50000), counterRow(1, "shoes", 8000), counterRow(3, "shoes", 4000)
	first.ParentID, last.ParentID = whole.ActivityID, whole.ActivityID
	facts, err := ResolveUsage([]Assignment{whole, first, last}, nil)
	if err != nil {
		t.Fatal(err)
	}
	x := NewUsageIndex(facts, time.UTC)
	q := CounterQuery{Mode: Period, Target: Target{GearTarget, "shoes"}, End: counterAt(1)}
	if got := countFor(t, x, q); got[DistanceM].Value != 0 || got[Uses].Value != 0 || !got[DistanceM].Complete {
		t.Fatal(got)
	}
	q.End = time.Time{}
	if got := countFor(t, x, q); got[DistanceM].Value != 12000 || got[Uses].Value != 1 {
		t.Fatal(got)
	}
	q.Start = counterAt(2)
	for _, mode := range []CounterMode{Period, Running} {
		q.Mode = mode
		if got := countFor(t, x, q); got[DistanceM].Value != 4000 || got[Uses].Value != 0 || !got[Uses].Complete {
			t.Fatal(got)
		}
		for _, u := range facts {
			if q.Matches(u) != (u.ActivityID == last.ActivityID) {
				t.Errorf("unexpected match for %v", u.ActivityID)
			}
		}
	}
}

func TestCounterMetricGaps(t *testing.T) {
	a := counterRow(1, "boots", 12000)
	a.MovingTimeSOverride = new(int64(60))
	b := a
	b.MovingTimeSOverride = new(int64(30))
	c := counterRow(2, "boots", 8000)
	c.MovingTimeS = new(int64(100))
	x := counterIndex(t, []Assignment{a, b, c})
	q := CounterQuery{Target: Target{GearTarget, "boots"}, Mode: Period}
	got := countFor(t, x, q)
	if got[DistanceM].Value != 20000 || !got[DistanceM].Complete || got[Uses].Value != 2 || !got[Uses].Complete {
		t.Fatal(got)
	}
	if v := got[MovingTimeS]; v.Value != 100 || !v.Conflict || v.Certainty != CertaintyMinimum || v.Complete || v.HistoryGap || v.MissingReadings != 0 {
		t.Error(v)
	}
	if v := got[ElapsedTimeS]; v.Value != 0 || v.Complete || v.Conflict || v.MissingReadings != 2 || v.HistoryGap || v.Certainty != CertaintyMinimum {
		t.Error(v)
	}
	c.Provisional = true
	x = counterIndex(t, []Assignment{a, b, c})
	if v := countFor(t, x, q)[DistanceM]; !v.Provisional || v.Certainty != CertaintyEstimate || v.Value != 20000 || v.Minimum != 12000 {
		t.Error(v)
	}
}

func TestCounterRejectsInvalidInputs(t *testing.T) {
	target := Target{PartTarget, "part"}
	start := counterAt(1)
	for _, q := range []CounterQuery{
		{Target: target, Mode: Running},
		{Target: target, Mode: Period, Start: start, End: start.Add(-1)},
		{Target: target, Mode: Lifetime, GearID: "bike"},
		{Target: target, Mode: Lifetime, Openings: map[Metric]Opening{DistanceM: {Target: Target{GearTarget, "bike"}, At: start, Value: 100, Source: "manual"}}},
		{Target: target, Mode: Lifetime, Openings: map[Metric]Opening{Uses: {Target: target, At: start, Value: 1.5, Source: "manual"}}},
		{Target: target, Mode: Lifetime, Openings: map[Metric]Opening{DistanceM: {Target: target, At: start, Value: math.NaN(), Source: "manual"}}},
		{Target: target, Mode: Running, Start: start, Confirmed: map[Metric]float64{Uses: 5}},
	} {
		if _, err := NewUsageIndex(nil, time.UTC).Counters(q); err == nil {
			t.Errorf("accepted %+v", q)
		}
	}
}

func TestCounterTransfersAndTemporaryParts(t *testing.T) {
	rows := []Assignment{
		counterRow(1, "shoes", 12000), counterRow(2, "boots", 8000),
		counterRow(3, "skis", 6000), counterRow(4, "skis", 10000),
	}
	rows[2].ElevationGainM, rows[3].ElevationGainM = new(600.), new(800.)
	x := counterIndex(t, rows,
		Span{"insoles", "shoes", "", counterAt(1), counterAt(2)},
		Span{"insoles", "boots", "", counterAt(2), time.Time{}},
		Span{"skins", "skis", "", counterAt(3), counterAt(4)},
	)
	for _, tc := range []struct {
		target Target
		metric Metric
		want   float64
	}{
		{Target{GearTarget, "shoes"}, DistanceM, 12000},
		{Target{GearTarget, "boots"}, DistanceM, 8000},
		{Target{PartTarget, "insoles"}, DistanceM, 20000},
		{Target{GearTarget, "skis"}, ElevationGainM, 1400},
		{Target{PartTarget, "skins"}, ElevationGainM, 600},
	} {
		q := CounterQuery{Target: tc.target, Mode: Running, Start: counterAt(1)}
		if got := countFor(t, x, q)[tc.metric]; got.Value != tc.want || !got.Complete {
			t.Errorf("%v=%+v", tc.target, got)
		}
	}
}

func TestCounterDistinctOpeningDates(t *testing.T) {
	target := Target{GearTarget, "bike"}
	rows := []Assignment{counterRow(1, "bike", 12000), counterRow(2, "bike", 8000)}
	rows[1].MovingTimeS = new(int64(800))
	x := counterIndex(t, rows)
	q := CounterQuery{Target: target, Mode: Lifetime, Openings: map[Metric]Opening{
		DistanceM:   {Target: target, At: counterAt(2), Value: 15000, Source: "manual"},
		Uses:        {Target: target, At: counterAt(1), Value: 5, Source: "manual"},
		MovingTimeS: {Target: target, At: counterAt(2), Value: 5000, Source: "manual"},
	}}
	got := countFor(t, x, q)
	for m, want := range map[Metric]float64{DistanceM: 23000, Uses: 7, MovingTimeS: 5800} {
		if got[m].Value != want || !got[m].Complete {
			t.Errorf("%s=%+v", m, got[m])
		}
	}
}

func BenchmarkCounters(b *testing.B) {
	rows := make([]Assignment, 10000)
	for i := range rows {
		rows[i] = counterRow(i, fmt.Sprint(i%10), 1000)
	}
	var spans []Span
	var queries []CounterQuery
	for part := range 200 {
		id := fmt.Sprint(part)
		queries = append(queries, CounterQuery{Target: Target{PartTarget, id}, Mode: Lifetime})
		for n := range 5 {
			spans = append(spans, Span{id, fmt.Sprint((part + n) % 10), "", counterAt(2000 * n), counterAt(2000 * (n + 1))})
		}
	}
	facts, err := ResolveUsage(rows, spans)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		x := NewUsageIndex(facts, time.UTC)
		for _, q := range queries {
			got, err := x.Counters(q)
			if err != nil || got[DistanceM].Value != 1000000 || got[Uses].Value != 1000 {
				b.Fatalf("counters=%v err=%v", got, err)
			}
		}
	}
}

// Several activities on one local date are one day of use. The date follows
// the zone of the account, the selected period and the mounting, while an
// opening balance leaves the number of days open.
func TestDaysOfUse(t *testing.T) {
	zone := time.FixedZone("east", 2*3600)
	at := func(day, hour int) time.Time { return time.Date(2026, 5, day, hour, 0, 0, 0, zone) }
	row := func(id string, when time.Time) Assignment {
		return Assignment{ActivityID: id, GearID: "rope", StartedAt: when, DistanceM: new(0.0)}
	}
	review := row("review", at(4, 12))
	review.Provisional = true
	again := row("again", at(3, 12))
	again.Provisional = true
	uses, err := ResolveUsage([]Assignment{
		row("early", at(1, 1)), row("late", at(1, 23)), // 30 April and 1 May in UTC.
		row("next", at(3, 9)), again, review,
	}, []Span{{PartID: "bag", GearID: "rope", Start: at(2, 0)}})
	if err != nil {
		t.Fatal(err)
	}
	x := NewUsageIndex(uses, zone)
	rope, bag := Target{GearTarget, "rope"}, Target{PartTarget, "bag"}
	opening := func(value float64) map[Metric]Opening {
		return map[Metric]Opening{Uses: {Target: rope, At: at(3, 0), Value: value, Source: "manual"}}
	}
	for name, tc := range map[string]struct {
		q              CounterQuery
		value, minimum float64
		certainty      Certainty
	}{
		"open review":     {CounterQuery{Target: rope, Mode: Lifetime}, 3, 2, CertaintyEstimate},
		"period":          {CounterQuery{Target: rope, Mode: Period, Start: at(1, 0), End: at(4, 0)}, 2, 2, CertaintyExact},
		"one day":         {CounterQuery{Target: rope, Mode: Period, Start: at(1, 0), End: at(2, 0)}, 1, 1, CertaintyExact},
		"part":            {CounterQuery{Target: bag, Mode: Period, End: at(4, 0)}, 1, 1, CertaintyExact},
		"covered balance": {CounterQuery{Target: rope, Mode: Lifetime, End: at(4, 0), Openings: opening(2)}, 2, 2, CertaintyExact},
		"larger balance":  {CounterQuery{Target: rope, Mode: Lifetime, End: at(4, 0), Openings: opening(9)}, 2, 2, CertaintyMinimum},
		"unproven share":  {CounterQuery{Target: rope, Mode: Running, Start: at(1, 0), End: at(4, 0), Openings: opening(9)}, 2, 2, CertaintyMinimum},
		"explained share": {CounterQuery{Target: rope, Mode: Running, Start: at(1, 0), End: at(4, 0), Openings: opening(2)}, 2, 2, CertaintyExact},
		"unknown history": {CounterQuery{Target: rope, Mode: Period, End: at(4, 0), StartUnknown: true}, 2, 2, CertaintyMinimum},
		"unused":          {CounterQuery{Target: Target{GearTarget, "other"}, Mode: Lifetime}, 0, 0, CertaintyExact},
	} {
		got := countFor(t, x, tc.q)[UseDays]
		if got.Value != tc.value || got.Minimum != tc.minimum || got.Certainty != tc.certainty {
			t.Errorf("%s = %+v", name, got)
		}
	}
	entered := map[Metric]Opening{UseDays: {Target: rope, At: at(3, 0), Value: 2, Source: "manual"}}
	if _, err := x.Counters(CounterQuery{Target: rope, Mode: Lifetime, Openings: entered}); err == nil {
		t.Error("accepted a balance of days")
	}
}

func TestCounterMissingReadingsWithoutCredit(t *testing.T) {
	task := maintenanceTask()
	opening := Opening{Target: task.Target, At: maintenanceTime(3), Value: 50000, Source: "manual"}
	x := maintenanceIndex(t, Assignment{StartedAt: maintenanceTime(1)}, Assignment{StartedAt: maintenanceTime(2), DistanceM: new(20000.)}, Assignment{StartedAt: maintenanceTime(4)})
	for _, tc := range []struct {
		name  string
		share map[Metric]float64
		want  int
	}{
		{"absent", nil, 2},
		{"conflict", map[Metric]float64{DistanceM: 10000}, 2},
		{"credited", map[Metric]float64{DistanceM: 30000}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Projection{Openings: map[Target]map[Metric]Opening{task.Target: {DistanceM: opening}},
				shares: map[shareKey]map[Metric]float64{{task.Target, task.Start}: tc.share}}
			tasks, err := evaluateTasks(t, x, p, maintenanceTime(5), []MaintenanceTask{task})
			if err != nil {
				t.Fatal(err)
			}
			if got := tasks[0].Conditions[1].MissingReadings; got != tc.want {
				t.Fatalf("missing readings = %d, want %d", got, tc.want)
			}
		})
	}
}
