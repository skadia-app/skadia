package rules

import (
	"testing"
	"time"
)

func TestLocalActivityTime(t *testing.T) {
	start := time.Date(2025, time.March, 30, 0, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		zone  *string
		start time.Time
		want  string
	}{
		{new("Europe/Berlin"), start, "03-30 01:30"},
		{new("Europe/Berlin"), start.Add(time.Hour), "03-30 03:30"},
		{new("+05:45"), start, "03-30 06:15"},
		{new("UTC-01:30"), start, "03-29 23:00"},
		{new("-00:45"), start, "03-29 23:45"},
		{new("UTC+14:00"), start, "03-30 14:30"},
		{new("-14:00"), start, "03-29 10:30"},
		{new("-14:01"), start, "03-30 00:30"},
		{new("+01:60"), start, "03-30 00:30"},
		{new("UTC+3"), start, "03-30 00:30"},
		{new("Invalid/Zone"), start, "03-30 00:30"},
		{new(""), start, "03-30 00:30"},
		{nil, start.In(time.FixedZone("other", 3600)), "03-30 00:30"},
	} {
		got := LocalActivityTime(tc.start, tc.zone)
		if !got.Equal(tc.start) || got.Format("01-02 15:04") != tc.want {
			t.Errorf("local time %v, want %s", got, tc.want)
		}
	}
}

func TestRuleSeasonUsesStartHemisphere(t *testing.T) {
	r := decisionRule(`[{"field":"season","op":"eq","value":"summer"}]`)
	for _, tc := range []struct {
		month int
		lat   any
		want  string
	}{
		{1, -12, "matched"}, {1, 12, "no_match"}, {6, -12, "no_match"},
		{6, nil, "matched"}, {6, 0, "matched"}, {0, -12, "skipped"},
	} {
		d := Decide(r, map[string]any{"month": tc.month, "start_lat": tc.lat}, false)
		if d.Status != tc.want {
			t.Errorf("month %d lat %v: got %s want %s", tc.month, tc.lat, d.Status, tc.want)
		}
	}
}
