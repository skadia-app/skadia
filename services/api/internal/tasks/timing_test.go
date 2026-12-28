package tasks

import (
	"errors"
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func TestNextRunTable(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	utc := time.UTC
	at := func(loc *time.Location, y int, m time.Month, d, h, mi int) time.Time {
		return time.Date(y, m, d, h, mi, 0, 0, loc)
	}
	runAt := at(utc, 2026, 12, 24, 8, 0)
	cases := []struct {
		name  string
		spec  Timing
		after time.Time
		want  time.Time
	}{
		{"interval", Timing{Kind: KindInterval, IntervalSeconds: 600}, at(utc, 2026, 1, 1, 0, 0), at(utc, 2026, 1, 1, 0, 10)},
		{"daily later today", Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:30", Timezone: "UTC"}, at(utc, 2026, 3, 1, 1, 0), at(utc, 2026, 3, 1, 3, 30)},
		{"daily tomorrow", Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:30", Timezone: "UTC"}, at(utc, 2026, 3, 1, 3, 30), at(utc, 2026, 3, 2, 3, 30)},
		// 2026-12-08 is a Tuesday.
		{"weekly monday", Timing{Kind: KindCalendar, Frequency: FreqWeekly, Weekday: 1, Time: "03:00", Timezone: "UTC"}, at(utc, 2026, 12, 8, 12, 0), at(utc, 2026, 12, 14, 3, 0)},
		{"weekly same day earlier", Timing{Kind: KindCalendar, Frequency: FreqWeekly, Weekday: 2, Time: "13:00", Timezone: "UTC"}, at(utc, 2026, 12, 8, 12, 0), at(utc, 2026, 12, 8, 13, 0)},
		{"monthly clamp february", Timing{Kind: KindCalendar, Frequency: FreqMonthly, Day: 31, Time: "04:00", Timezone: "UTC"}, at(utc, 2027, 2, 1, 0, 0), at(utc, 2027, 2, 28, 4, 0)},
		{"monthly clamp leap february", Timing{Kind: KindCalendar, Frequency: FreqMonthly, Day: 31, Time: "04:00", Timezone: "UTC"}, at(utc, 2028, 2, 1, 0, 0), at(utc, 2028, 2, 29, 4, 0)},
		{"monthly clamp april", Timing{Kind: KindCalendar, Frequency: FreqMonthly, Day: 31, Time: "04:00", Timezone: "UTC"}, at(utc, 2027, 3, 31, 5, 0), at(utc, 2027, 4, 30, 4, 0)},
		{"missed run computes from now", Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "02:00", Timezone: "UTC"}, at(utc, 2026, 5, 10, 9, 0), at(utc, 2026, 5, 11, 2, 0)},
		// 2026-03-29: Berlin skips 02:00-03:00.
		{"dst gap moves to end of gap", Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "02:30", Timezone: "Europe/Berlin"}, at(berlin, 2026, 3, 28, 12, 0), at(berlin, 2026, 3, 29, 3, 0)},
		// 2026-10-25: Berlin repeats 02:00-03:00; first occurrence is CEST.
		{"dst overlap first occurrence", Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "02:30", Timezone: "Europe/Berlin"}, at(berlin, 2026, 10, 24, 12, 0), time.Date(2026, 10, 25, 0, 30, 0, 0, utc)},
		{"once future", Timing{Kind: KindOnce, RunAt: &runAt}, at(utc, 2026, 12, 1, 0, 0), runAt},
		{"once past", Timing{Kind: KindOnce, RunAt: &runAt}, at(utc, 2026, 12, 25, 0, 0), time.Time{}},
		{"event", Timing{Kind: KindEvent, EventKey: "x"}, at(utc, 2026, 12, 25, 0, 0), time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.spec.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			got, err := NextRun(tc.spec, tc.after)
			if err != nil {
				t.Fatalf("NextRun: %v", err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNextRunsDSTFarOffsetAndPartialHour(t *testing.T) {
	cases := []struct {
		name, zone, clock string
		after             time.Time
		want              [2]time.Time
	}{
		{
			name: "Auckland spring gap", zone: "Pacific/Auckland", clock: "02:30",
			after: time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC),
			want:  [2]time.Time{time.Date(2026, 9, 26, 14, 0, 0, 0, time.UTC), time.Date(2026, 9, 27, 13, 30, 0, 0, time.UTC)},
		},
		{
			name: "Auckland autumn overlap", zone: "Pacific/Auckland", clock: "02:30",
			after: time.Date(2026, 4, 4, 0, 0, 0, 0, time.UTC),
			want:  [2]time.Time{time.Date(2026, 4, 4, 13, 30, 0, 0, time.UTC), time.Date(2026, 4, 5, 14, 30, 0, 0, time.UTC)},
		},
		{
			name: "Chatham spring gap", zone: "Pacific/Chatham", clock: "03:00",
			after: time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC),
			want:  [2]time.Time{time.Date(2026, 9, 26, 14, 0, 0, 0, time.UTC), time.Date(2026, 9, 27, 13, 15, 0, 0, time.UTC)},
		},
		{
			name: "Lord Howe half-hour spring gap", zone: "Australia/Lord_Howe", clock: "02:15",
			after: time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC),
			want:  [2]time.Time{time.Date(2026, 10, 3, 15, 30, 0, 0, time.UTC), time.Date(2026, 10, 4, 15, 15, 0, 0, time.UTC)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: tc.clock, Timezone: tc.zone}
			runs, err := NextRuns(spec, tc.after, len(tc.want))
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != len(tc.want) {
				t.Fatalf("got %d runs, want %d", len(runs), len(tc.want))
			}
			for i, want := range tc.want {
				if !runs[i].Equal(want) {
					t.Errorf("run %d = %s, want %s", i, runs[i], want)
				}
			}
		})
	}
}

func TestNextRunDSTOverlapFiresOnceThatDay(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	spec := Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "02:30", Timezone: "Europe/Berlin"}
	first, err := NextRun(spec, time.Date(2026, 10, 24, 12, 0, 0, 0, berlin))
	if err != nil {
		t.Fatal(err)
	}
	// The run finishes inside the repeated hour (02:45 CET, after the first
	// 02:30 CEST). The next run must be the next day, not 02:30 CET.
	finished := time.Date(2026, 10, 25, 1, 45, 0, 0, time.UTC)
	if !finished.After(first) {
		t.Fatalf("setup: finished %s not after first %s", finished, first)
	}
	next, err := NextRun(spec, finished)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 26, 2, 30, 0, 0, berlin); !next.Equal(want) {
		t.Fatalf("next = %s, want %s", next, want)
	}
}

func TestNextRunEveryTwoWeeksStaysOnAnchor(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	// Anchor Monday 2026-03-02; every 2 weeks on Monday 03:00.
	spec := Timing{Kind: KindCalendar, Frequency: FreqWeekly, Every: 2, Anchor: "2026-03-02", Weekday: 1, Time: "03:00", Timezone: "Europe/Berlin"}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	runs, err := NextRuns(spec, time.Date(2026, 3, 1, 0, 0, 0, 0, berlin), 4)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{
		time.Date(2026, 3, 2, 3, 0, 0, 0, berlin),
		time.Date(2026, 3, 16, 3, 0, 0, 0, berlin),
		time.Date(2026, 3, 30, 3, 0, 0, 0, berlin), // after the DST change
		time.Date(2026, 4, 13, 3, 0, 0, 0, berlin),
	}
	for i := range want {
		if !runs[i].Equal(want[i]) {
			t.Fatalf("run %d = %s, want %s", i, runs[i], want[i])
		}
	}
	// A missed run (server down on 03-16 and 03-30) keeps the rhythm.
	got, _ := NextRun(spec, time.Date(2026, 4, 1, 0, 0, 0, 0, berlin))
	if !got.Equal(want[3]) {
		t.Fatalf("after missed runs = %s, want %s", got, want[3])
	}
}

func TestNextRunEveryThreeMonthsClamped(t *testing.T) {
	spec := Timing{Kind: KindCalendar, Frequency: FreqMonthly, Every: 3, Anchor: "2026-11-30", Day: 31, Time: "04:00", Timezone: "UTC"}
	runs, err := NextRuns(spec, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{
		time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC),
		time.Date(2027, 2, 28, 4, 0, 0, 0, time.UTC),
		time.Date(2027, 5, 31, 4, 0, 0, 0, time.UTC),
	}
	for i := range want {
		if !runs[i].Equal(want[i]) {
			t.Fatalf("run %d = %s, want %s", i, runs[i], want[i])
		}
	}
}

func TestNextRunNeverBeforeFutureAnchor(t *testing.T) {
	spec := Timing{Kind: KindCalendar, Frequency: FreqDaily, Every: 3, Anchor: "2027-01-10", Time: "05:00", Timezone: "UTC"}
	got, err := NextRun(spec, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2027, 1, 10, 5, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
	// Weekly anchor in the middle of a week: the anchor week's weekday before
	// the anchor date does not count.
	weekly := Timing{Kind: KindCalendar, Frequency: FreqWeekly, Every: 2, Anchor: "2027-01-13", Weekday: 1, Time: "05:00", Timezone: "UTC"}
	got, _ = NextRun(weekly, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	// Week of 2027-01-11 (Monday 11th < anchor 13th) is skipped; k=1 is
	// two weeks later: 2027-01-25.
	if want := time.Date(2027, 1, 25, 5, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("weekly got %s, want %s", got, want)
	}
}

func TestTimingNormalizeDefaults(t *testing.T) {
	now := time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC)
	n := Timing{Kind: KindCalendar, Frequency: FreqDaily, Every: 2, Time: "03:00", Weekday: 4, IntervalSeconds: 5}.Normalize("Pacific/Auckland", now)
	if n.Timezone != "Pacific/Auckland" || n.Every != 2 || n.Weekday != 0 || n.IntervalSeconds != 0 {
		t.Fatalf("normalize = %+v", n)
	}
	// 23:30 UTC is already the next day in Auckland.
	if n.Anchor != "2026-12-09" {
		t.Fatalf("anchor = %q, want the day in the schedule's zone", n.Anchor)
	}
	if err := n.Validate(); err != nil {
		t.Fatal(err)
	}
	one := Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00"}.Normalize("", now)
	if one.Every != 1 || one.Anchor != "" || one.Timezone != "UTC" {
		t.Fatalf("normalize every=1 = %+v", one)
	}
}

func TestTimingValidateErrors(t *testing.T) {
	bad := []Timing{
		{Kind: "cron"},
		{Kind: KindInterval, IntervalSeconds: 59},
		{Kind: KindCalendar, Frequency: FreqWeekly, Time: "03:00", Timezone: "UTC", Every: 1},
		{Kind: KindCalendar, Frequency: FreqMonthly, Day: 32, Time: "03:00", Timezone: "UTC", Every: 1},
		{Kind: KindCalendar, Frequency: FreqDaily, Time: "25:00", Timezone: "UTC", Every: 1},
		{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00", Timezone: "Mars/Base", Every: 1},
		{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00", Timezone: "UTC", Every: 2},
		{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00", Timezone: "UTC", Every: 100, Anchor: "2026-01-01"},
		{Kind: KindOnce},
		{Kind: KindEvent},
	}
	for _, b := range bad {
		if err := b.Validate(); !errors.Is(err, ErrInvalidTiming) {
			t.Errorf("Validate(%+v) = %v, want ErrInvalidTiming", b, err)
		}
	}
}
