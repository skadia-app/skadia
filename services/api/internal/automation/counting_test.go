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
		effects[6].Reason != "protected_modifier" || effects[6].describe(nil).hit("rule")["area"] != "heatmap" || !effects[7].Executable {
		t.Fatalf("effects: %+v", effects)
	}
	data, err := json.Marshal(effects)
	if err != nil {
		t.Fatal(err)
	}
	var comparison []map[string]any
	if err := json.Unmarshal(data, &comparison); err != nil {
		t.Fatal(err)
	}
	for i, effect := range effects {
		// The legacy action excludes five areas before the next action includes three.
		want := i >= len(model.LegacyStatsAreas)
		hit := effect.describe(nil).hit("rule")
		if hit["counts"] != want || comparison[i]["counts"] != want {
			t.Errorf("effect %d: hit = %v, comparison = %v, want counts = %t", i, hit, comparison[i], want)
		}
	}
	for _, w := range rules.ActionWrites(d.Actions) {
		ApplyOutcomeToRuleState(live, CommittedChangeOutcome{Field: w.Field, Value: w.Value})
	}
	if !maps.Equal(preview.values, live.values) || live.values["exclude_from_heatmap"] != true ||
		live.values["exclude_from_gear"] != false || live.values["exclude_from_load"] != false || live.values["exclude_from_places"] != true {
		t.Fatalf("preview = %+v, committed = %+v", preview.values, live.values)
	}
}

func TestCountingPreviewKeepsOtherOperandsPrivate(t *testing.T) {
	for _, effect := range []previewEffect{
		newPreviewEffect("action", "set_field", "is_round_trip", "", true),
		newPreviewEffect("action", "set_field", "exclude_from_unknown", "", false),
		newPreviewEffect("action", "set_name", "title", "", "private operand"),
	} {
		data, err := json.Marshal(effect)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"type": "action", "action": effect.Action, "target": effect.Target, "executable": true}
		if !maps.Equal(got, want) {
			t.Errorf("comparison = %v, want %v", got, want)
		}
		want = map[string]any{"rule_name": "rule", "action": effect.Action, "suppressed": false}
		if hit := effect.describe(nil).hit("rule"); !maps.Equal(hit, want) {
			t.Errorf("hit = %v, want %v", hit, want)
		}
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
			effect := newPreviewEffect("retraction", tc.action, change.Field, "", change.Value)
			hit := effect.describe(nil).hit("rule")
			if hit["retracted_field"] != change.Field || hit["area"] == nil || hit["counts"] != true {
				t.Errorf("missing retraction details: %+v", hit)
			}
			if change.Value != false {
				t.Errorf("retraction left exclusion: %+v", change)
			}
		}
	}
}
