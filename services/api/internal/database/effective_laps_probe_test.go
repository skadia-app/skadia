package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestLapUncoveredRows(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	rg := func(a, b int) valuecheck.TimeRange { return valuecheck.TimeRange{Start: at(a), End: at(b)} }
	// Rows at 0..10 s, two rows in second 5.
	times := []time.Time{at(0), at(1), at(2), at(3), at(4), at(5), at(5), at(6), at(7), at(8), at(9), at(10)}
	for _, c := range []struct {
		name   string
		ranges []valuecheck.TimeRange
		want   int
	}{
		{"tiles", []valuecheck.TimeRange{rg(0, 5), rg(5, 10)}, 0},
		{"tiles unsorted, starts before and ends after the window", []valuecheck.TimeRange{rg(6, 12), rg(-3, 6)}, 0},
		{"late first lap", []valuecheck.TimeRange{rg(2, 10)}, 3},
		{"gap", []valuecheck.TimeRange{rg(0, 4), rg(6, 10)}, 3},
		{"overlap", []valuecheck.TimeRange{rg(0, 7), rg(5, 10)}, 2},
		{"early last end", []valuecheck.TimeRange{rg(0, 8)}, 2},
		{"inverted range ignored", []valuecheck.TimeRange{rg(0, 10), rg(9, 3)}, 0},
		{"no range", nil, len(times)},
	} {
		if got := lapUncoveredRows(times, c.ranges); got != c.want {
			t.Errorf("%s: %d uncovered, want %d", c.name, got, c.want)
		}
	}
	if got := lapUncoveredRows(nil, []valuecheck.TimeRange{rg(0, 1)}); got != 0 {
		t.Errorf("no rows: %d uncovered, want 0", got)
	}
}
