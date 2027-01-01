package tools

import (
	"testing"
	"time"
)

func TestFormatDuration(t *testing.T) {
	tests := []struct {
		seconds any
		want    string
	}{
		{nil, "0min"},
		{0, "0min"},
		{59, "0min"},
		{600, "10min"},
		{3661, "1h01min"},
		{7380.0, "2h03min"},
	}
	for _, tt := range tests {
		if got := formatDuration(tt.seconds); got != tt.want {
			t.Fatalf("formatDuration(%v) = %q, want %q", tt.seconds, got, tt.want)
		}
	}
}

func TestFormatActivityCompactRunning(t *testing.T) {
	row := map[string]any{
		"id":               "activity-1",
		"local_day":        time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC),
		"title":            "Trailrunde",
		"sport_type":       "running",
		"sub_type":         "trail",
		"is_virtual":       true,
		"distance_m":       12420.0,
		"elapsed_time_s":   3720,
		"avg_speed_ms":     3.333333333,
		"avg_heart_rate":   144,
		"elevation_gain_m": 456.4,
		"start_city":       "Freiburg",
	}

	got := formatRecording(row)
	if got["date"] != "2026-05-10" || got["local_date"] != nil || got["sport"] != "running/trail (virtual)" {
		t.Fatalf("unexpected date/sport: %#v", got)
	}
	if got["km"] != 12.4 || got["duration"] != "1h02min" || got["duration_s"] != 3720 || got["pace"] != "5:00 min/km" || got["pace_s_per_km"] != 300 {
		t.Fatalf("unexpected compact metrics: %#v", got)
	}
	if got["speed_kmh"] != nil {
		t.Fatalf("running activity must not include speed: %#v", got)
	}
	if got["elevation_m"] != 456.0 || got["city"] != "Freiburg" {
		t.Fatalf("unexpected metadata: %#v", got)
	}
	if _, marked := got["excluded_from_stats"]; marked {
		t.Fatalf("a counted activity is marked as excluded: %#v", got)
	}
	row["excluded_from_stats"] = true
	if formatActivityCompact(row)["excluded_from_stats"] != true {
		t.Fatal("an excluded activity is not marked")
	}
}

func TestFormatActivityCompactSpeedSport(t *testing.T) {
	row := map[string]any{
		"id":             "activity-2",
		"title":          "Rad",
		"sport_type":     "cycling",
		"distance_m":     30000,
		"elapsed_time_s": int64(3600),
		"avg_speed_ms":   8.3333333,
		"is_electric":    true,
		"is_indoor":      true,
		"avg_heart_rate": nil,
	}

	got := formatActivityCompact(row)
	if got["sport"] != "cycling (electric, indoor)" {
		t.Fatalf("unexpected sport label: %#v", got)
	}
	if got["km"] != 30.0 || got["duration"] != "1h00min" || got["duration_s"] != int64(3600) || got["speed_kmh"] != 30.0 {
		t.Fatalf("unexpected compact metrics: %#v", got)
	}
	if got["pace"] != nil || got["pace_s_per_km"] != nil {
		t.Fatalf("unexpected date/pace: %#v", got)
	}
}

// An unknown time is left out, a known zero and a pace just below a full
// minute are not changed.
func TestFormatTimes(t *testing.T) {
	if got := formatActivityCompact(map[string]any{"sport_type": "running", "elapsed_time_s": nil, "avg_speed_ms": 1000 / 299.7}); got["duration"] != nil || got["duration_s"] != nil || got["pace"] != "5:00 min/km" {
		t.Errorf("unknown time: %v", got)
	}
	if got := formatActivityCompact(map[string]any{"elapsed_time_s": int32(0)}); got["duration"] != "0min" || got["duration_s"] != int32(0) {
		t.Errorf("no time: %v", got)
	}
}
