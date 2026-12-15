package rules

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMultiTagOperands(t *testing.T) {
	a, b := "eae70c00-0000-4000-8000-000000000022", "eae70c00-0000-4000-8000-000000000023"
	for _, tc := range []struct {
		field, op          string
		one, both, neither bool
	}{
		{"has_tag", "in", true, true, false},
		{"has_tag", "not_in", false, false, true},
		{"tags", "contains_all", false, true, false},
	} {
		t.Run(tc.op, func(t *testing.T) {
			candidate := func(value any) model.AutomationRule {
				raw, err := json.Marshal([]Condition{{Field: tc.field, Op: tc.op, Value: value}})
				if err != nil {
					t.Fatal(err)
				}
				return model.AutomationRule{TriggerEvent: "on_import", Conditions: raw, Actions: json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"private"}}]`)}
			}
			for _, invalid := range []any{a, []string{}, []string{a, "unknown"}} {
				rule := candidate(invalid)
				if NormalizeRule(&rule, nil) == nil {
					t.Fatalf("accepted %v", invalid)
				}
			}
			rule := candidate([]string{strings.ToUpper(a), a, b})
			if err := NormalizeRule(&rule, nil); err != nil {
				t.Fatal(err)
			}
			refs, err := ConditionReferences(rule)
			if err != nil || len(refs) != 2 || refs[0].ID != a || refs[1].ID != b {
				t.Fatal(refs, err)
			}
			for _, sample := range []struct {
				ids  []string
				want bool
			}{{[]string{a}, tc.one}, {[]string{a, b}, tc.both}, {[]string{}, tc.neither}} {
				input := map[string]any{"tag_ids": sample.ids}
				d := Decide(rule, input, false)
				if (d.Status == "matched") != sample.want || !slices.Contains([]string{"matched", "no_match"}, d.Status) {
					t.Fatalf("%v: %+v", sample.ids, d)
				}
				input["rule_weather_tag_ids"] = []string{b}
				if got := Decide(rule, input, false); got.Status != "skipped" {
					t.Fatalf("weather operand in second position: %+v", got)
				}
			}
		})
	}
}
