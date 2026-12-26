package workshop

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

func TestCivilRange(t *testing.T) {
	for _, tt := range []struct {
		zone, first, last, start string
		hours, days              int
	}{
		{"Europe/Berlin", "2026-03-29", "2026-03-29", "2026-03-28T23:00:00Z", 23, 1},
		{"Europe/Berlin", "2026-10-24", "2026-10-25", "2026-10-23T22:00:00Z", 49, 2},
		{"Europe/Berlin", "2027-01-01", "2027-01-01", "2026-12-31T23:00:00Z", 24, 1},
		{"UTC", "2024-02-28", "2024-03-01", "2024-02-28T00:00:00Z", 72, 3},
		{"America/Sao_Paulo", "2018-11-04", "2018-11-04", "2018-11-04T03:00:00Z", 23, 1},
		// The date line moved past 30 December 2011.
		{"Pacific/Apia", "2011-12-30", "2011-12-30", "2011-12-30T10:00:00Z", 0, 0},
		{"Pacific/Fakaofo", "2011-12-30", "2011-12-30", "2011-12-30T11:00:00Z", 0, 0},
		{"Pacific/Apia", "2011-12-29", "2011-12-31", "2011-12-29T10:00:00Z", 48, 3},
	} {
		t.Run(tt.zone+tt.first, func(t *testing.T) {
			loc, err := time.LoadLocation(tt.zone)
			if err != nil {
				t.Fatal(err)
			}
			start, end, err := timezone.CivilRange(tt.first, tt.last, loc)
			if err != nil {
				t.Fatal(err)
			}
			if start.UTC().Format(time.RFC3339) != tt.start || end.Sub(start) != time.Duration(tt.hours)*time.Hour || CalendarDays(start, end, loc) != tt.days {
				t.Fatalf("range %s – %s, days %d", start, end, CalendarDays(start, end, loc))
			}
		})
	}
	for _, pair := range [][2]string{{"2026-02-29", "2026-03-01"}, {"2026-03-01", "2026-02-28"}, {"2026-01-01", ""}, {"", "2026-01-01"}} {
		if _, _, err := timezone.CivilRange(pair[0], pair[1], time.UTC); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}

func TestWindow(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 5, 1, hour, 0, 0, 0, time.UTC) }
	first, next := Window{at(8), at(10)}, Window{Start: at(10)}
	if first.Contains(at(10)) || !next.Contains(at(10)) || !first.Contains(at(8)) || first.Contains(at(7)) {
		t.Fatal("the start belongs to a period, its end to the next one")
	}
	if first.Overlaps(next) || next.Overlaps(first) || !first.Overlaps(Window{End: at(9)}) || !(Window{}).Overlaps(next) {
		t.Fatal("adjoining periods do not overlap, open bounds do")
	}
	if empty := (Window{at(9), at(9)}); empty.Contains(at(9)) || empty.Overlaps(first) || empty.Overlaps(Window{}) {
		t.Fatal("an empty period holds nothing")
	}
	if got := first.Clip(next); got != (Window{at(10), at(10)}) {
		t.Fatalf("clipped behind its end: %+v", got)
	}
	if got := (Window{at(9), at(11)}).Clip(Window{at(8), at(10)}); got != (Window{at(9), at(10)}) {
		t.Fatalf("clipped: %+v", got)
	}
	if got := (Window{}).Clip(next); got != next {
		t.Fatalf("an open window changed the period: %+v", got)
	}
}
