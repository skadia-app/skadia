package timezone

import (
	"testing"
	"time"
)

func TestLoadRecorded(t *testing.T) {
	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	for name, want := range map[string]string{
		"Europe/Berlin": "13:00", "Asia/Calcutta": "17:30", "UTC": "12:00",
		"+05:30": "17:30", "UTC-03:00": "09:00", "+14:00": "02:00",
	} {
		loc, err := LoadRecorded(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got := at.In(loc).Format("15:04"); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	// PostgreSQL reads "Foo+3" as a zone of its own making.
	for _, name := range []string{"", "Local", "localtime", "posixrules", "Foo+3", "CEST", "Mars/Base", "+14:30", "+05:60"} {
		if loc, err := LoadRecorded(name); err == nil {
			t.Errorf("%q: accepted as %s", name, loc)
		}
	}
	if _, err := Load("+05:30"); err == nil {
		t.Error("Load accepts a fixed offset")
	}
}

func TestResolve(t *testing.T) {
	for stored, want := range map[string]string{
		"Asia/Tokyo": "Asia/Tokyo", "localtime": "UTC", "": "UTC", "Mars/Base": "UTC",
	} {
		if name, loc := Resolve(stored); name != want || loc.String() != want {
			t.Errorf("%q: %s, %s; want %s", stored, name, loc, want)
		}
	}
}

func TestDayStart(t *testing.T) {
	for name, tc := range map[string]struct {
		day, zone string
		wantUTC   string
	}{
		"first day":                     {"0001-01-01", "UTC", "0001-01-01T00:00:00Z"},
		"berlin summer":                 {"2026-10-15", "Europe/Berlin", "2026-10-14T22:00:00Z"},
		"berlin dst spring":             {"2026-03-29", "Europe/Berlin", "2026-03-28T23:00:00Z"},
		"berlin dst autumn":             {"2026-10-25", "Europe/Berlin", "2026-10-24T22:00:00Z"},
		"havana no midnight (00->01)":   {"2026-03-08", "America/Havana", "2026-03-08T05:00:00Z"},
		"santiago no midnight (00->01)": {"2026-09-06", "America/Santiago", "2026-09-06T04:00:00Z"},
		"havana two midnights (first)":  {"2026-11-01", "America/Havana", "2026-11-01T04:00:00Z"},
		"west of utc new york":          {"2026-10-15", "America/New_York", "2026-10-15T04:00:00Z"},
		"west of utc honolulu":          {"2026-10-15", "Pacific/Honolulu", "2026-10-15T10:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := DayStart(tc.day, tc.zone)
			if err != nil {
				t.Fatalf("DayStart(%q, %q): %v", tc.day, tc.zone, err)
			}
			want, err := time.Parse(time.RFC3339, tc.wantUTC)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				t.Errorf("DayStart(%q, %q) = %s (%s), want %s", tc.day, tc.zone, got.UTC().Format(time.RFC3339), got.Format(time.RFC3339), tc.wantUTC)
			}
		})
	}

	for name, tc := range map[string]struct{ day, zone string }{
		"feb 30":            {"2026-02-30", "Europe/Berlin"},
		"apr 31":            {"2026-04-31", "UTC"},
		"time part":         {"2026-10-15T00:00:00Z", "UTC"},
		"space time":        {"2026-10-15 00:00", "UTC"},
		"empty day":         {"", "UTC"},
		"unknown zone":      {"2026-10-15", "Mars/Base"},
		"local zone":        {"2026-10-15", "Local"},
		"fixed offset":      {"2026-10-15", "+02:00"},
		"empty zone":        {"2026-10-15", ""},
		"date line skipped": {"2011-12-30", "Pacific/Apia"},
	} {
		t.Run("reject "+name, func(t *testing.T) {
			if got, err := DayStart(tc.day, tc.zone); err == nil {
				t.Errorf("DayStart(%q, %q) = %s, want error", tc.day, tc.zone, got)
			}
		})
	}
}

func TestClockTimes(t *testing.T) {
	at := func(value string) time.Time {
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, tc := range []struct{ name, zone, clock, earlier, later string }{
		{"summer", "Europe/Berlin", "2026-07-01T12:00:00Z", "2026-07-01T12:00:00+02:00", "2026-07-01T12:00:00+02:00"},
		{"winter", "Europe/Berlin", "2026-12-01T12:00:00Z", "2026-12-01T12:00:00+01:00", "2026-12-01T12:00:00+01:00"},
		{"hour shown twice", "Europe/Berlin", "2026-10-25T02:30:00Z", "2026-10-25T02:30:00+02:00", "2026-10-25T02:30:00+01:00"},
		{"start of that hour", "Europe/Berlin", "2026-10-25T02:00:00Z", "2026-10-25T02:00:00+02:00", "2026-10-25T02:00:00+01:00"},
		{"before that hour", "Europe/Berlin", "2026-10-25T01:59:59Z", "2026-10-25T01:59:59+02:00", "2026-10-25T01:59:59+02:00"},
		{"after that hour", "Europe/Berlin", "2026-10-25T03:00:00Z", "2026-10-25T03:00:00+01:00", "2026-10-25T03:00:00+01:00"},
		{"west of UTC", "America/New_York", "2026-11-01T01:30:00Z", "2026-11-01T01:30:00-04:00", "2026-11-01T01:30:00-05:00"},
		{"half an hour", "Australia/Lord_Howe", "2026-04-05T01:45:00Z", "2026-04-05T01:45:00+11:00", "2026-04-05T01:45:00+10:30"},
		{"no changes", "UTC", "2026-10-25T02:30:00Z", "2026-10-25T02:30:00Z", "2026-10-25T02:30:00Z"},
		{"fixed offset", "+05:30", "2026-10-25T02:30:00Z", "2026-10-25T02:30:00+05:30", "2026-10-25T02:30:00+05:30"},
	} {
		loc, err := LoadRecorded(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		earlier, later := ClockTimes(at(tc.clock), loc)
		if !earlier.Equal(at(tc.earlier)) || !later.Equal(at(tc.later)) {
			t.Errorf("%s: %s and %s, want %s and %s", tc.name, earlier, later, tc.earlier, tc.later)
		}
	}
}
