package workshop

import (
	"testing"
)

func TestDeriveZone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		recent  []string
		profile string
		zone    string
		source  string
	}{
		{"chosen profile zone", []string{"Europe/Berlin", "Europe/Berlin"}, "America/Chicago", "America/Chicago", ZoneFromProfile},
		{"most frequent", []string{"Europe/Vienna", "Europe/Berlin", "Europe/Berlin"}, "UTC", "Europe/Berlin", ZoneFromActivities},
		{"tie keeps newest", []string{"Asia/Tokyo", "Europe/Berlin", "Europe/Berlin", "Asia/Tokyo"}, "", "Asia/Tokyo", ZoneFromActivities},
		{"fixed offsets are no zones", []string{"+01:00", "+01:00", "Europe/Paris"}, "", "Europe/Paris", ZoneFromActivities},
		{"invalid entries ignored", []string{"", "Local", "Mars/Olympus", "+02:00"}, "Europe/Madrid", "Europe/Madrid", ZoneFromProfile},
		{"profile fallback", nil, "America/Denver", "America/Denver", ZoneFromProfile},
		{"profile default", nil, "UTC", "UTC", ZoneFromProfile},
		{"invalid profile", nil, "UTC+02:00", "UTC", ZoneDefault},
		{"local profile", nil, "Local", "UTC", ZoneDefault},
		{"empty", nil, "", "UTC", ZoneDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zone, source := DeriveZone(tc.recent, tc.profile)
			if zone != tc.zone || source != tc.source {
				t.Fatalf("DeriveZone(%q, %q) = %q, %q; want %q, %q", tc.recent, tc.profile, zone, source, tc.zone, tc.source)
			}
		})
	}
}
