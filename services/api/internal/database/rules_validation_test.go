package database

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestValidateAutomationRuleJSONRejectsInvalidSportTuple(t *testing.T) {
	err := validateAutomationRuleJSON(rules.SportTaxonomyRuleJSON{
		Conditions: json.RawMessage(`[{"field":"sport_tuple","op":"in","value":[{"sport_type":"running","sub_type":"mountain"}]}]`),
	})
	if err == nil || !strings.Contains(err.Error(), "sub_type") {
		t.Fatalf("error = %v, want sub_type rejection", err)
	}
}

func TestReadonlySyncRuleTypeIncludesIndoor(t *testing.T) {
	for _, systemType := range []string{"electric_sync", "indoor_sync", "virtual_sync"} {
		t.Run(systemType, func(t *testing.T) {
			if !isReadonlySyncRuleType(&systemType) {
				t.Fatalf("%s should be read-only", systemType)
			}
		})
	}
	roundTrip := "round_trip"
	if isReadonlySyncRuleType(&roundTrip) {
		t.Fatal("round_trip must remain editable/backfillable")
	}
}

func TestCreateRuleRejectsInvalidSportTupleJSON(t *testing.T) {
	db, userID := ruleValidationDB(t)
	_, err := db.CreateRule(context.Background(), userID, &model.AutomationRuleCreate{
		Name:       "Invalid Tuple",
		Conditions: json.RawMessage(`[{"field":"sport_tuple","op":"in","value":[{"sport_type":"running","sub_type":"mountain"}]}]`),
		Actions:    json.RawMessage(`[]`),
	})
	if err == nil || !strings.Contains(err.Error(), "validate rule") || !strings.Contains(err.Error(), "sub_type") {
		t.Fatalf("error = %v, want validate rule sub_type rejection", err)
	}
}

func TestUpdateRuleRejectsPartialMixedSportTupleAndLegacyList(t *testing.T) {
	db, userID := ruleValidationDB(t)
	rule, err := db.CreateRule(context.Background(), userID, &model.AutomationRuleCreate{
		Name:       "Legacy",
		Conditions: json.RawMessage(`[{"field":"sport_type","op":"in","value":["running"]}]`),
		Actions:    json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	groups := json.RawMessage(`[{"logic":"and","conditions":[{"field":"sport_tuple","op":"in","value":[{"sport_type":"cycling"}]}]}]`)
	_, err = db.UpdateRule(context.Background(), rule.ID, userID, &model.AutomationRuleUpdate{ConditionGroups: &groups})
	if err == nil || !strings.Contains(err.Error(), "mixed sport_type in and sport_tuple in") {
		t.Fatalf("error = %v, want mixed-shape rejection", err)
	}
}

func TestUpdateRuleRejectsPartialMixedLegacyListAndSportTuple(t *testing.T) {
	db, userID := ruleValidationDB(t)
	rule, err := db.CreateRule(context.Background(), userID, &model.AutomationRuleCreate{
		Name:       "Tuple",
		Conditions: json.RawMessage(`[]`),
		ConditionGroups: json.RawMessage(`[
			{"logic":"and","conditions":[{"field":"sport_tuple","op":"in","value":[{"sport_type":"cycling"}]}]}
		]`),
		Actions: json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	conditions := json.RawMessage(`[{"field":"sport_type","op":"in","value":["running"]}]`)
	_, err = db.UpdateRule(context.Background(), rule.ID, userID, &model.AutomationRuleUpdate{Conditions: &conditions})
	if err == nil || !strings.Contains(err.Error(), "mixed sport_type in and sport_tuple in") {
		t.Fatalf("error = %v, want mixed-shape rejection", err)
	}
}

func TestUpdateRuleRejectsIndoorSyncRule(t *testing.T) {
	db, userID := ruleValidationDB(t)
	ctx := context.Background()
	var ruleID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO automation_rules (user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions)
		VALUES ($1, 'Indoor', true, 'indoor_sync', true, -100, '[]'::jsonb, 'and', '[]'::jsonb)
		RETURNING id`, userID).Scan(&ruleID); err != nil {
		t.Fatalf("insert indoor sync rule: %v", err)
	}
	active := false
	_, err := db.UpdateRule(ctx, ruleID, userID, &model.AutomationRuleUpdate{IsActive: &active})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("error = %v, want read-only rejection", err)
	}
}

func TestListRulesUsesSystemTagCountsForReadonlySyncRules(t *testing.T) {
	db, userID := ruleValidationDB(t)
	ctx := context.Background()

	for _, row := range []struct {
		name       string
		systemCode string
		systemType string
		count      int
	}{
		{name: systemTagNameForModifier("is_electric"), systemCode: "is_electric", systemType: "electric_sync", count: 1},
		{name: systemTagNameForModifier("is_indoor"), systemCode: "is_indoor", systemType: "indoor_sync", count: 2},
		{name: systemTagNameForModifier("is_virtual"), systemCode: "is_virtual", systemType: "virtual_sync", count: 3},
	} {
		if _, err := db.Pool.Exec(ctx, `
			WITH tag AS (
				INSERT INTO tags (user_id, name, color, text_color, category, is_system, system_code)
				VALUES ($1, $2, '#111111', '#ffffff', 'system', true, $3)
				ON CONFLICT (user_id, name) DO UPDATE SET is_system = true, system_code = EXCLUDED.system_code
				RETURNING id
			), added AS (
				INSERT INTO activities (user_id, sport_type, started_at)
				SELECT $1, 'cycling', '2026-05-01Z'::timestamptz + n * interval '1 day' FROM generate_series(1, $4::int) n
				RETURNING id
			)
			INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT added.id, tag.id, 'auto' FROM added, tag
		`, userID, row.name, row.systemCode, row.count); err != nil {
			t.Fatalf("insert tag %s: %v", row.name, err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO automation_rules (user_id, name, is_system, system_type, is_active, priority, conditions, conditions_logic, actions, times_applied)
			VALUES ($1, $2, true, $3, true, -100, '[]'::jsonb, 'and', '[]'::jsonb, 0)
		`, userID, row.name, row.systemType); err != nil {
			t.Fatalf("insert rule %s: %v", row.systemType, err)
		}
	}

	rules, err := db.ListRulesWithCounts(ctx, userID)
	if err != nil {
		t.Fatalf("ListRulesWithCounts: %v", err)
	}
	got := map[string]int{}
	for _, rule := range rules {
		if rule.SystemType != nil {
			got[*rule.SystemType] = rule.TimesApplied
		}
	}
	for systemType, want := range map[string]int{
		"electric_sync": 1,
		"indoor_sync":   2,
		"virtual_sync":  3,
	} {
		if got[systemType] != want {
			t.Fatalf("%s times_applied = %d, want %d (all counts: %#v)", systemType, got[systemType], want, got)
		}
	}

	// The evaluation of rules does not need the numbers and does not pay for them.
	rules, err = db.ListRules(ctx, userID)
	if err != nil {
		t.Fatalf("ListRules: %v", err)
	}
	for _, rule := range rules {
		if rule.TimesApplied != 0 {
			t.Errorf("ListRules: %s has times_applied %d, want the stored 0", rule.Name, rule.TimesApplied)
		}
	}
}

func ruleValidationDB(t *testing.T) (*DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "rule-validation-"+userID[:8], "rule-validation-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &DB{Pool: pool}, userID
}

func TestCreateRuleDoesNotConflictWithUncodedModifierNamedTags(t *testing.T) {
	db, userID := ruleValidationDB(t)
	ctx := context.Background()

	// 1. Custom tag named "Indoor" (is_system=false, system_code=NULL).
	customIndoor, err := db.CreateTag(ctx, userID, "Indoor", "#3B82F6", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag custom Indoor: %v", err)
	}
	// 2. Uncoded is_system=true tag named "E-Bike" (system_code=NULL).
	var uncodedEBikeID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, is_system, category, system_code)
		VALUES ($1, 'E-Bike', '#F59E0B', '#FFFFFF', true, 'system', NULL)
		RETURNING id::text`, userID,
	).Scan(&uncodedEBikeID); err != nil {
		t.Fatalf("insert uncoded E-Bike tag: %v", err)
	}
	// 3. Real coded system tag for is_indoor (disambiguated name, system_code='is_indoor').
	codedIndoorID, _, err := EnsureSystemTagTx(ctx, db.Pool, userID, "is_indoor", "Indoor", "#3B82F6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_indoor: %v", err)
	}

	// Uncoded custom "Indoor" + set_indoor=false must NOT conflict.
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Custom Indoor Allowed",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions: json.RawMessage(`[
			{"action":"set_indoor","params":{"indoor":false}},
			{"action":"add_tag","params":{"tag_id":"` + customIndoor.ID + `"}}
		]`),
	}); err != nil {
		t.Fatalf("custom Indoor tag unexpectedly conflicted with set_indoor=false: %v", err)
	}

	// Uncoded is_system=true "E-Bike" (system_code=NULL) + set_electric=false must NOT conflict.
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Uncoded System EBike Allowed",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`),
		ConditionsLogic: "and",
		Actions: json.RawMessage(`[
			{"action":"set_sport_type","params":{"sport_type":"cycling"}},
			{"action":"set_electric","params":{"electric":false}},
			{"action":"add_tag","params":{"tag_id":"` + uncodedEBikeID + `"}}
		]`),
	}); err != nil {
		t.Fatalf("uncoded system E-Bike tag unexpectedly conflicted with set_electric=false: %v", err)
	}

	// Real coded system tag (system_code='is_indoor') + set_indoor=false MUST conflict.
	_, err = db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Coded System Indoor Conflict",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions: json.RawMessage(`[
			{"action":"set_indoor","params":{"indoor":false}},
			{"action":"add_tag","params":{"tag_id":"` + codedIndoorID + `"}}
		]`),
	})
	ve, ok := errors.AsType[*rules.ValidationError](err)
	if !ok || ve.Code != "action_conflicts_tag" {
		t.Fatalf("coded system Indoor tag err = %v, want action_conflicts_tag", err)
	}
}
