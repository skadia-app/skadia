package tools

import (
	"encoding/json"
	"testing"
	"time"
)

func TestStoredWeatherListLimitIsInteger(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"1", 1},
		{"20", 20},
		{"2e0", 2},
		{"2.0", 2},
		{"1.5", 0},
		{"1.00000000000000001", 0},
		{"0", 0},
		{"21", 0},
	} {
		t.Run(tc.value, func(t *testing.T) {
			raw := json.RawMessage(`{"activity_id":"11111111-1111-4111-8111-111111111111","limit":` + tc.value + `}`)
			req, err := parseWeatherRequest(raw)
			if tc.want == 0 {
				if err == nil || err.Error() != "limit must be between 1 and 20" {
					t.Fatalf("expected the limit error, got limit=%d, error=%v", req.Limit, err)
				}
			} else if err != nil || req.Limit != tc.want {
				t.Fatalf("want limit=%d, got limit=%d, error=%v", tc.want, req.Limit, err)
			}
		})
	}
}

func TestStoredWeatherUnavailableMessage(t *testing.T) {
	if got := weatherHints["no_usable_stored_weather"].message; got != "The activity has stored weather, but no usable observation within the activity's time range." {
		t.Fatalf("unexpected message: %q", got)
	}
}

func TestTargetedStoredWeatherKeepsFirstMinimum(t *testing.T) {
	target := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	row := func(label string, offset time.Duration, distance any) map[string]any {
		return map[string]any{"label": label, "recorded_at": target.Add(offset), "temp_c": 10.0, "distance_from_point_m": distance}
	}
	rows := []map[string]any{
		row("farther in time", 2*time.Second, 0.0),
		row("unknown distance", time.Second, nil),
		row("farther at equal time", -time.Second, 20.0),
		row("first minimum", time.Second, 10.0),
		row("equal minimum", -time.Second, 10.0),
	}
	within := func(time.Time) bool { return true }
	req := weatherRequest{Kind: weatherKindActivity}
	w := activityWeather{Target: target}
	w.assign(rows, within, req)
	if w.Stored != len(rows) || w.Total != 1 || len(w.Rows) != 1 || w.Rows[0]["label"] != "first minimum" {
		t.Fatalf("expected the first equally close minimum, got total=%d rows=%v", w.Total, w.Rows)
	}
	w.assign(nil, within, req)
	if w.Total != 0 || len(w.Rows) != 0 {
		t.Fatalf("expected an empty result, got total=%d rows=%v", w.Total, w.Rows)
	}
}
