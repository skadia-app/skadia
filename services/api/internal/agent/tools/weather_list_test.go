package tools

import (
	"encoding/json"
	"testing"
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
