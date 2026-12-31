package automation

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func savedSimulationTestRule(id, condition, actions string, stop bool) model.AutomationRule {
	return model.AutomationRule{ID: id, Name: id, IsActive: true, TriggerEvent: "on_manual_apply", Conditions: json.RawMessage(condition), Actions: json.RawMessage(actions), StopOnMatch: stop}
}

func savedSimulationTestInputs(ids ...string) savedRuleSimulation {
	s := savedRuleSimulation{ids: ids, total: len(ids), inputs: map[string]map[string]any{}, guardsByActivity: map[string]*RuleEvalState{}}
	for _, id := range ids {
		s.inputs[id] = map[string]any{"title": "Base", "sport_type": "cycling", "started_at": time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC), "distance_m": float64(1250)}
		s.guardsByActivity[id] = &RuleEvalState{}
	}
	return s
}

func TestSavedRuleSimulationCascadesBeforeStop(t *testing.T) {
	for _, compare := range []bool{false, true} {
		s := savedSimulationTestInputs("activity-one")
		s.compare = compare
		s.active = []model.AutomationRule{
			savedSimulationTestRule("rename", `[{"field":"sport_type","op":"eq","value":"cycling"}]`, `[{"action":"set_name","params":{"template":"First"}}]`, false),
			savedSimulationTestRule("describe", `[{"field":"title","op":"eq","value":"First"}]`, `[{"action":"set_description","params":{"template":"{title} notes"}}]`, true),
			savedSimulationTestRule("later", `[{"field":"sport_type","op":"eq","value":"cycling"}]`, `[{"action":"set_name","params":{"template":"Later"}}]`, false),
		}
		result := s.summarize(rules.TemplateOptions{}, 0, 10)
		matches := result["matches"].([]map[string]any)
		if len(matches) != 1 {
			t.Fatalf("compare=%v: matches=%v", compare, matches)
		}
		hits := matches[0]["rules"].([]map[string]any)
		names := []string{}
		for _, hit := range hits {
			names = append(names, hit["rule_name"].(string))
		}
		if !slices.Equal(names, []string{"rename", "describe"}) {
			t.Fatalf("compare=%v: rule order=%v", compare, names)
		}
		if s.inputs["activity-one"]["title"] != "Base" || s.inputs["activity-one"]["description"] != nil {
			t.Fatalf("original input changed: %v", s.inputs)
		}
		if s.guardsByActivity["activity-one"].values != nil {
			t.Fatal("original state was used instead of a fork")
		}
		diff, hasComparison := result["comparison"].(comparison)
		if hasComparison != compare {
			t.Fatalf("comparison present=%v, want %v", hasComparison, compare)
		}
		if compare {
			ids := []string{}
			for _, item := range diff.Items {
				ids = append(ids, item.RuleID)
			}
			if !slices.Equal(ids, []string{"describe", "later"}) {
				t.Fatalf("legacy/current comparison order=%v: %+v", ids, diff)
			}
			// There is only one matching activity but two comparison changes.
			// The comparison's page must not be limited by the activity page.
			page := s.summarize(rules.TemplateOptions{}, 1, 1)
			pagedDiff := page["comparison"].(comparison)
			if len(page["matches"].([]map[string]any)) != 0 || !reflect.DeepEqual(pagedDiff.Items, diff.Items[1:]) || pagedDiff.Truncated {
				t.Fatalf("independent comparison page: %v", page)
			}
		}
	}
}

func TestSavedRuleSimulationPagesReportedActivities(t *testing.T) {
	for _, tc := range []struct {
		offset, limit, wantLen int
		truncated              bool
	}{
		{0, 1, 1, true}, {1, 1, 1, false}, {2, 1, 0, false}, {0, 0, 0, true},
	} {
		s := savedSimulationTestInputs("nonmatching", "first", "second")
		s.inputs["nonmatching"]["sport_type"] = "running"
		s.inputs["second"]["title"] = ""
		s.inputs["second"]["start_city"] = "Example Town"
		s.total = 8
		s.active = []model.AutomationRule{savedSimulationTestRule("rename", `[{"field":"sport_type","op":"eq","value":"cycling"}]`, `[{"action":"set_name","params":{"template":"Ride"}}]`, false)}
		result := s.summarize(rules.TemplateOptions{}, tc.offset, tc.limit)
		matches := result["matches"].([]map[string]any)
		if len(matches) != tc.wantLen || result["total_matches"] != 2 || result["truncated"] != tc.truncated || result["scanned_activities"] != 3 || result["total_activities"] != 8 || result["scan_capped"] != true {
			t.Fatalf("page %+v: %v", tc, result)
		}
		if tc.offset == 1 && tc.wantLen > 0 {
			want := map[string]any{"activity_id": "second", "activity_title": "cycling – Example Town", "sport_type": "cycling", "distance_m": float64(1250), "started_at": "2026-01-02", "rules": []map[string]any{{"rule_name": "rename", "action": "set_name", "suppressed": false}}}
			if !reflect.DeepEqual(matches[0], want) {
				t.Fatalf("match=%v, want=%v", matches[0], want)
			}
		}
	}
}

func TestSavedRuleSimulationEmptySummary(t *testing.T) {
	for _, compare := range []bool{false, true} {
		s := savedSimulationTestInputs()
		s.compare = compare
		result := s.summarize(rules.TemplateOptions{}, 0, 10)
		encoded, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"matches":                       []map[string]any{},
			"total_matches":                 0,
			"truncated":                     false,
			"scanned_activities":            0,
			"total_activities":              0,
			"scan_capped":                   false,
			"suppressed_tag_removals_total": 0,
			"suppressed_tag_removal_activities_total": 0,
			"kept_manual_values_total":                0,
			"kept_manual_value_activities_total":      0,
		}
		if compare {
			want["comparison"] = comparison{Items: []changeItem{}}
		}
		if !reflect.DeepEqual(result, want) {
			t.Fatalf("compare=%v: empty summary=%s, want=%v", compare, encoded, want)
		}
	}
}

func TestSavedRuleSimulationCountsRemovalsOutsidePage(t *testing.T) {
	const tagOne = "00000000-0000-4000-8000-000000000001"
	const tagTwo = "00000000-0000-4000-8000-000000000002"
	for _, compare := range []bool{false, true} {
		s := savedSimulationTestInputs("first", "second", "third")
		s.compare = compare
		s.userTags = map[string]tagInfo{tagOne: {name: "One"}, tagTwo: {name: "Two"}}
		for _, guards := range s.guardsByActivity {
			guards.lookup = StateLookup{tags: s.userTags}
		}
		s.removed = map[string][]string{"second": {tagOne, tagTwo}, "third": {tagTwo}}
		s.active = []model.AutomationRule{savedSimulationTestRule("tags", `[{"field":"sport_type","op":"eq","value":"cycling"}]`, `[{"action":"add_tag","params":{"tag_id":"`+tagOne+`"}},{"action":"add_tag","params":{"tag_id":"`+tagTwo+`"}}]`, false)}
		result := s.summarize(rules.TemplateOptions{}, 0, 1)
		if result["suppressed_tag_removals_total"] != 3 || result["suppressed_tag_removal_activities_total"] != 2 || result["total_matches"] != 3 {
			t.Fatalf("compare=%v: suppression totals: %v", compare, result)
		}
		matches := result["matches"].([]map[string]any)
		if len(matches) != 1 || matches[0]["activity_id"] != "first" {
			t.Fatalf("compare=%v: matches=%v", compare, matches)
		}
		want := []map[string]any{{"rule_name": "tags", "action": "add_tag: One", "suppressed": false}, {"rule_name": "tags", "action": "add_tag: Two", "suppressed": false}}
		if !reflect.DeepEqual(matches[0]["rules"], want) {
			t.Fatalf("compare=%v: hits=%v", compare, matches[0]["rules"])
		}
	}
}
