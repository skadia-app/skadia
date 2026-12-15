package automation

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestStateTransitionPreservesIndependentInputs(t *testing.T) {
	lookup := StateLookup{tags: map[string]tagInfo{
		"e": {name: "Electric", system: true, systemCode: "is_electric"},
		"v": {name: "Virtual", system: true, systemCode: "is_virtual"},
		"c": {name: "Commute", system: true, systemCode: "is_commute"},
	}, gearNames: map[string]string{"g": "Road"}}
	original := map[string]any{"sport_type": "cycling", "sub_type": "road", "is_electric": true, "tag_ids": []string{"e"}, "tags": []string{"Electric"}, "time_of_day": []string{"day"}, "segment_efforts": []map[string]any{{"rank": 1}}, "rule_unavailable_sources": []string{"load"}}
	state := RuleEvalState{assigned: map[string]string{"e": "system"}, removed: []string{"v"}, overrideTagRemovals: true}.fork(original)
	apply := func(field string, value any) {
		ApplyOutcomeToRuleState(state, CommittedChangeOutcome{field, value}, lookup)
	}
	apply("sport_tuple", rules.SportTupleChange{SportType: "running"})
	if len(state.values["tags"].([]string)) != 0 || state.values["is_electric"] != true || state.values["sub_type"] != nil {
		t.Fatal(state.values)
	}
	apply("sport_tuple", rules.SportTupleChange{SportType: "cycling"})
	apply("add_tag", "V")
	apply("is_commute", true)
	apply("gear_id", "g")
	if state.values["is_virtual"] != true || state.values["exclude_from_heatmap"] != true || state.values["commute_detected"] != true || state.values["gear_name"] != "Road" || len(state.removed) != 0 || !slices.Equal(state.values["tag_ids"].([]string), []string{"e", "v", "c"}) {
		t.Fatal(state)
	}
	apply("remove_tag_retract", "C")
	if state.values["commute_detected"] != false || state.assigned["c"] != "" {
		t.Fatal(state)
	}
	state.values["time_of_day"].([]string)[0] = "night"
	state.values["segment_efforts"].([]map[string]any)[0]["rank"] = 3
	if original["segment_efforts"].([]map[string]any)[0]["rank"] != 1 || original["time_of_day"].([]string)[0] != "day" || original["tags"].([]string)[0] != "Electric" || len(original["rule_unavailable_sources"].([]string)) != 1 {
		t.Fatal(original)
	}
}

func TestPreviewUnsetsVirtualWithoutLosingBlockedSources(t *testing.T) {
	g := RuleEvalState{}.fork(map[string]any{"sun_elevation": 15.0, "rule_unavailable_sources": []string{"geo", "weather"}})
	set := func(value bool) {
		params, _ := json.Marshal(map[string]bool{"virtual": value})
		d := rules.Decision{Status: "matched", Actions: []rules.Action{{Action: "set_virtual", Params: params}}}
		g.state(model.AutomationRule{}, d, nil)
	}
	set(true)
	if g.values["sun_elevation"] != nil || !slices.Contains(g.values["rule_unavailable_sources"].([]string), "light") {
		t.Fatal(g.values)
	}
	set(false)
	if g.values["sun_elevation"] != 15.0 || !slices.Equal(g.values["rule_unavailable_sources"].([]string), []string{"geo", "weather"}) || g.values["exclude_from_heatmap"] != true {
		t.Fatal(g.values)
	}
}
