package workshop

import (
	"fmt"
	"testing"
	"time"
)

func TestForecastEligibleUseAndLocalDays(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour int) time.Time { return time.Date(2026, 3, day, hour, 0, 0, 0, zone) }
	now := at(31, 15)
	// Unknown activity status before March 3, then two active windows on March 5.
	active := []ActiveSpan{
		{GearID: "a", Start: at(5, 16)},
		{GearID: "a", Start: at(3, 10), End: at(5, 12)},
		{GearID: "b", Start: at(30, 0)},
	}
	mounts := []Span{
		{PartID: "p", GearID: "a", Start: at(2, 0), End: at(30, 0)},
		{PartID: "p", GearID: "b", Start: at(30, 10)},
	}
	var rows []Assignment
	for i, day := range []int{2, 3, 4, 5, 6, 7, 30, 31} {
		rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: "a", StartedAt: at(day, 12), DistanceM: new(56000.)})
	}
	rows[6].GearID = "b"
	rows[7].GearID = "b"
	uses, err := ResolveUsage(rows, mounts)
	if err != nil {
		t.Fatal(err)
	}
	index := NewUsageIndex(uses, time.UTC)
	task := MaintenanceTask{ID: "check", Target: Target{PartTarget, "p"}, Zone: "UTC", Start: at(31, 0), Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 76000}, {Metric: ElapsedDays, Limit: 5}}}
	tasks, err := evaluateTasks(t, index, Projection{}, now, []MaintenanceTask{task})
	if err != nil {
		t.Fatal(err)
	}
	forecast := func() TaskForecast {
		t.Helper()
		got, err := index.Forecast(now, zone, tasks, active, mounts)
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	// 20 km left at 10 km a day: two days, widened to a window that starts
	// tomorrow at the earliest.
	f := forecast()
	if f.EligibleDays != 28 || f.Uses != 5 || f.Conditions[0].DailyRate != 10000 || !f.Estimated || !f.DueAt.Equal(at(32, 0)) || !f.ThroughExclusive.Equal(at(31, 0)) ||
		f.DueWindow == nil || !f.DueWindow.From.Equal(at(32, 0)) || f.DueWindow.Through.Before(at(35, 0)) || f.Conditions[0].DueWindow == nil {
		t.Fatal(f)
	}
	// The exact calendar deadline comes before the window opens.
	tasks[0].Conditions[0].Remaining = 200000
	f = forecast()
	if f.Estimated || f.DueWindow != nil || !f.DueAt.Equal(tasks[0].DueAt) || f.Conditions[0].DueAt.IsZero() || f.Conditions[1].DueWindow != nil {
		t.Fatal(f)
	}
	mounts[1].End = now
	f = forecast()
	if f.Active || !f.Conditions[0].DueAt.IsZero() || f.Estimated || !f.DueAt.Equal(tasks[0].DueAt) {
		t.Fatal(f)
	}
	mounts[1].End = time.Time{}
	active[1].Start = at(4, 0)
	f = forecast()
	if !f.Active || f.MissingDays != 1 || f.MissingUses != 1 || !f.Conditions[0].DueAt.IsZero() {
		t.Fatal(f)
	}
}

func TestForecastWindowAndEvidence(t *testing.T) {
	now := time.Date(2026, 5, 1, 1, 0, 0, 0, time.UTC)
	today := now.Truncate(24 * time.Hour)
	gear := Target{GearTarget, "g"}
	active := []ActiveSpan{{GearID: gear.ID, Start: today.AddDate(-1, 0, 0)}}
	for _, tc := range []struct {
		name      string
		gap, zero bool
		want      bool
	}{
		{"known", false, false, true}, {"incomplete", true, false, false}, {"zero", false, true, false},
	} {
		var rows []Assignment
		for i, days := range []int{-91, -90, -88, -80, -70, -1, 0} {
			distance := 10.
			if tc.zero {
				distance = 0
			}
			rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: gear.ID, StartedAt: today.AddDate(0, 0, days), DistanceM: &distance})
		}
		uses, err := ResolveUsage(rows, nil)
		if err != nil {
			t.Fatal(err)
		}
		index := NewUsageIndex(uses, time.UTC)
		task := MaintenanceTask{ID: "t", Target: gear, Zone: "UTC", Start: today, Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 20}, {Metric: Uses, Limit: 3}}}
		var p Projection
		if tc.gap {
			// Nothing says how much of the opening belongs to the interval.
			p.Openings = map[Target]map[Metric]Opening{gear: {DistanceM: {Target: gear, At: now, Value: 1000, Source: "manual"}}}
		}
		tasks, err := evaluateTasks(t, index, p, now, []MaintenanceTask{task})
		if err != nil {
			t.Fatal(err)
		}
		got, err := index.Forecast(now, time.UTC, tasks, active, nil)
		if err != nil {
			t.Fatal(err)
		}
		f := got[0]
		if f.EligibleDays != 90 || f.Uses != 5 || f.Conditions[0].DueAt.IsZero() == tc.want || f.Conditions[1].DueAt.IsZero() != tc.gap || f.Estimated == tc.gap {
			t.Fatalf("%s: %+v", tc.name, f)
		}
		got, err = index.Forecast(now, time.UTC, tasks, nil, nil)
		if err != nil || got[0].MissingDays != 28 || got[0].MissingUses != 5 || !got[0].DueAt.IsZero() {
			t.Fatalf("%+v %v", got, err)
		}
	}
}

// The window is centred on the exact projected day: 17 uses in 28 days
// leave 28 days for 17 more. One use on each of 17 days spreads it by
// ceil(sqrt(28) * 0.497 / 0.607) = 5 days.
func TestForecastExactDaysDespiteFractionalDailyRate(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	task := TaskStatus{ID: "wax", Target: Target{GearTarget, "ski"}, Conditions: []ConditionStatus{{Metric: Uses, Limit: 17, Remaining: 17, Complete: true}}}
	var rows []Assignment
	for i := range 17 {
		rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: "ski", StartedAt: now.AddDate(0, 0, -i-1).Add(time.Hour)})
	}
	uses, err := ResolveUsage(rows, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewUsageIndex(uses, time.UTC).Forecast(now, time.UTC, []TaskStatus{task}, []ActiveSpan{{GearID: "ski", Start: now.AddDate(0, 0, -28)}}, nil)
	if err != nil || got[0].DueWindow == nil || !got[0].DueAt.Equal(now.AddDate(0, 0, 23)) || !got[0].DueWindow.Through.Equal(now.AddDate(0, 0, 33)) {
		t.Fatalf("%+v %v", got, err)
	}
}

// Legacy gear is known to be active only from the takeover, but the
// rides recorded with it before prove it in use since the first of them.
// A part mounted there since then forecasts from those rides too.
func TestForecastUsesRecordedRidesBeforeTakeover(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 3, d, 12, 0, 0, 0, time.UTC) }
	takeover := day(25)
	mounts := []Span{{PartID: "pads", GearID: "bike", Start: day(1)}}
	var rows []Assignment
	for i, d := range []int{5, 10, 15, 20, 24} {
		rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: "bike", StartedAt: day(d), DistanceM: new(20000.)})
	}
	uses, err := ResolveUsage(rows, mounts)
	if err != nil {
		t.Fatal(err)
	}
	index := NewUsageIndex(uses, time.UTC)
	p := Projection{
		Legacy:    &Takeover{At: takeover, Statuses: []LegacyStatus{{Target: Target{GearTarget, "bike"}, At: takeover, State: "active", Source: "takeover"}}},
		Lifecycle: Lifecycle{active: map[string][]Window{"bike": {{Start: takeover}}}},
	}
	task := MaintenanceTask{ID: "pads", Target: Target{PartTarget, "pads"}, Zone: "UTC", Start: day(1), Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 800000}}}
	now := day(31)
	tasks, err := evaluateTasks(t, index, Projection{}, now, []MaintenanceTask{task})
	if err != nil {
		t.Fatal(err)
	}
	forecast := func() TaskForecast {
		t.Helper()
		got, err := index.Forecast(now, time.UTC, tasks, index.ActiveSpans(p), mounts)
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	if f := forecast(); f.Uses != 5 || f.EligibleDays != 26 || f.MissingUses != 0 || f.MissingDays != 2 {
		t.Fatalf("legacy gear %+v", f)
	}
	// A dated status of the gear, not the takeover, starts its activity.
	p.Legacy.Statuses[0].Source = "retired_at"
	if f := forecast(); f.Uses != 0 || f.EligibleDays != 6 {
		t.Fatalf("dated status %+v", f)
	}
}

// The window widens with irregular usage and never falls below three days
// or a tenth of the projected time on each side. Calendar limits and due
// tasks get no window; a calendar-only task reports no missing data.
func TestForecastWindowFollowsUsageRegularity(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	today := now.Truncate(24 * time.Hour)
	active := []ActiveSpan{{GearID: "bike", Start: today.AddDate(-1, 0, 0)}}
	index := func(every int, km float64) UsageIndex {
		var rows []Assignment
		for d := 1; d <= 90; d += every {
			rows = append(rows, Assignment{ActivityID: fmt.Sprint(d), GearID: "bike", StartedAt: today.AddDate(0, 0, -d).Add(10 * time.Hour), DistanceM: new(km * 1000)})
		}
		uses, err := ResolveUsage(rows, nil)
		if err != nil {
			t.Fatal(err)
		}
		return NewUsageIndex(uses, time.UTC)
	}
	task := func(state DueState, remainingKM float64, deadline time.Time) TaskStatus {
		return TaskStatus{ID: "t", Target: Target{GearTarget, "bike"}, State: state, DueAt: deadline, Primary: 0,
			Conditions: []ConditionStatus{{Metric: DistanceM, Limit: 5e6, Remaining: remainingKM * 1000, Complete: true}}}
	}
	project := func(x UsageIndex, s TaskStatus) TaskForecast {
		t.Helper()
		got, err := x.Forecast(now, time.UTC, []TaskStatus{s}, active, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	window := func(f TaskForecast) (int, int) {
		t.Helper()
		if f.DueWindow == nil || !f.Estimated || !f.DueAt.Equal(f.DueWindow.From) {
			t.Fatalf("no estimate: %+v", f)
		}
		return CalendarDays(today, f.DueWindow.From, time.UTC), CalendarDays(today, f.DueWindow.Through, time.UTC)
	}
	daily := index(1, 10)
	// Identical days: the minimum spread of three days, then a tenth.
	if from, through := window(project(daily, task(Current, 100, time.Time{}))); from != 7 || through != 13 {
		t.Fatalf("regular 100 km: %d..%d", from, through)
	}
	if from, through := window(project(daily, task(DueSoon, 1000, time.Time{}))); from != 90 || through != 110 {
		t.Fatalf("regular 1000 km: %d..%d", from, through)
	}
	// A weekly ride of 70 km is the same mean rate, but far less regular.
	weekly := index(7, 70)
	from, through := window(project(weekly, task(Current, 1000, time.Time{})))
	if through-from <= 20 || from > 90 || through < 110 {
		t.Fatalf("weekly 1000 km: %d..%d", from, through)
	}
	// An exact deadline inside the window ends it; one before it decides.
	inside := today.AddDate(0, 0, 100)
	f := project(daily, task(Current, 1000, inside))
	if from, through := window(f); from != 90 || through != 100 {
		t.Fatalf("deadline inside: %d..%d", from, through)
	}
	before := today.AddDate(0, 0, 90)
	if f := project(daily, task(Current, 1000, before)); f.Estimated || f.DueWindow != nil || !f.DueAt.Equal(before) || f.Conditions[0].DueWindow == nil {
		t.Fatalf("deadline first: %+v", f)
	}
	// A task already due needs no estimate.
	if f := project(daily, task(Due, 1000, time.Time{})); f.Estimated || f.DueWindow != nil {
		t.Fatalf("due: %+v", f)
	}
	// Without enough data the shortfall is reported, for usage limits only.
	none := NewUsageIndex(nil, time.UTC)
	if f := project(none, task(Current, 1000, time.Time{})); f.DueWindow != nil || f.MissingDays != 0 || f.MissingUses != 5 {
		t.Fatalf("no rides: %+v", f)
	}
	calendar := TaskStatus{ID: "c", Target: Target{GearTarget, "bike"}, State: Current, DueAt: before, Primary: 0,
		Conditions: []ConditionStatus{{Metric: ElapsedDays, Limit: 90, Complete: true, DueAt: before}}}
	if f := project(none, calendar); f.MissingDays != 0 || f.MissingUses != 0 || f.Estimated || f.DueWindow != nil || f.Conditions[0].DueWindow != nil {
		t.Fatalf("calendar only: %+v", f)
	}
	// The notice carries the window of its task's forecast.
	est := project(daily, task(Current, 100, time.Time{}))
	board, err := BuildNotices(NoticeSet{Tasks: []TaskStatus{task(Current, 100, time.Time{})}, Forecasts: []TaskForecast{est}})
	if err != nil {
		t.Fatal(err)
	}
	if n := board.Ranked()[0]; n.DueWindow == nil || *n.DueWindow != *est.DueWindow || !n.Estimated || !n.DueAt.Equal(est.DueWindow.From) {
		t.Fatalf("notice: %+v", n)
	}
}

// The mounted member of a running rotation gets a forecast of its swap like
// a task on that part: with too little recent use, it names what is
// missing; with enough, it estimates the window. The stored member and a
// paused group get none.
func TestForecastRotationSwap(t *testing.T) {
	zone := time.UTC
	at := func(day int) time.Time { return time.Date(2026, 3, day, 12, 0, 0, 0, zone) }
	now := at(31)
	mounts := []Span{{PartID: "chain-b", GearID: "bike", Start: at(1)}}
	active := []ActiveSpan{{GearID: "bike", Start: at(1)}}
	view := func(remaining float64, paused bool) []RotationView {
		progress := func(minimum float64) *RotationInstallProgress {
			return &RotationInstallProgress{Metric: DistanceM, Limit: 400000, Minimum: minimum, Complete: true, Remaining: new(remaining)}
		}
		return []RotationView{{
			ID: "chains", ActivePartID: "chain-b", Paused: paused,
			Rows: []RotationMemberView{{PartID: "chain-a", Progress: progress(0)}, {PartID: "chain-b", Progress: progress(400000 - remaining)}},
		}}
	}
	index := func(days []int) UsageIndex {
		var rows []Assignment
		for i, day := range days {
			rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: "bike", StartedAt: at(day), DistanceM: new(20000.)})
		}
		uses, err := ResolveUsage(rows, mounts)
		if err != nil {
			t.Fatal(err)
		}
		return NewUsageIndex(uses, time.UTC)
	}

	few := view(380000, false)
	if err := index([]int{29, 30}).ForecastRotations(now, zone, few, active, mounts); err != nil {
		t.Fatal(err)
	}
	f := few[0].Rows[1].Progress.Forecast
	if f == nil || f.Estimated || f.MissingUses != 3 || f.MissingDays != 0 || few[0].Rows[0].Progress.Forecast != nil {
		t.Fatalf("few uses: %+v / %+v", f, few[0].Rows[0].Progress.Forecast)
	}

	enough := view(380000, false)
	if err := index([]int{3, 8, 13, 18, 23, 28}).ForecastRotations(now, zone, enough, active, mounts); err != nil {
		t.Fatal(err)
	}
	if f := enough[0].Rows[1].Progress.Forecast; f == nil || !f.Estimated || f.DueWindow == nil || f.MissingUses != 0 || f.MissingDays != 0 {
		t.Fatalf("enough uses: %+v", f)
	}

	paused := view(380000, true)
	if err := index([]int{29, 30}).ForecastRotations(now, zone, paused, active, mounts); err != nil {
		t.Fatal(err)
	}
	if paused[0].Rows[1].Progress.Forecast != nil {
		t.Fatal("a paused rotation got a forecast")
	}
}
