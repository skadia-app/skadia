package database

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRewriteGearRefs(t *testing.T) {
	const from, to = "aaaaaaaa-0000-0000-0000-000000000001", "bbbbbbbb-0000-0000-0000-000000000002"
	cases := []struct {
		name, in, want string
		changed        bool
	}{
		{"single condition", `[{"field":"gear_id","op":"eq","value":"` + strings.ToUpper(from) + `"}]`,
			`[{"field":"gear_id","op":"eq","value":"` + to + `"}]`, true},
		{"list keeps one kept id", `[{"field":"gear_id","op":"in","value":["` + to + `","` + from + `","c"]}]`,
			`[{"field":"gear_id","op":"in","value":["` + to + `","c"]}]`, true},
		{"branch condition and set_gear",
			`[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"gear_id","op":"eq","value":"` + from + `"}]}],` +
				`"actions":[{"action":"set_gear","params":{"gear_id":"` + from + `"}}]}]`,
			`[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"gear_id","op":"eq","value":"` + to + `"}]}],` +
				`"actions":[{"action":"set_gear","params":{"gear_id":"` + to + `"}}]}]`, true},
		{"other fields untouched", `[{"field":"name","op":"eq","value":"` + from + `"},{"action":"add_tag","params":{"tag_id":"` + from + `"}}]`,
			`[{"field":"name","op":"eq","value":"` + from + `"},{"action":"add_tag","params":{"tag_id":"` + from + `"}}]`, false},
		{"numbers keep their text", `[{"field":"gear_id","op":"eq","value":"` + from + `"},{"field":"distance_m","op":"gt","value":12345678901234567890}]`,
			`[{"field":"gear_id","op":"eq","value":"` + to + `"},{"field":"distance_m","op":"gt","value":12345678901234567890}]`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, err := decodeRuleJSON(json.RawMessage(c.in))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if changed := rewriteGearRefs(v, from, to); changed != c.changed {
				t.Errorf("changed = %v, want %v", changed, c.changed)
			}
			got, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			var gotV, wantV any
			if err := json.Unmarshal(got, &gotV); err != nil {
				t.Fatalf("decode result %s: %v", got, err)
			}
			if err := json.Unmarshal([]byte(c.want), &wantV); err != nil {
				t.Fatalf("decode want: %v", err)
			}
			if !reflect.DeepEqual(gotV, wantV) || !strings.Contains(string(got), "12345678901234567890") && strings.Contains(c.in, "12345678901234567890") {
				t.Errorf("rewrite = %s, want %s", got, c.want)
			}
		})
	}
	if v, err := decodeRuleJSON(json.RawMessage(`null`)); err != nil || v != nil {
		t.Errorf("decode null = %v, %v; want nil, nil", v, err)
	}
}

func gearMergeCreateRule(t *testing.T, db *DB, userID string, create model.AutomationRuleCreate) *model.AutomationRule {
	t.Helper()
	r, err := db.CreateRule(t.Context(), userID, &create)
	if err != nil {
		t.Fatalf("create rule %q: %v", create.Name, err)
	}
	return r
}

func gearMergeLoadRule(t *testing.T, db *DB, id string) *model.AutomationRule {
	t.Helper()
	r, err := scanRule(db.Pool.QueryRow(t.Context(), `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id = $1`, id))
	if err != nil || r == nil {
		t.Fatalf("load rule %s: %v", id, err)
	}
	return r
}

func gearMergeRuleText(r *model.AutomationRule) string {
	return string(r.Conditions) + string(r.ConditionGroups) + string(r.Actions) + string(r.Branches)
}

// gearMergeConfirmDelivery confirms delivery of a usage rule and remembers
// a delivered match of gearID under the signature of branch.
func gearMergeConfirmDelivery(t *testing.T, db *DB, userID string, r *model.AutomationRule, gearID string, branch int) {
	t.Helper()
	if err := db.SetGearDelivery(t.Context(), userID, r.ID, true, GearDefinitionDigest(*r)); err != nil {
		t.Fatalf("confirm delivery of %q: %v", r.Name, err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO gear_rule_action_state (user_id, rule_id, gear_id, last_signature) VALUES ($1, $2, $3, $4)`,
		userID, r.ID, gearID, gearUsageSignature(*r, branch)); err != nil {
		t.Fatalf("remember match: %v", err)
	}
}

// TestMergeGearMovesRuleReferences checks that automation rules and pending
// import registrations naming the duplicate refer to the kept item after the
// merge, and that remembered matches carry over so a confirmed rewritten rule
// does not deliver them again.
func TestMergeGearMovesRuleReferences(t *testing.T) {
	db, userID := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()
	primary := gearMergeCreateGear(t, db, userID, "Trekking bike")
	secondary := gearMergeCreateGear(t, db, userID, "Trekking bike (copy)")
	spare := gearMergeCreateGear(t, db, userID, "Spare bike")
	notify := func(text string) string { return `[{"action":"notify","params":{"template":"` + text + `"}}]` }

	usageRule := gearMergeCreateRule(t, db, userID, model.AutomationRuleCreate{
		Name: "Chain check", TriggerEvent: "on_gear_usage_update",
		Conditions: json.RawMessage(`[{"field":"gear_id","op":"eq","value":"` + secondary + `"},` +
			`{"field":"gear_total_distance_m","op":"gte","value":1000}]`),
		Actions: json.RawMessage(notify("Check the chain")),
	})
	branchRule := gearMergeCreateRule(t, db, userID, model.AutomationRuleCreate{
		Name: "Service steps", TriggerEvent: "on_gear_usage_update",
		Branches: json.RawMessage(`[{"type":"if","condition_groups":[{"logic":"and","conditions":[` +
			`{"field":"gear_id","op":"eq","value":"` + secondary + `"},{"field":"gear_total_activities","op":"gte","value":2}]}],` +
			`"actions":` + notify("Second") + `},{"type":"else","actions":` + notify("First") + `}]`),
	})
	importRule := gearMergeCreateRule(t, db, userID, model.AutomationRuleCreate{
		Name: "Commute gear", TriggerEvent: "on_import",
		Branches: json.RawMessage(`[{"type":"if","condition_groups":[{"logic":"and","conditions":[` +
			`{"field":"gear_id","op":"in","value":["` + secondary + `","` + spare + `"]}]}],` +
			`"actions":[{"action":"set_gear","params":{"gear_id":"` + spare + `"}}]},` +
			`{"type":"else","actions":[{"action":"set_gear","params":{"gear_id":"` + secondary + `"}}]}]`),
	})
	// Names the duplicate only in its message text.
	templateRule := gearMergeCreateRule(t, db, userID, model.AutomationRuleCreate{
		Name: "Spare reminder", TriggerEvent: "on_gear_usage_update",
		Conditions: json.RawMessage(`[{"field":"gear_id","op":"eq","value":"` + spare + `"}]`),
		Actions:    json.RawMessage(notify("Formerly " + secondary)),
	})
	foreignRule := gearMergeInsert(t, db, `
		INSERT INTO automation_rules (user_id, name, trigger_event, conditions, actions)
		VALUES ($1, 'Other', 'on_import',
		        jsonb_build_array(jsonb_build_object('field', 'gear_id', 'op', 'eq', 'value', $2::text)),
		        '[]'::jsonb)
		RETURNING id`, other, secondary)

	gearMergeConfirmDelivery(t, db, userID, usageRule, secondary, -1)
	gearMergeConfirmDelivery(t, db, userID, branchRule, secondary, 0)

	act := gearMergeActivity(t, db, userID)
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET rule_pending_gear_ids = ARRAY[$2::uuid, $3::uuid] WHERE id = $1`,
		act, primary, secondary); err != nil {
		t.Fatalf("set pending registrations: %v", err)
	}
	templateBefore := gearMergeLoadRule(t, db, templateRule.ID)

	result, err := db.runGearMerge(ctx, userID, primary, secondary, acceptGearMerge)
	if err != nil {
		t.Fatalf("MergeGear: %v", err)
	}

	for _, id := range []string{usageRule.ID, branchRule.ID, importRule.ID} {
		got := gearMergeLoadRule(t, db, id)
		if text := gearMergeRuleText(got); strings.Contains(text, secondary) || !strings.Contains(text, primary) {
			t.Errorf("rule %q = %s, want the kept item instead of the duplicate", got.Name, text)
		}
		if got.Version != 2 {
			t.Errorf("rule %q version = %d, want 2", got.Name, got.Version)
		}
	}
	if got := gearMergeRuleText(gearMergeLoadRule(t, db, importRule.ID)); strings.Count(got, primary) != 2 || !strings.Contains(got, spare) {
		t.Errorf("import rule = %s, want the kept item in the list and in the action next to the spare item", got)
	}

	// Changing a rule's definition revokes its confirmed delivery; the merge
	// reports those rules and carries the remembered matches over.
	want := []GearMergeRuleRef{{ID: usageRule.ID, Name: usageRule.Name}, {ID: branchRule.ID, Name: branchRule.Name}}
	slices.SortFunc(want, func(a, b GearMergeRuleRef) int { return strings.Compare(a.ID, b.ID) })
	if !reflect.DeepEqual(result.RevokedDeliveryRules, want) {
		t.Errorf("revoked delivery = %v, want %v", result.RevokedDeliveryRules, want)
	}
	for _, c := range []struct {
		rule   *model.AutomationRule
		branch int
	}{{usageRule, -1}, {branchRule, 0}} {
		after := gearMergeLoadRule(t, db, c.rule.ID)
		if after.DeliveryEnabled {
			t.Errorf("rule %q kept its confirmed delivery", after.Name)
		}
		var signature string
		if err := db.Pool.QueryRow(ctx, `SELECT last_signature FROM gear_rule_action_state WHERE rule_id = $1 AND gear_id = $2`,
			c.rule.ID, primary).Scan(&signature); err != nil {
			t.Fatalf("remembered match of %q after merge: %v", after.Name, err)
		}
		if want := gearUsageSignature(*after, c.branch); signature != want {
			t.Errorf("rule %q remembered signature = %q, want %q", after.Name, signature, want)
		}
	}

	templateAfter := gearMergeLoadRule(t, db, templateRule.ID)
	if templateAfter.Version != templateBefore.Version || gearMergeRuleText(templateAfter) != gearMergeRuleText(templateBefore) {
		t.Errorf("rule naming the duplicate only in text changed: version %d -> %d, %s",
			templateBefore.Version, templateAfter.Version, gearMergeRuleText(templateAfter))
	}
	if got := gearMergeRuleText(gearMergeLoadRule(t, db, foreignRule)); !strings.Contains(got, secondary) {
		t.Errorf("another account's rule was rewritten: %s", got)
	}

	var pending []string
	if err := db.Pool.QueryRow(ctx, `SELECT rule_pending_gear_ids::text[] FROM activities WHERE id = $1`, act).Scan(&pending); err != nil {
		t.Fatalf("read pending registrations: %v", err)
	}
	if !reflect.DeepEqual(pending, []string{primary}) {
		t.Errorf("pending registrations = %v, want [%s]", pending, primary)
	}
}

// TestMergeGearRejectsRuleConflicts covers rules that cannot simply point at
// the kept item: the merge is rejected, names the rule and changes nothing.
func TestMergeGearRejectsRuleConflicts(t *testing.T) {
	cases := []struct {
		name    string
		trigger string
		rule    func(primary, secondary string) string // conditions
		setup   func(t *testing.T, db *DB, primary string)
	}{
		{"names both items", "on_import", func(primary, secondary string) string {
			return `[{"field":"gear_id","op":"in","value":["` + primary + `","` + secondary + `"]}]`
		}, nil},
		{"excludes the duplicate", "on_import", func(_, secondary string) string {
			return `[{"field":"gear_id","op":"neq","value":"` + secondary + `"}]`
		}, nil},
		{"kept item retired", "on_gear_usage_update", func(_, secondary string) string {
			return `[{"field":"gear_id","op":"eq","value":"` + secondary + `"}]`
		}, func(t *testing.T, db *DB, primary string) {
			if _, err := db.Pool.Exec(t.Context(), `UPDATE gear SET is_retired = true, status = 'retired' WHERE id = $1`, primary); err != nil {
				t.Fatalf("retire kept item: %v", err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, userID := gearTestDB(t)
			primary := gearMergeCreateGear(t, db, userID, "Road bike")
			secondary := gearMergeCreateGear(t, db, userID, "Road bike (copy)")
			r := gearMergeCreateRule(t, db, userID, model.AutomationRuleCreate{
				Name: "Rule " + c.name, TriggerEvent: c.trigger,
				Conditions: json.RawMessage(c.rule(primary, secondary)),
				Actions:    json.RawMessage(`[{"action":"notify","params":{"template":"Hello"}}]`),
			})
			if c.setup != nil {
				c.setup(t, db, primary)
			}
			err := mergeGearNow(t.Context(), db, userID, primary, secondary)
			conflict, ok := errors.AsType[*GearMergeConflict](err)
			if !ok || conflict.Reason != GearMergeConflictRules {
				t.Fatalf("MergeGear = %v, want a rules conflict", err)
			}
			if want := []GearMergeRuleRef{{ID: r.ID, Name: r.Name}}; !reflect.DeepEqual(conflict.Rules, want) {
				t.Errorf("conflicting rules = %v, want %v", conflict.Rules, want)
			}
			if !gearMergeRowExists(t, db, `SELECT FROM gear WHERE id = $1`, secondary) {
				t.Error("duplicate was deleted by a rejected merge")
			}
			if got := gearMergeLoadRule(t, db, r.ID); got.Version != r.Version {
				t.Errorf("rule version = %d, want %d", got.Version, r.Version)
			}
		})
	}
}
