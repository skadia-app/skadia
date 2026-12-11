package rules

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestNormalizeRuleActionsDedupesSystemTagsWhenModifierContextMatches(t *testing.T) {
	tagNames := map[string]string{
		"tag-ebike":  "E-Bike",
		"tag-indoor": "Indoor",
		"tag-other":  "Urlaub",
	}
	raw := json.RawMessage(`[
		{"action":"set_sport_type","params":{"sport_type":"cycling"}},
		{"action":"add_tag","params":{"tag_id":"tag-ebike"}},
		{"action":"set_electric","params":{"electric":true}},
		{"action":"set_indoor","params":{"indoor":true}},
		{"action":"add_tag","params":{"tag_id":"tag-indoor"}},
		{"action":"add_tag","params":{"tag_id":"tag-other"}}
	]`)

	got, err := NormalizeRuleActions(raw, tagNames)
	if err != nil {
		t.Fatalf("NormalizeRuleActions: %v", err)
	}

	var actions []Action
	if err := json.Unmarshal(got, &actions); err != nil {
		t.Fatalf("unmarshal actions: %v", err)
	}
	if len(actions) != 4 {
		t.Fatalf("actions len = %d, want 4: %s", len(actions), got)
	}
	for _, action := range actions {
		if action.Action == "add_tag" && strings.Contains(string(action.Params), "tag-ebike") {
			t.Fatalf("E-Bike add_tag was not deduped: %s", got)
		}
		if action.Action == "add_tag" && strings.Contains(string(action.Params), "tag-indoor") {
			t.Fatalf("Indoor add_tag was not deduped: %s", got)
		}
	}
}

func TestNormalizeRuleActionsOnlyDedupesEBikeTagWithCyclingContext(t *testing.T) {
	tagNames := map[string]string{"tag-ebike": "E-Bike"}

	generic, err := NormalizeRuleActions(json.RawMessage(`[
		{"action":"set_electric","params":{"electric":true}},
		{"action":"add_tag","params":{"tag_id":"tag-ebike"}}
	]`), tagNames)
	if err != nil {
		t.Fatalf("NormalizeRuleActions generic electric: %v", err)
	}
	if !strings.Contains(string(generic), "tag-ebike") {
		t.Fatalf("generic electric action must not dedupe cycling-specific E-Bike tag: %s", generic)
	}

	cycling, err := NormalizeRuleActions(json.RawMessage(`[
		{"action":"set_sport_type","params":{"sport_type":"cycling"}},
		{"action":"set_electric","params":{"electric":true}},
		{"action":"add_tag","params":{"tag_id":"tag-ebike"}}
	]`), tagNames)
	if err != nil {
		t.Fatalf("NormalizeRuleActions cycling electric: %v", err)
	}
	if strings.Contains(string(cycling), "tag-ebike") {
		t.Fatalf("cycling electric action should dedupe E-Bike tag: %s", cycling)
	}
}

func TestRemoveSystemTagActionsDoesNotMutateInputBackingArray(t *testing.T) {
	actions := []ruleActionMap{
		{"action": "add_tag", "params": map[string]any{"tag_id": "tag-indoor"}},
		{"action": "add_tag", "params": map[string]any{"tag_id": "tag-other"}},
	}

	got := removeSystemTagActions(actions, "Indoor", map[string]string{
		"tag-indoor": "Indoor",
		"tag-other":  "Urlaub",
	}, "add_tag")

	if len(got) != 1 {
		t.Fatalf("filtered actions len = %d, want 1", len(got))
	}
	if actions[0]["params"].(map[string]any)["tag_id"] != "tag-indoor" {
		t.Fatalf("input slice was mutated: %#v", actions)
	}
}

func TestNormalizeRuleActionsRejectsMissingRequiredParams(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{"set_gear without gear_id", json.RawMessage(`[{"action":"set_gear","params":{}}]`), "set_gear requires params.gear_id"},
		{"add_tag without tag_id", json.RawMessage(`[{"action":"add_tag","params":{}}]`), "add_tag requires params.tag_id"},
		{"set_visibility without visibility", json.RawMessage(`[{"action":"set_visibility","params":{}}]`), "set_visibility requires params.visibility"},
		{"set_sport_type without sport_type", json.RawMessage(`[{"action":"set_sport_type","params":{}}]`), "set_sport_type requires params.sport_type"},
		{"set_name without template", json.RawMessage(`[{"action":"set_name","params":{}}]`), "set_name requires params.template"},
		{"set_intensity without intensity", json.RawMessage(`[{"action":"set_intensity","params":{}}]`), "set_intensity requires params.intensity"},
		{"set_field without field", json.RawMessage(`[{"action":"set_field","params":{"value":true}}]`), "set_field requires params.field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NormalizeRuleActions(tc.raw, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestNormalizeRuleActionsRejectsContradictorySystemTagActions(t *testing.T) {
	tagNames := map[string]string{"tag-ebike": "E-Bike", "tag-indoor": "Indoor"}
	cases := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{
			name: "electric false plus e-bike add_tag",
			raw:  json.RawMessage(`[{"action":"set_sport_type","params":{"sport_type":"cycling"}},{"action":"set_electric","params":{"electric":false}},{"action":"add_tag","params":{"tag_id":"tag-ebike"}}]`),
			want: "E-Antrieb=false conflicts with add_tag(E-Bike)",
		},
		{
			name: "electric true plus e-bike remove_tag",
			raw:  json.RawMessage(`[{"action":"set_sport_type","params":{"sport_type":"cycling"}},{"action":"set_electric","params":{"electric":true}},{"action":"remove_tag","params":{"tag_id":"tag-ebike"}}]`),
			want: "E-Antrieb=true conflicts with remove_tag(E-Bike)",
		},
		{
			name: "indoor false plus indoor add_tag",
			raw:  json.RawMessage(`[{"action":"set_indoor","params":{"indoor":false}},{"action":"add_tag","params":{"tag_id":"tag-indoor"}}]`),
			want: "Indoor=false conflicts with add_tag(Indoor)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NormalizeRuleActions(tc.raw, tagNames)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestNormalizeRuleActionsRejectsConflictingModifierWrites(t *testing.T) {
	raw := json.RawMessage(`[
		{"action":"set_virtual","params":{"virtual":true}},
		{"action":"set_virtual","params":{"virtual":false}}
	]`)

	_, err := NormalizeRuleActions(raw, nil)
	if err == nil || !strings.Contains(err.Error(), "conflicting writes to is_virtual") {
		t.Fatalf("error = %v, want conflicting is_virtual writes", err)
	}
}

func TestNormalizeRuleActionsTreatsSetFieldModifierAsModifierWrite(t *testing.T) {
	raw := json.RawMessage(`[
		{"action":"set_field","params":{"field":"is_commute","value":true}},
		{"action":"set_commute","params":{"commute":false}}
	]`)

	_, err := NormalizeRuleActions(raw, nil)
	if err == nil || !strings.Contains(err.Error(), "conflicting writes to is_commute") {
		t.Fatalf("error = %v, want conflicting is_commute writes", err)
	}
}

func TestNormalizeRuleBranchesValidatesNestedActions(t *testing.T) {
	tagNames := map[string]string{"tag-ebike": "E-Bike"}
	raw := json.RawMessage(`[
		{"type":"if","condition_groups":[],"actions":[
			{"action":"set_sport_type","params":{"sport_type":"cycling"}},
			{"action":"set_electric","params":{"electric":true}},
			{"action":"remove_tag","params":{"tag_id":"tag-ebike"}}
		]}
	]`)

	_, err := NormalizeRuleBranches(raw, tagNames)
	if err == nil || !strings.Contains(err.Error(), "branches[0].actions") {
		t.Fatalf("error = %v, want branch action context", err)
	}
}

func TestNormalizeRuleActionsUsesGenericElectricModifierNameInConflicts(t *testing.T) {
	tagNames := map[string]string{"tag-ebike": "E-Bike"}
	raw := json.RawMessage(`[
		{"action":"set_sport_type","params":{"sport_type":"cycling"}},
		{"action":"set_electric","params":{"electric":false}},
		{"action":"add_tag","params":{"tag_id":"tag-ebike"}}
	]`)

	_, err := NormalizeRuleActions(raw, tagNames)
	if err == nil || !strings.Contains(err.Error(), "E-Antrieb=false conflicts with add_tag(E-Bike)") {
		t.Fatalf("error = %v, want generic E-Antrieb conflict text", err)
	}
}

func TestRuleActionValidationUsesGeneratedModifierActions(t *testing.T) {
	for _, key := range RulesApplicableModifierKeys {
		def, ok := sport.SportModifierByKey(key)
		if !ok {
			t.Fatalf("missing generated modifier %q", key)
		}
		modifier, ok := modifierForAction(def.ActionName)
		if !ok {
			t.Fatalf("modifierForAction(%q) missing", def.ActionName)
		}
		if modifier.Field != def.JSONKey || modifier.Param != def.ActionParam || modifier.HumanName != def.LabelDE {
			t.Fatalf("modifierForAction(%q) = %#v, want generated metadata %#v", def.ActionName, modifier, def)
		}
	}
}

func TestValidateRuleActionParamsJSON(t *testing.T) {
	tests := []struct {
		name     string
		actions  string
		branches string
		wantErr  error
	}{
		{"set_field valid", `[{"action":"set_field","params":{"field":"hide_map","value":false}}]`, ``, nil},
		{"set_field null value", `[{"action":"set_field","params":{"field":"hide_map","value":null}}]`, ``, ErrInvalidActionParams},
		{"set_field string value", `[{"action":"set_field","params":{"field":"hide_map","value":"true"}}]`, ``, ErrInvalidActionParams},
		{"set_field number value", `[{"action":"set_field","params":{"field":"hide_map","value":123}}]`, ``, ErrInvalidActionParams},
		{"set_field object value", `[{"action":"set_field","params":{"field":"hide_map","value":{}}}]`, ``, ErrInvalidActionParams},
		{"set_field unknown field", `[{"action":"set_field","params":{"field":"user_id","value":true}}]`, ``, ErrInvalidActionParams},
		{"set_field in branch", ``, `[{"actions":[{"action":"set_field","params":{"field":"x","value":true}}]}]`, ErrInvalidActionParams},
		{"webhook valid", `[{"action":"webhook","params":{"url":"https://example.org/hook"}}]`, ``, nil},
		{"webhook allowlist", `[{"action":"webhook","params":{"url":"https://example.org","allowlist":["a"]}}]`, ``, ErrInvalidActionParams},
		{"webhook empty allowlist", `[{"action":"webhook","params":{"url":"https://example.org","allowlist":[]}}]`, ``, ErrInvalidActionParams},
		{"webhook ftp", `[{"action":"webhook","params":{"url":"ftp://example.org"}}]`, ``, ErrInvalidActionParams},
		{"webhook no host", `[{"action":"webhook","params":{"url":"https:///x"}}]`, ``, ErrInvalidActionParams},
		{"webhook userinfo", `[{"action":"webhook","params":{"url":"https://u:p@example.org"}}]`, ``, ErrInvalidActionParams},
		{"webhook count 3 flat", `[` + strings.Repeat(`{"action":"webhook","params":{"url":"https://e.org"}},`, 2) + `{"action":"webhook","params":{"url":"https://e.org"}}]`, ``, nil},
		{"webhook count 4 split", `[{"action":"webhook","params":{"url":"https://e.org"}},{"action":"webhook","params":{"url":"https://e.org"}}]`,
			`[{"actions":[{"action":"webhook","params":{"url":"https://e.org"}}]},{"actions":[{"action":"webhook","params":{"url":"https://e.org"}}]}]`, ErrWebhookLimitExceeded},
		{"run_task valid", `[{"action":"run_task","params":{"schedule_id":"0a1b2c3d-0000-4000-8000-000000000009"}}]`, ``, nil},
		{"run_task missing schedule", `[{"action":"run_task","params":{}}]`, ``, ErrInvalidActionParams},
		{"run_task no params", `[{"action":"run_task"}]`, ``, ErrInvalidActionParams},
		{"run_task empty schedule", `[{"action":"run_task","params":{"schedule_id":""}}]`, ``, ErrInvalidActionParams},
		{"run_task numeric schedule", `[{"action":"run_task","params":{"schedule_id":7}}]`, ``, ErrInvalidActionParams},
		{"run_task invalid schedule", `[{"action":"run_task","params":{"schedule_id":"not-a-uuid"}}]`, ``, ErrInvalidActionParams},
		{"run_task braced schedule", `[{"action":"run_task","params":{"schedule_id":"{0a1b2c3d-0000-4000-8000-000000000009}"}}]`, ``, ErrInvalidActionParams},
		{"run_task in branch", ``, `[{"actions":[{"action":"run_task","params":{"schedule_id":"x"}}]}]`, ErrInvalidActionParams},
		{"null inputs", `null`, `null`, nil},
		{"empty inputs", ``, ``, nil},
		{"invalid json", `{`, ``, ErrInvalidActionParams},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRuleActionParamsJSON(json.RawMessage(tt.actions), json.RawMessage(tt.branches))
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestCountAndValidateWebhookActions(t *testing.T) {
	actions := json.RawMessage(`[{"action":"webhook","params":{"url":"https://e.org"}},{"action":"notify","params":{"template":"x"}}]`)
	branches := json.RawMessage(`[{"actions":[{"action":"webhook","params":{"url":"https://e.org"}},{"action":"webhook","params":{"url":"https://e.org"}}]}]`)
	if got := CountWebhookActions(actions, branches); got != 3 {
		t.Fatalf("count = %d, want 3", got)
	}
	if err := ValidateWebhookActionCount(actions, branches); err != nil {
		t.Fatalf("3 webhooks must be allowed: %v", err)
	}
	more := json.RawMessage(`[{"actions":[{"action":"webhook"},{"action":"webhook"},{"action":"webhook"}]}]`)
	if err := ValidateWebhookActionCount(actions, more); !errors.Is(err, ErrWebhookLimitExceeded) {
		t.Fatalf("err = %v, want ErrWebhookLimitExceeded", err)
	}
	if CountWebhookActions(nil, nil) != 0 {
		t.Fatal("nil inputs must count zero")
	}
}

func TestExtractReferencedActionIDs(t *testing.T) {
	tagA := "0A1B2C3D-0000-4000-8000-000000000001"
	tagB := "0a1b2c3d-0000-4000-8000-000000000002"
	gear := "0a1b2c3d-0000-4000-8000-000000000003"
	sched := "0a1b2c3d-0000-4000-8000-000000000004"
	actions := json.RawMessage(`[
		{"action":"add_tag","params":{"tag_id":"` + tagA + `"}},
		{"action":"remove_tag","params":{"tag_id":"` + strings.ToLower(tagA) + `"}},
		{"action":"set_gear","params":{"gear_id":"` + gear + `"}},
		{"action":"run_task","params":{"schedule_id":"` + strings.ToUpper(sched) + `"}}
	]`)
	branches := json.RawMessage(`[{"actions":[
		{"action":"add_tag","params":{"tag_id":"` + tagB + `"}},
		{"action":"set_gear","params":{"gear_id":"` + strings.ToUpper(gear) + `"}},
		{"action":"run_task","params":{"schedule_id":"` + sched + `"}}
	]}]`)
	tags, gears, scheds, err := ExtractReferencedActionIDs(actions, branches)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 2 || tags[0] != strings.ToLower(tagA) || tags[1] != tagB {
		t.Fatalf("tags = %v", tags)
	}
	if len(gears) != 1 || gears[0] != gear {
		t.Fatalf("gears = %v", gears)
	}
	if len(scheds) != 1 || scheds[0] != sched {
		t.Fatalf("schedules = %v", scheds)
	}
	_, _, _, err = ExtractReferencedActionIDs(json.RawMessage(`[{"action":"run_task","params":{"schedule_id":"x"}}]`), nil)
	if !errors.Is(err, ErrInvalidActionParams) {
		t.Fatalf("invalid schedule uuid err = %v", err)
	}

	_, _, _, err = ExtractReferencedActionIDs(json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"not-a-uuid"}}]`), nil)
	if !errors.Is(err, ErrInvalidActionParams) {
		t.Fatalf("invalid tag uuid err = %v", err)
	}
	_, _, _, err = ExtractReferencedActionIDs(nil, json.RawMessage(`[{"actions":[{"action":"set_gear","params":{"gear_id":"x"}}]}]`))
	if !errors.Is(err, ErrInvalidActionParams) {
		t.Fatalf("invalid gear uuid err = %v", err)
	}
	for _, nonCanonical := range []string{
		"{0a1b2c3d-0000-4000-8000-000000000001}",
		"urn:uuid:0a1b2c3d-0000-4000-8000-000000000001",
		"0a1b2c3d000040008000000000000001",
		" 0a1b2c3d-0000-4000-8000-000000000001",
	} {
		_, _, _, err = ExtractReferencedActionIDs(json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"`+nonCanonical+`"}}]`), nil)
		if !errors.Is(err, ErrInvalidActionParams) {
			t.Fatalf("non-canonical tag uuid %q err = %v", nonCanonical, err)
		}
		_, _, _, err = ExtractReferencedActionIDs(nil, json.RawMessage(`[{"actions":[{"action":"set_gear","params":{"gear_id":"`+nonCanonical+`"}}]}]`))
		if !errors.Is(err, ErrInvalidActionParams) {
			t.Fatalf("non-canonical gear uuid %q err = %v", nonCanonical, err)
		}
	}
	tags, gears, scheds, err = ExtractReferencedActionIDs(nil, nil)
	if err != nil || len(tags) != 0 || len(gears) != 0 || len(scheds) != 0 {
		t.Fatalf("nil inputs: %v %v %v %v", tags, gears, scheds, err)
	}
}

func TestNormalizeRuleActionsTrimsNullWhitespace(t *testing.T) {
	for _, raw := range []string{" null ", "\n", " "} {
		out, err := NormalizeRuleActions(json.RawMessage(raw), nil)
		if err != nil || string(out) != raw {
			t.Fatalf("actions %q: out=%q err=%v", raw, out, err)
		}
		out, err = NormalizeRuleBranches(json.RawMessage(raw), nil)
		if err != nil || string(out) != raw {
			t.Fatalf("branches %q: out=%q err=%v", raw, out, err)
		}
	}
}

// Reference ids are stored in lower case, in flat actions and in branches;
// other parameters keep their case.
func TestNormalizeRuleActionsLowercasesReferenceIDs(t *testing.T) {
	const upper = "0A1B2C3D-0000-4000-8000-00000000ABCD"
	lower := strings.ToLower(upper)
	raw := json.RawMessage(`[
		{"action":"run_task","params":{"schedule_id":"` + upper + `"}},
		{"action":"set_gear","params":{"gear_id":"` + upper + `"}},
		{"action":"add_tag","params":{"tag_id":"` + upper + `"}},
		{"action":"set_name","params":{"template":"ABC"}}
	]`)
	out, err := NormalizeRuleActions(raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), upper) || strings.Count(string(out), lower) != 3 || !strings.Contains(string(out), `"ABC"`) {
		t.Fatalf("normalized actions = %s", out)
	}
	branches, err := NormalizeRuleBranches(json.RawMessage(`[{"type":"if","actions":[{"action":"run_task","params":{"schedule_id":"`+upper+`"}}]}]`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(branches), lower) {
		t.Fatalf("normalized branches = %s", branches)
	}
}
