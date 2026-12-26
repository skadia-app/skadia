package automation

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestCountingPreviewAndCommittedState(t *testing.T) {
	d := rules.Decision{Status: "matched", BranchIndex: -1, Actions: []rules.Action{
		{Action: "set_field", Params: json.RawMessage(`{"field":"exclude_from_stats","value":true}`)},
		{Action: "set_counting", Params: json.RawMessage(`{"areas":["gear","load","heatmap"],"counts":true}`)},
	}}
	input := map[string]any{"is_virtual": true, "exclude_from_heatmap": true, "exclude_from_load": true, "exclude_from_gear": true}
	preview, live := RuleEvalState{}.fork(input), RuleEvalState{}.fork(input)
	effects := preview.state(model.AutomationRule{}, d, nil).Effects
	if len(effects) != 8 || effects[1].Reason != "unchanged" || !effects[5].Executable ||
		effects[6].Reason != "protected_modifier" || effects[6].hit("rule", nil)["area"] != "heatmap" || !effects[7].Executable {
		t.Fatalf("effects: %+v", effects)
	}
	for _, w := range rules.ActionWrites(d.Actions) {
		ApplyOutcomeToRuleState(live, CommittedChangeOutcome{Field: w.Field, Value: w.Value})
	}
	if !maps.Equal(preview.values, live.values) || live.values["exclude_from_heatmap"] != true ||
		live.values["exclude_from_gear"] != false || live.values["exclude_from_load"] != false || live.values["exclude_from_places"] != true {
		t.Fatalf("preview = %+v, committed = %+v", preview.values, live.values)
	}
}

func TestCountingSystemRetraction(t *testing.T) {
	for _, tc := range []struct {
		action string
		params map[string]any
		fields int
	}{
		{"set_counting", map[string]any{"areas": []string{"gear", "load"}, "counts": false}, 2},
		{"set_field", map[string]any{"field": "exclude_from_stats", "value": true}, 5},
		{"set_field", map[string]any{"field": "exclude_from_heatmap", "value": true}, 1},
		{"set_counting", map[string]any{"areas": []string{"load", "invalid"}}, 0},
	} {
		write, ok := systemRuleRetraction(map[string]any{"action": tc.action, "params": tc.params})
		if ok != (tc.fields > 0) || len(write.Fields()) != tc.fields {
			t.Fatalf("retraction for %v = %+v, %v", tc.params, write, ok)
		}
		for _, change := range write.Fields() {
			effect := previewEffect{Type: "retraction", Action: tc.action, Target: change.Field, Executable: true}
			hit := effect.hit("rule", nil)
			if hit["retracted_field"] != change.Field || hit["area"] == nil {
				t.Errorf("missing retraction details: %+v", hit)
			}
			if change.Value != false {
				t.Errorf("retraction left exclusion: %+v", change)
			}
		}
	}
}
