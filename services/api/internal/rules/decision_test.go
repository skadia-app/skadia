package rules

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const testTarget = "0a1b2c3d-0000-4000-8000-000000000001"
const testWrite = `[{"action":"set_indoor","params":{"value":true}}]`

func decisionRule(conditions string) model.AutomationRule {
	return model.AutomationRule{TriggerEvent: "on_enrichment_complete", Conditions: json.RawMessage(conditions), Actions: json.RawMessage(testWrite)}
}

func TestRuleDecisionPreflight(t *testing.T) {
	r := decisionRule(`[{"field":"gear_id","op":"neq","value":"` + testTarget + `"},{"field":"distance_m","op":"eq","value":0}]`)
	r.ConditionsLogic = " OR "
	r.ConditionGroups = json.RawMessage("[]")
	data := map[string]any{"gear_id": nil, "distance_m": 1}
	if d := Decide(r, data, false); d.Status != "matched" || len(d.Actions) != 1 || Apply(d.Actions)[0].Value != true {
		t.Fatalf("expected match on known NULL gear: %+v", d)
	}
	if d := LegacyDecision(r, data); d.Status != "no_match" {
		t.Fatalf("old groups behavior: %+v", d)
	}
	delete(data, "gear_id")
	data["distance_m"] = 0
	if d := Decide(r, data, false); d.Status != "skipped" {
		t.Fatalf("missing source in OR: %+v", d)
	}
	data["gear_id"] = testTarget
	if d := Decide(r, data, false); d.Status != "matched" {
		t.Fatalf("zero in OR: %+v", d)
	}
	data["rule_unavailable_sources"] = []string{"totals"}
	if d := Decide(r, data, false); d.Status != "skipped" {
		t.Fatalf("failed totals: %+v", d)
	}
	r.ConditionGroups = json.RawMessage("{}")
	if d := Decide(r, data, false); d.Status != "invalid" {
		t.Fatalf("bad fallback: %+v", d)
	}
}

func TestRuleBranches(t *testing.T) {
	r := decisionRule("")
	r.Actions = nil
	r.Branches = json.RawMessage(`[{"type":"if","condition_groups":[{"conditions":[{"field":"distance_m","op":"is_null","value":"legacy"}]}],"actions":` + testWrite + `},{"type":"else","actions":[{"action":"notify","params":{"template":"message"}}]}]`)
	if err := NormalizeRule(&r, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(r.Branches), "legacy") || string(r.Conditions) != "[]" || string(r.Actions) != "[]" || !strings.Contains(string(r.Branches), `"condition_groups":[]`) {
		t.Fatalf("normalization: %+v", r)
	}
	if d := Decide(r, map[string]any{}, false); d.Status != "skipped" {
		t.Fatalf("unavailable source led to ELSE: %+v", d)
	}
	if d := Decide(r, map[string]any{"distance_m": 0}, false); d.Status != "matched" || d.BranchIndex != 1 || d.Suppressed[0] == "" {
		t.Fatalf("expected suppressed ELSE: %+v", d)
	}
	if d := Decide(r, map[string]any{"distance_m": nil}, true); d.Status != "matched" || d.BranchIndex != 0 || len(d.Suppressed) != 0 {
		t.Fatalf("expected IF: %+v", d)
	}
	for _, bad := range []string{strings.Replace(string(r.Branches), `"if"`, `"else_if"`, 1), strings.Replace(string(r.Branches), `"else"`, `"else_if"`, 1), strings.Replace(string(r.Branches), `"logic":"and"`, `"logic":"bad"`, 1)} {
		invalid := r
		invalid.Branches = json.RawMessage(bad)
		if err := NormalizeRule(&invalid, nil); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestDecisionOperators(t *testing.T) {
	for _, tc := range []struct {
		field, op, value, key string
		source                any
		want                  string
	}{
		{"has_sensor_type", "contains_all", `["bike_power","bike_power","heart_rate"]`, "has_sensor_type", []string{"bike_power", "heart_rate"}, "matched"},
		{"has_sensor_type", "contains_all", `["bike_power","heart_rate"]`, "has_sensor_type", []string{"bike_power"}, "no_match"},
		{"has_sensor_type", "not_contains", `"bike_power"`, "has_sensor_type", []string{}, "matched"},
		{"time_of_day", "not_in", `["tag","abend"]`, "time_of_day", []string{"nacht"}, "skipped"},
		{"time_of_day", "in", `["nacht","tag"]`, "time_of_day", []string{"nacht"}, "matched"},
		{"time_of_day", "neq", `"tag"`, "time_of_day", []string{}, "skipped"},
		{"weather_condition", "not_contains", `"Regen"`, "weather_condition", nil, "no_match"},
		{"has_lift", "neq", "false", "lift_count", 1, "matched"},
		{"season", "not_in", `["winter"]`, "month", 0, "skipped"},
		{"season", "in", `["winter"]`, "month", 12, "matched"},
		{"avg_pace_min_km", "between", `"3,4"`, "avg_speed_ms", 5, "matched"},
		{"avg_pace_min_km", "between", `"4,3"`, "avg_speed_ms", 5, "invalid"},
		{"avg_pace_min_km", "lt", "5", "avg_speed_ms", 0, "no_match"},
		{"segment_effort_rank", "lte", `{"segment_id":"` + testTarget + `","rank":2}`, "segment_efforts", []map[string]any{{"segment_id": testTarget, "rank": 4}, {"segment_id": testTarget, "rank": 2}}, "matched"},
		{"has_segment_effort", "neq", `"` + testTarget + `"`, "segment_efforts", []map[string]any{}, "matched"},
		{"has_tag", "neq", `"` + testTarget + `"`, "tag_ids", []string{}, "matched"},
		{"has_tag", "eq", `"` + strings.ToUpper(testTarget) + `"`, "tag_ids", []string{testTarget}, "matched"},
		{"tags", "contains", `"` + strings.ToUpper(testTarget) + `"`, "tag_ids", []string{testTarget}, "matched"},
		{"tags", "not_contains", `"` + testTarget + `"`, "tag_ids", []string{}, "matched"},
	} {
		r := decisionRule(`[{"field":"` + tc.field + `","op":"` + tc.op + `","value":` + tc.value + `}]`)
		if d := Decide(r, map[string]any{tc.key: tc.source}, true); d.Status != tc.want {
			t.Errorf("%s %s: %+v, want %s", tc.field, tc.op, d, tc.want)
		}
	}
}

func TestDecisionCatalog(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range Fields {
		if seen[f.Field] || f.Category == "" || f.Source == "" || f.Field == "" || len(f.Operators) == 0 || len(f.Triggers) == 0 || len(f.Inputs) == 0 {
			t.Fatalf("incomplete or duplicate field %+v", f)
		}
		seen[f.Field] = true
		for _, op := range f.Operators {
			if f.ValueTypes[op] == "" {
				t.Errorf("%s %s missing shape", f.Field, op)
			}
		}
		if IsGearConditionField(f.Field) != slices.Contains(f.Triggers, "on_gear_usage_update") {
			t.Errorf("gear mismatch for %s", f.Field)
		}
	}
}

func TestModifierActionCanonicalization(t *testing.T) {
	for _, name := range []string{"indoor", "electric", "commute", "virtual"} {
		for _, p := range []string{`{}`, `{"value":"false"}`, `{"value":true,"` + name + `":false}`, `{"value":null,"` + name + `":false}`} {
			a := Action{Action: "set_" + name, Params: json.RawMessage(p)}
			raw, _ := json.Marshal([]Action{a})
			if _, err := NormalizeRuleActions(raw, nil); err == nil || len(Apply([]Action{a})) != 0 {
				t.Errorf("accepted %s", raw)
			}
		}
		for _, b := range []string{"true", "false"} {
			raw := json.RawMessage(`[{"action":"set_` + name + `","params":{"value":` + b + `}}]`)
			got, err := NormalizeRuleActions(raw, nil)
			if err != nil || !strings.Contains(string(got), `"`+name+`":`+b) || strings.Contains(string(got), `"value"`) {
				t.Errorf("normalize: %s %v", got, err)
			}
		}
	}
}

func TestRuleUnknownLightPeriodDoesNotSatisfyNegation(t *testing.T) {
	r := decisionRule(`[{"field":"time_of_day","op":"neq","value":"tag"}]`)
	for _, phases := range [][]string{{"nacht", "morgen"}, {"morgen"}, {}} {
		if d := Decide(r, map[string]any{"time_of_day": phases}, false); d.Status != "skipped" {
			t.Fatalf("unresolved periods %v should skip, got %+v", phases, d)
		}
	}
}

func TestRuleTemplateInputFiltersUnreadySources(t *testing.T) {
	input := map[string]any{"tss": nil, "computed_tss": 49, "weather_temp_c": 23, "rule_unavailable_sources": []string{"weather"}, "rule_weather_tags": []string{"Sample"}}
	if got := TemplateInput(importTrigger, input); got["tss"] != nil || got["computed_tss"] != nil || got["rule_unavailable_sources"] != nil {
		t.Fatalf("import leak: %v", got)
	}
	if got := TemplateInput(enrichmentTrigger, input); got["tss"] != 49 || got["weather_temp_c"] != nil || got["rule_weather_tags"] != nil {
		t.Fatalf("derived inputs: %v", got)
	}
	input["rule_unavailable_sources"] = []string{"totals"}
	if got := TemplateInput(enrichmentTrigger, input); got["tss"] != nil {
		t.Fatalf("invalid totals: %v", got)
	}
	input["tss"] = 0
	if got := TemplateInput(enrichmentTrigger, input); got["tss"] != 0 {
		t.Fatalf("lost device zero: %v", got)
	}
	input["rule_pending_import"] = true
	if d := Decide(decisionRule(`[{"field":"tss","op":"eq","value":0}]`), input, false); d.Status != "skipped" {
		t.Fatalf("partial replacement: %+v", d)
	}
}

func TestSourceRuleUsesCanonicalValuesOnlyForNewMatcher(t *testing.T) {
	data := map[string]any{"source": "Komoot"}
	for _, tc := range []struct{ op, operand, want string }{
		{"eq", `"komoot"`, "matched"},
		{"eq", `"Komoot"`, "matched"},
		{"neq", `"komoot"`, "no_match"},
		{"in", `["KOMOOT","komoot"]`, "matched"},
		{"not_in", `["komoot"]`, "no_match"},
		{"eq", `"manual"`, "no_match"},
		{"eq", `"unknown"`, "invalid"},
	} {
		r := decisionRule(`[{"field":"source","op":"` + tc.op + `","value":` + tc.operand + `}]`)
		r.TriggerEvent = importTrigger
		if d := Decide(r, data, true); d.Status != tc.want {
			t.Errorf("%s %s: got %+v, want %s", tc.op, tc.operand, d, tc.want)
		}
	}
	r := decisionRule(`[{"field":"source","op":"in","value":["Komoot","komoot"]}]`)
	if err := NormalizeRule(&r, nil); err != nil || !strings.Contains(string(r.Conditions), `"value":["komoot"]`) {
		t.Fatalf("canonical sources: %s (%v)", r.Conditions, err)
	}
	if data["source"] != "Komoot" || LegacyDecision(r, data).Status != "no_match" {
		t.Fatal("legacy comparison must retain the original input and case-sensitive matching")
	}
}

func TestTagConditionUppercaseUUIDAndWeatherTagIDs(t *testing.T) {
	upperTag := strings.ToUpper(testTarget)
	otherTag := "0a1b2c3d-0000-4000-8000-000000000002"
	for _, tc := range []struct {
		field, op, operand string
		tagIDs             []string
		want               string
	}{
		{"has_tag", "eq", upperTag, []string{testTarget}, "matched"},
		{"has_tag", "eq", testTarget, []string{upperTag}, "matched"},
		{"has_tag", "neq", upperTag, []string{testTarget}, "no_match"},
		{"has_tag", "neq", upperTag, []string{otherTag}, "matched"},
		{"tags", "contains", upperTag, []string{testTarget}, "matched"},
		{"tags", "contains", testTarget, []string{upperTag}, "matched"},
		{"tags", "not_contains", upperTag, []string{testTarget}, "no_match"},
		{"tags", "not_contains", upperTag, []string{otherTag}, "matched"},
	} {
		r := decisionRule(`[{"field":"` + tc.field + `","op":"` + tc.op + `","value":"` + tc.operand + `"}]`)
		if d := Decide(r, map[string]any{"tag_ids": tc.tagIDs}, true); d.Status != tc.want {
			t.Errorf("%s %s operand=%s tag_ids=%v: got %+v, want %s", tc.field, tc.op, tc.operand, tc.tagIDs, d, tc.want)
		}
		if err := NormalizeRule(&r, nil); err != nil {
			t.Fatalf("NormalizeRule(%s): %v", tc.field, err)
		}
		if strings.Contains(string(r.Conditions), upperTag) {
			t.Fatalf("NormalizeRule did not lowercase UUID in %s: %s", tc.field, r.Conditions)
		}
	}

	weatherRule := decisionRule(`[{"field":"has_tag","op":"eq","value":"` + upperTag + `"}]`)
	weatherRule.TriggerEvent = importTrigger
	d := Decide(weatherRule, map[string]any{
		"tag_ids":              []string{testTarget},
		"rule_weather_tag_ids": []string{testTarget},
	}, true)
	if d.Status != "skipped" || d.Reason != "source_unavailable" {
		t.Fatalf("on_import weather tag condition got %+v, want skipped/source_unavailable", d)
	}
}
