package agent

import "testing"

func TestCompactStoredWeatherKeepsFirstRowAndKnownZero(t *testing.T) {
	data := map[string]any{
		"status": "ok", "total": 2,
		"weather": []any{
			map[string]any{"source": "stored", "record_time": "2026-05-20T12:00:00Z", "temp_c": 0, "precipitation_mm": 2},
			map[string]any{"source": "stored", "record_time": "2026-05-20T13:00:00Z", "temp_c": 3, "precipitation_mm": 4},
		},
	}
	original := marshalReplay(data)
	var fitted map[string]any
	if !fitWeather(data, func(candidate any) bool {
		page := candidate.(map[string]any)
		rows, _ := page["weather"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["precipitation_mm"] != nil {
			return false
		}
		fitted = page
		return true
	}) {
		t.Fatal("expected the first compact row to fit")
	}
	row := fitted["weather"].([]any)[0].(map[string]any)
	if fitted["count"] != 1 || fitted["total"] != 2 || row["source"] != "stored" || row["record_time"] != "2026-05-20T12:00:00Z" || row["temp_c"] != 0 {
		t.Fatalf("unexpected compact result: %v", fitted)
	}
	if marshalReplay(data) != original {
		t.Fatal("compaction changed the original result")
	}
}
