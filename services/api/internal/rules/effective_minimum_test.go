package rules

import "testing"

func TestEffectiveMinimumTemperature(t *testing.T) {
	frost := decisionRule(`[{"field":"effective_min_temp_c","op":"lte","value":0}]`)
	missing := decisionRule(`[{"field":"effective_min_temp_c","op":"is_null"}]`)
	for _, tc := range []struct {
		name                string
		weather, device     any
		blocked             bool
		wantFrost, wantNull string
	}{
		{"weather wins", 1, -3, false, "no_match", "no_match"},
		{"zero weather", 0, 3, false, "matched", "no_match"},
		{"device fallback", nil, -1, false, "matched", "no_match"},
		{"known null", nil, nil, false, "no_match", "matched"},
		{"blocked weather, zero device", 9, 0, true, "matched", "no_match"},
		{"stale cold weather", -5, 2, true, "no_match", "no_match"},
		{"blocked without device", -5, nil, true, "skipped", "skipped"},
		{"invalid device", nil, "bad", true, "skipped", "skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := map[string]any{"weather_temp_min_c": tc.weather, "min_temperature_c": tc.device}
			if tc.blocked {
				input["rule_unavailable_sources"] = []string{"weather"}
			}
			if got := Decide(frost, input, false); got.Status != tc.wantFrost {
				t.Errorf("frost: %+v, want %s", got, tc.wantFrost)
			}
			if got := Decide(missing, input, false); got.Status != tc.wantNull {
				t.Errorf("null: %+v, want %s", got, tc.wantNull)
			}
		})
	}
	for _, field := range []string{"moving_ratio", "elevation_gain_per_km"} {
		rule := decisionRule(`[{"field":"` + field + `","op":"is_null"}]`)
		data := map[string]any{field: nil, "rule_unavailable_sources": []string{"totals"}}
		if d := Decide(rule, data, false); d.Status != "skipped" {
			t.Errorf("%s matched with blocked totals: %+v", field, d)
		}
	}
}
