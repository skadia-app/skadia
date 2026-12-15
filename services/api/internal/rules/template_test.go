package rules

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTemplateReferenceCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/template_v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Template, Want string
		Input                map[string]any
		Options              TemplateOptions
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			if raw, ok := tc.Input["started_at"].(string); ok {
				start, err := time.Parse(time.RFC3339, raw)
				if err != nil {
					t.Fatal(err)
				}
				tc.Input["started_at"] = start
			}
			if got := RenderTemplate(tc.Template, tc.Input, tc.Options); got != tc.Want {
				t.Errorf("got %q, want %q", got, tc.Want)
			}
		})
	}
}

func TestTemplateSourceAvailability(t *testing.T) {
	input := map[string]any{
		"title": "Ride", "gear_name": "Road", "distance_m": 5000, "avg_temperature_c": -1,
		"weather_temp_c": 2, "weather_condition": "klar", "highest_summit": "Peak", "start_city": "Bay",
		"tss": nil, "computed_tss": 34, "trimp": 2, "net_distance_m": 4, "avg_heart_rate": 130,
		"device_serial_number": "hidden", "rule_weather_tags": []string{"rain"}, "avg_power_w": []int{999},
	}
	const tmpl = "{title} {gear_name} {avg_heart_rate} {avg_temp} {distance_km} {weather_condition} {city} {highest_summit} {tss} {trimp} {net_distance_m}"
	for _, tc := range []struct {
		trigger string
		blocked []string
		want    string
	}{
		{importTrigger, nil, "Ride Road 130 -1,0 °C 5 km"},
		{enrichmentTrigger, nil, "Ride Road 130 2,0 °C 5 km Klar Bay Peak 34 2 4"},
		{manualTrigger, []string{"geo", "weather", "summits", "load"}, "Ride Road 130 -1,0 °C 5 km 4"},
		{manualTrigger, []string{"totals"}, "Ride Road 130 2,0 °C Klar Bay Peak"},
		{manualTrigger, []string{"base"}, ""},
		{manualTrigger, []string{"invalid"}, ""},
		{gearTrigger, nil, ""},
		{"unknown", nil, ""},
	} {
		delete(input, "rule_unavailable_sources")
		if tc.blocked != nil {
			input["rule_unavailable_sources"] = tc.blocked
		}
		ctx := BuildTemplateContext(tc.trigger, input)
		if got := RenderTemplate(tmpl, ctx, TemplateOptions{}); got != tc.want {
			t.Errorf("%s blocked %v: got %q, want %q", tc.trigger, tc.blocked, got, tc.want)
		}
		for _, k := range []string{"device_serial_number", "rule_weather_tags", "avg_power_w", "computed_tss", "rule_unavailable_sources"} {
			if _, found := ctx[k]; found {
				t.Errorf("unexpected context key %s", k)
			}
		}
	}
	input["rule_pending_import"] = true
	if ctx := BuildTemplateContext(manualTrigger, input); len(ctx) != 0 {
		t.Errorf("pending import produced %v", ctx)
	}
}

func TestTemplateLimits(t *testing.T) {
	for _, multiline := range []bool{false, true} {
		limit := 255
		if multiline {
			limit = 4000
		}
		in := strings.Repeat("🚴", limit+1)
		want := strings.Repeat("🚴", limit)
		if got := RenderTemplate("{title}", map[string]any{"title": in}, TemplateOptions{Multiline: multiline}); got != want {
			t.Errorf("multiline=%t: got %d runes, want %d", multiline, len([]rune(got)), limit)
		}
	}
}

func TestTemplateWeatherLabels(t *testing.T) {
	for lang, idx := range templateLanguageIndex {
		raw, err := os.ReadFile("../../../../frontend/src/i18n/locales/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var labels struct {
			RuleEditor struct {
				OptionLabels struct{ Weather map[string]string }
			}
		}
		if err := json.Unmarshal(raw, &labels); err != nil {
			t.Fatal(err)
		}
		for _, key := range fieldIndex["weather_condition"].Options {
			if got := templateWeather[key][idx]; got == "" || got != labels.RuleEditor.OptionLabels.Weather[key] {
				t.Errorf("%s: wrong translation of %q: %q", lang, key, got)
			}
		}
	}
}

func TestTemplateProjectionKeepsLocalDate(t *testing.T) {
	input := map[string]any{
		"started_at": time.Date(2026, 3, 15, 20, 0, 0, 0, time.UTC),
		"timezone":   "+05:45",
	}
	ctx := BuildTemplateContext(importTrigger, input)
	got := RenderTemplate("{weekday} {timezone} {started_at}", ctx, TemplateOptions{Locale: "en"})
	if got != "Monday" {
		t.Errorf("local weekday: got %q", got)
	}
}

func TestTemplatePreviewScalarParity(t *testing.T) {
	raw, err := os.ReadFile("../../../../frontend/src/components/rule-editor/templateScalars.json")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, templateScalarsV2) {
		t.Fatal("templateScalars.json differs from the renderer allowlist")
	}
	for _, name := range names {
		if templateSourcesV2[name] == "" {
			t.Errorf("no template input source for %s", name)
		}
	}
}
