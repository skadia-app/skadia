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
	if _, visible := rules.TemplateInput("on_manual_apply", g.values)["sun_elevation"]; visible || g.values["sun_elevation"] != nil {
		t.Fatal(g.values)
	}
	set(false)
	if g.values["sun_elevation"] != 15.0 || !slices.Equal(g.values["rule_unavailable_sources"].([]string), []string{"geo", "weather"}) || g.values["exclude_from_heatmap"] != true {
		t.Fatal(g.values)
	}
}

func TestVirtualInputsMatchAfterReloadAndProjection(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	var id string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities(user_id, sport_type, started_at, is_virtual, exclude_from_heatmap,
			start_location, end_location, start_city, time_of_day, rule_unavailable_sources)
		VALUES($1, 'cycling', '2030-06-01 12:00:00+00', true, true,
			ST_SetSRID(ST_MakePoint(12,11),4326), ST_SetSRID(ST_MakePoint(12,11),4326),
			'Sample', ARRAY['tag'], ARRAY['weather'])
		RETURNING id`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	initial, err := db.GetOwnedRuleInput(ctx, owner, id)
	if err != nil {
		t.Fatal(err)
	}
	check := func(values map[string]any, want string) {
		t.Helper()
		for _, condition := range []string{
			`{"field":"start_city","op":"eq","value":"Sample"}`,
			`{"field":"time_of_day","op":"contains","value":"tag"}`,
			`{"field":"sun_elevation","op":"gt","value":0}`,
			`{"field":"start_end_distance_m","op":"lt","value":10}`,
			`{"field":"geofence","op":"eq","value":{"check":"start","mode":"inside","shape":"circle","lat":11,"lon":12,"radius_m":500}}`,
		} {
			rule := model.AutomationRule{TriggerEvent: "on_manual_apply", Conditions: json.RawMessage("[" + condition + "]"), Actions: json.RawMessage(`[{"action":"set_indoor","params":{"value":true}}]`)}
			if d := rules.Decide(rule, values, false); d.Status != want || (want == "skipped" && d.Reason != "source_unavailable") {
				t.Errorf("%s: got %+v, want %s", condition, d, want)
			}
		}
		template := rules.TemplateInput("on_manual_apply", values)
		for _, field := range []string{"start_city", "sun_elevation", "start_end_distance_m"} {
			if _, visible := template[field]; visible != (want == "matched") {
				t.Errorf("%s template visibility = %v, decision = %s", field, visible, want)
			}
		}
		if _, visible := template["weather_temp_c"]; visible {
			t.Error("originally unavailable weather became visible")
		}
	}
	check(initial, "skipped")
	state := RuleEvalState{}.fork(initial)
	for _, virtual := range []bool{false, true, false} {
		ApplyOutcomeToRuleState(state, CommittedChangeOutcome{"is_virtual", virtual}, StateLookup{})
		if virtual {
			check(state.values, "skipped")
		} else {
			check(state.values, "matched")
		}
	}
}
