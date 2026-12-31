package agent

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"
)

func sampleExternalWeather() map[string]any {
	out := sampleWeather(1, true)
	row := out["weather"].([]any)[0].(map[string]any)
	delete(row, "record_time")
	row["source"], row["model_hour"] = "external_estimate", "2031-02-01T14:00:00Z"
	return out
}

func sampleWeather(rows int, targeted bool) map[string]any {
	weather := make([]any, rows)
	for i := range weather {
		weather[i] = map[string]any{
			"source": "stored_activity_weather", "record_time": "2031-02-01T14:00:00Z", "reading_type": "start", "activity_title": strings.Repeat("Synthetic ride ", 9),
			"label": "Start", "temp_c": 0, "precipitation_mm": 0, "wind_speed_ms": nil, "condition": "klar", "humidity": 60, "tags": []any{"sonnig"},
		}
	}
	out := map[string]any{
		"status": "ok", "detail_status": "ok", "query_kind": "stored_activity_weather", "mode": "stored_only", "weather": weather, "count": rows, "total": rows,
		"rate_limit": map[string]any{"status": "not_consumed"}, "user_message": "Weather data was found.", "next_action": "answer_with_weather_result",
	}
	if targeted {
		out["query_kind"], out["target_time"] = "activity_point_time", "2031-02-01T14:20:00Z"
		out["track_point"] = map[string]any{"status": "matched", "time": "2031-02-01T14:19:50Z", "seconds_from_target": 10, "lat": 12.3, "lng": 65.4}
		for _, row := range weather {
			row.(map[string]any)["seconds_from_target"] = 1200
		}
	}
	return out
}

// Every visible value keeps its source, its time and its distance from the
// requested time, the count is the visible one, and what is gone stays gone.
func TestWeatherProjectionBudgets(t *testing.T) {
	for _, rows := range []int{1, 20} {
		for _, targeted := range []bool{true, false} {
			p := newProjection(weatherTool, marshalReplay(sampleWeather(rows, targeted)), ResultStatus{Outcome: OutcomeSucceeded})
			before := rows
			for _, budget := range []int{10000, 1500, 500, 400, 350, 200, 1000} {
				p = p.fitBudget(weatherTool, budget)
				raw := marshalReplay(p)
				data, _ := p.Data.(map[string]any)
				visible, _ := data["weather"].([]any)
				if utf8.RuneCountInString(raw) > budget || data["status"] != "ok" || resultCount(data["count"]) != len(visible) || len(visible) > before {
					t.Fatalf("%d of %d: %s", budget, rows, raw)
				}
				if resultCount(data["total"]) != rows || (len(visible) < rows && !p.DetailsLimited) {
					t.Errorf("%d of %d: omission not marked: %s", budget, rows, raw)
				}
				before = len(visible)
				for _, item := range visible {
					row := item.(map[string]any)
					if row["source"] == nil || row["record_time"] == nil || resultCount(row["temp_c"]) != 0 || row["temp_c"] == nil || (targeted && row["seconds_from_target"] == nil) {
						t.Errorf("%d: %v", budget, row)
					}
				}
				if targeted && len(visible) > 0 && data["target_time"] == nil {
					t.Errorf("%d: values without the requested time: %s", budget, raw)
				}
				if (budget == 500 || budget == 400) && (len(visible) == 0 || strings.Contains(raw, "Synthetic")) {
					t.Errorf("texts go before values: %s", raw)
				}
				if msg := (conversationMessage{tool: weatherTool, projection: &p}); msg.usable() != (len(visible) > 0) {
					t.Errorf("%d: usable = %t with %d values", budget, msg.usable(), len(visible))
				}
			}
		}
	}
	external := newProjection(weatherTool, marshalReplay(sampleExternalWeather()), ResultStatus{Outcome: OutcomeSucceeded}).fitBudget(weatherTool, 400)
	if visible := external.Data.(map[string]any)["weather"].([]any); len(visible) != 1 || visible[0].(map[string]any)["model_hour"] == nil {
		t.Errorf("a model value lost its hour: %v", external.Data)
	}
	missing := map[string]any{"status": "not_found", "detail_status": "no_stored_weather", "weather": []any{}, "count": 0, "next_action": "report", "user_message": strings.Repeat("x", 300)}
	p := newProjection(weatherTool, marshalReplay(missing), ResultStatus{Outcome: OutcomeSucceeded}).fitBudget(weatherTool, 250)
	if data := p.Data.(map[string]any); data["detail_status"] != "no_stored_weather" || !(conversationMessage{tool: weatherTool, projection: &p}).usable() {
		t.Errorf("not found = %v", data)
	}
}

func TestPastWeatherIsNoLongerNow(t *testing.T) {
	data := sampleWeather(1, true)
	data["query_kind"] = "current_place"
	old := maps.Clone(sampleWeather(2, false))
	old["weather"] = []any{map[string]any{"temp_c": 9, "recorded_at": "2031-02-01T14:20:00Z"}, map[string]any{"temp_c": 8}}
	for _, tc := range []struct {
		data    map[string]any
		visible int
	}{{data, 1}, {old, 0}} {
		stored := marshalReplay(toolProjection{Outcome: OutcomeSucceeded, Source: SourceLive, Data: tc.data})
		p := historicalProjection(HistoryToolCall{Tool: weatherTool, Result: stored, Structured: true})
		var got struct {
			Source string
			Data   map[string]any
		}
		if err := json.Unmarshal([]byte(marshalReplay(p)), &got); err != nil {
			t.Fatal(err)
		}
		rows, _ := got.Data["weather"].([]any)
		if got.Source != SourceReplay || got.Data["past_result"] != true || got.Data["next_action"] != nil || got.Data["rate_limit"] != nil ||
			len(rows) != tc.visible || got.Data["count"] != float64(tc.visible) {
			t.Errorf("replay = %v", got)
		}
		if tc.visible == 0 && !p.DetailsLimited {
			t.Error("values without a time vanished without a mark")
		}
	}
}
