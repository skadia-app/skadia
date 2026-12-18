package automation

import "testing"

func TestSystemRuleRetractionField(t *testing.T) {
	for _, field := range []string{
		"is_round_trip", "is_indoor", "is_electric", "is_virtual", "is_commute",
		"exclude_from_stats", "exclude_from_heatmap", "hide_map",
	} {
		t.Run(field, func(t *testing.T) {
			for _, value := range []any{true, false, nil, "ignored"} {
				action := map[string]any{"action": "set_field", "params": map[string]any{"field": field, "value": value}}
				gotField, gotValue, ok := systemRuleRetractionField(action)
				if !ok || gotField != field || gotValue != false {
					t.Fatalf("retract %s with value %v = (%q, %v, %v), want (%q, false, true)", field, value, gotField, gotValue, ok, field)
				}
			}
		})
	}
	for _, tc := range []struct {
		name   string
		action map[string]any
	}{
		{"nil action", nil},
		{"missing action", map[string]any{"params": map[string]any{"field": "hide_map"}}},
		{"non-string action", map[string]any{"action": true}},
		{"other action", map[string]any{"action": "add_tag", "params": map[string]any{"field": "hide_map"}}},
		{"missing params", map[string]any{"action": "set_field"}},
		{"null params", map[string]any{"action": "set_field", "params": nil}},
		{"non-map params", map[string]any{"action": "set_field", "params": "hide_map"}},
		{"typed params", map[string]any{"action": "set_field", "params": map[string]string{"field": "hide_map"}}},
		{"missing field", map[string]any{"action": "set_field", "params": map[string]any{}}},
		{"non-string field", map[string]any{"action": "set_field", "params": map[string]any{"field": true}}},
		{"unlisted field", map[string]any{"action": "set_field", "params": map[string]any{"field": "title"}}},
		{"padded field", map[string]any{"action": "set_field", "params": map[string]any{"field": " hide_map "}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, value, ok := systemRuleRetractionField(tc.action); ok || value != nil {
				t.Fatalf("unexpected retraction: value=%v, ok=%v", value, ok)
			}
		})
	}
}
