package calendar

import (
	"maps"
	"math"
	"testing"
	"time"
)

func TestTurnRanges(t *testing.T) {
	instant := time.Date(2026, 12, 27, 23, 30, 0, 0, time.UTC)
	today := AccountDay(instant, "Europe/Berlin")
	if AccountDay(instant, "Unknown/Zone") != Day(instant) || AccountDay(instant, "") != Day(instant) {
		t.Fatal("missing or unknown zone must use UTC")
	}
	want := map[string]Range{
		"30d": {"2026-11-29", "2026-12-28"}, "90d": {"2026-09-30", "2026-12-28"},
		"6m": {"2026-06-29", "2026-12-28"}, "1y": {"2025-12-29", "2026-12-28"},
		"thisYear": {"2026-01-01", "2026-12-28"}, "ly": {"2025-01-01", "2025-12-31"},
		"yesterday": {"2026-12-27", "2026-12-27"}, "thisWeek": {"2026-12-28", "2026-12-28"},
		"lastWeek": {"2026-12-21", "2026-12-27"}, "thisMonth": {"2026-12-01", "2026-12-28"},
		"lastMonth": {"2026-11-01", "2026-11-30"},
	}
	if got := TurnRanges(today); !maps.Equal(got, want) {
		t.Errorf("turn dates: %v", got)
	}
	for _, tc := range []struct{ day, key, from string }{
		{"2026-02-28", "6m", "2025-09-01"}, {"2026-08-31", "6m", "2026-03-01"},
		{"2024-02-29", "1y", "2023-03-01"}, {"2025-02-28", "1y", "2024-03-01"},
		{"2024-03-01", "30d", "2024-02-01"}, {"2026-01-01", "thisWeek", "2025-12-29"},
	} {
		d, _ := time.Parse(time.DateOnly, tc.day)
		if r := TurnRanges(d)[tc.key]; r != (Range{tc.from, tc.day}) {
			t.Errorf("%v: %v", tc, r)
		}
	}
}

func TestLastDaysAndBounds(t *testing.T) {
	leap := time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)
	r, err := LastDays(leap, 365)
	if err != nil || r.From != "2023-03-02" {
		t.Fatalf("365 days: %v %v", r, err)
	}
	for _, n := range []int{-1, 0, 2, math.MaxInt} {
		if _, err := LastDays(time.Time{}, n); err == nil {
			t.Errorf("accepted %d days at year one", n)
		}
	}
	earliest, err := LastDays(time.Time{}, 1)
	if err != nil || earliest != (Range{"0001-01-01", "0001-01-01"}) || !earliest.Intersect(r).Empty() {
		t.Fatalf("year one: %v %v", earliest, err)
	}
	for _, raw := range []string{"0000-01-01", "2026-02-29", "2026-2-01", "2026-01-01T00:00:00Z"} {
		if _, err := Parse(raw, ""); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	if span, err := Parse(" ", " 9999-12-31 "); err != nil || span != (Range{To: "9999-12-31"}) {
		t.Fatalf("open bound: %v %v", span, err)
	}
}
