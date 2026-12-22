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
