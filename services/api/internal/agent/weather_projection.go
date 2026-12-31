package agent

import "maps"

const weatherTool = "query_weather_at_point_time"

// A weather value means nothing without its source, the time it belongs to and
// its distance from the requested time. Rows that lack them are dropped, also
// from results stored before rows carried them.
func (p *toolProjection) describeWeather(data map[string]any) {
	stored, ok := data["weather"].([]any)
	if !ok {
		return
	}
	rows := make([]any, 0, len(stored))
	for _, item := range stored {
		if row, ok := item.(map[string]any); ok && placedWeatherRow(row, data["target_time"] != nil) {
			rows = append(rows, row)
		}
	}
	data["weather"], data["count"] = rows, len(rows)
	if total := max(resultCount(data["total"]), len(stored)); total > 0 {
		data["total"] = total
		p.DetailsLimited = p.DetailsLimited || total > len(rows)
	}
}

func placedWeatherRow(row map[string]any, targeted bool) bool {
	return row["source"] != nil && (row["record_time"] != nil || row["model_hour"] != nil) && (!targeted || row["seconds_from_target"] != nil)
}

// describePastWeather prepares a result for a later turn. What was "now" then
// is a past time, and the next steps and limits of that call are over.
func (p *toolProjection) describePastWeather(data map[string]any) {
	p.describeWeather(data)
	for _, key := range weatherNotes {
		delete(data, key)
	}
	data["past_result"] = true
}

// weatherNotes are the texts and limits around the values.
var weatherNotes = []string{"user_message", "missing", "needs", "next_action", "rate_limit", "tool_rate_limit"}

// weatherMeasurements are kept in this order when space is limited.
var weatherMeasurements = []string{
	"temp_c", "precipitation_mm", "wind_speed_ms", "condition", "wind_gusts_ms", "humidity", "apparent_temp_c", "uv_index", "freezing_level_m",
}

// weatherValuesOmitted reports whether values were found but none is visible.
func weatherValuesOmitted(data map[string]any) bool {
	rows, _ := data["weather"].([]any)
	return len(rows) == 0 && resultCount(data["total"]) > 0
}

// fitWeather drops texts first, then further measurements, then rows. When not
// even one value fits with its source and times, only the status is left.
func fitWeather(data map[string]any, try func(any) bool) bool {
	rows, _ := data["weather"].([]any)
	page := func(base map[string]any, rows []any) map[string]any {
		out := maps.Clone(base)
		out["weather"], out["count"] = rows, len(rows)
		return out
	}
	short := maps.Clone(data)
	for _, key := range weatherNotes {
		delete(short, key)
	}
	status := pickFields(data, "status", "detail_status", "total", "past_result")
	status["count"] = 0
	if len(rows) == 0 {
		if hint := maps.Clone(status); data["next_action"] != nil {
			hint["next_action"] = data["next_action"]
			if try(hint) {
				return true
			}
		}
		return try(short) || try(status) || try(pickFields(data, "status"))
	}
	base := pickFields(data, "status", "query_kind", "target_time", "activity_end", "undated_count", "total", "past_result")
	if point, ok := data["track_point"].(map[string]any); ok {
		base["track_point"] = pickFields(point, "status", "time", "seconds_from_target")
	}
	compact := func(measurements int) []any {
		out := make([]any, len(rows))
		for i, item := range rows {
			out[i] = compactWeatherRow(item, measurements)
		}
		return out
	}
	if try(page(short, withoutWeatherTexts(rows))) {
		return true
	}
	for n := len(weatherMeasurements); n > 1; n-- {
		if try(page(base, compact(n))) {
			return true
		}
	}
	least := compact(1)
	if try(page(base, least)) {
		return true
	}
	fitRows := func() bool {
		return fitPrefix(len(least), 1, func(n int) bool { return try(page(base, least[:n])) })
	}
	if fitRows() {
		return true
	}
	// Each row carries its own source, time and distance.
	delete(base, "track_point")
	delete(base, "query_kind")
	return fitRows() || try(status)
}

func withoutWeatherTexts(rows []any) []any {
	out := make([]any, len(rows))
	for i, item := range rows {
		out[i] = item
		if row, ok := item.(map[string]any); ok {
			row = maps.Clone(row)
			for _, key := range []string{"activity_title", "label", "tags"} {
				delete(row, key)
			}
			out[i] = row
		}
	}
	return out
}

// compactWeatherRow keeps the first known measurements of a row. An unknown
// one is left out, a known zero stays.
func compactWeatherRow(item any, measurements int) any {
	row, ok := item.(map[string]any)
	if !ok {
		return item
	}
	out := pickFields(row, "source", "reading_type", "record_time", "model_hour", "seconds_from_target")
	for _, key := range weatherMeasurements {
		if measurements > 0 && row[key] != nil {
			out[key] = row[key]
			measurements--
		}
	}
	return out
}
