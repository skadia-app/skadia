package automation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func insertTagConditionActivity(t *testing.T, db *database.DB, ctx context.Context, userID, sportType string) string {
	t.Helper()
	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		SportType: sportType,
		StartedAt: time.Now().UTC().Truncate(time.Second),
		EndedAt:   time.Now().UTC().Truncate(time.Second).Add(30 * time.Minute),
		FileHash:  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}
	return act.ID
}

func TestTagConditionPreservesMatchAfterTagRename(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertAutomationTestUser(t, db, ctx)

	condTag, err := db.CreateTag(ctx, userID, "BeforeRename", "#22C55E", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag condTag: %v", err)
	}
	outTagA, err := db.CreateTag(ctx, userID, "MatchedHasTag", "#3B82F6", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag outTagA: %v", err)
	}
	outTagB, err := db.CreateTag(ctx, userID, "MatchedTagsContains", "#EC4899", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag outTagB: %v", err)
	}

	actID := insertTagConditionActivity(t, db, ctx, userID, "running")
	if _, err := db.AssignActivitiesToTag(ctx, condTag.ID, userID, []string{actID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}

	ruleHasTag, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Match has_tag by UUID",
		Priority:        1,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(`[{"field":"has_tag","op":"eq","value":"` + condTag.ID + `"}]`),
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + outTagA.ID + `"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule has_tag: %v", err)
	}
	ruleTagsContains, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Match tags contains by UUID",
		Priority:        2,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(`[{"field":"tags","op":"contains","value":"` + strings.ToUpper(condTag.ID) + `"}]`),
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + outTagB.ID + `"}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule tags: %v", err)
	}

	if _, err := db.UpdateTag(ctx, condTag.ID, userID, "AfterRename", "#22C55E", "#FFFFFF", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
		t.Fatalf("UpdateTag rename: %v", err)
	}

	input, err := db.GetOwnedRuleInput(ctx, userID, actID)
	if err != nil {
		t.Fatalf("GetOwnedRuleInput: %v", err)
	}
	tagIDs, _ := input["tag_ids"].([]string)
	tagNames, _ := input["tags"].([]string)
	if len(tagIDs) != 1 || tagIDs[0] != strings.ToLower(condTag.ID) {
		t.Fatalf("tag_ids = %#v, want [%s]", tagIDs, strings.ToLower(condTag.ID))
	}
	if len(tagNames) != 1 || tagNames[0] != "AfterRename" {
		t.Fatalf("tags = %#v, want [AfterRename]", tagNames)
	}

	changed, err := ApplyRulesToActivity(ctx, db, actID, userID, []model.AutomationRule{*ruleHasTag, *ruleTagsContains}, Manual)
	if err != nil {
		t.Fatalf("ApplyRulesToActivity: %v", err)
	}
	if !changed {
		t.Fatal("expected rules referencing renamed tag UUID to match and mutate activity")
	}

	rows, err := pool.Query(ctx, `SELECT t.name FROM activity_tags at JOIN tags t ON t.id = at.tag_id WHERE at.activity_id = $1`, actID)
	if err != nil {
		t.Fatalf("load assigned tags: %v", err)
	}
	gotNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("load assigned tags: %v", err)
	}
	for _, want := range []string{"AfterRename", "MatchedHasTag", "MatchedTagsContains"} {
		if !slices.Contains(gotNames, want) {
			t.Fatalf("assigned tags = %v, missing %q", gotNames, want)
		}
	}
}

func TestTagConditionInvalidReferenceSkipsAndWarns(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	owner := insertAutomationTestUser(t, db, ctx)
	other := insertAutomationTestUser(t, db, ctx)
	foreignTag, err := db.CreateTag(ctx, other, "ForeignTag", "#111111", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag foreign: %v", err)
	}
	ownTag, err := db.CreateTag(ctx, owner, "OwnTag", "#222222", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag own: %v", err)
	}
	missingTagID := uuid.NewString()
	actID := insertTagConditionActivity(t, db, ctx, owner, "cycling")

	for _, tc := range []struct {
		name  string
		field string
		op    string
		id    string
	}{
		{"foreign_has_tag", "has_tag", "neq", foreignTag.ID},
		{"missing_has_tag", "has_tag", "eq", missingTagID},
		{"foreign_tags", "tags", "not_contains", foreignTag.ID},
		{"missing_tags", "tags", "contains", missingTagID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := model.AutomationRule{
				ID:              uuid.NewString(),
				UserID:          owner,
				Name:            tc.name,
				IsActive:        true,
				TriggerEvent:    "on_enrichment_complete",
				ConditionsLogic: "and",
				Conditions:      json.RawMessage(`[{"field":"` + tc.field + `","op":"` + tc.op + `","value":"` + tc.id + `"}]`),
				Actions:         json.RawMessage(`[{"action":"set_field","params":{"field":"hide_map","value":true}}]`),
				CreatedAt:       time.Now().UTC().Add(-time.Hour),
			}
			err := database.ValidateRuleTargets(ctx, pool, owner, r)
			if !errors.Is(err, database.ErrRuleReference) {
				t.Fatalf("ValidateRuleTargets err = %v, want ErrRuleReference", err)
			}
			ve, ok := errors.AsType[*rules.ValidationError](err)
			if !ok || ve.Code != "invalid_reference" {
				t.Fatalf("ValidationError = %#v, want Code=invalid_reference", ve)
			}

			changed, err := ApplyRulesToActivity(ctx, db, actID, owner, []model.AutomationRule{r}, Manual)
			if err != nil {
				t.Fatalf("ApplyRulesToActivity: %v", err)
			}
			if changed {
				t.Fatal("invalid tag reference must be skipped, not applied")
			}
		})
	}

	// Deleting a tag referenced by a saved rule marks last_warning_code = 'invalid_reference'
	// and causes SimulateSavedRules to report skipped/invalid_reference.
	savedRule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name:            "Deleted tag reference",
		Priority:        1,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(`[{"field":"has_tag","op":"neq","value":"` + ownTag.ID + `"}]`),
		Actions:         json.RawMessage(`[{"action":"set_field","params":{"field":"hide_map","value":true}}]`),
	})
	if err != nil {
		t.Fatalf("CreateRule savedRule: %v", err)
	}
	if err := db.DeleteTag(ctx, ownTag.ID, owner); err != nil {
		t.Fatalf("DeleteTag: %v", err)
	}
	var warnCode *string
	if err := pool.QueryRow(ctx, `SELECT last_warning_code FROM automation_rules WHERE id = $1`, savedRule.ID).Scan(&warnCode); err != nil {
		t.Fatalf("query last_warning_code: %v", err)
	}
	if warnCode == nil || *warnCode != "invalid_reference" {
		t.Fatalf("last_warning_code = %v, want invalid_reference", warnCode)
	}

	sim, err := SimulateSavedRules(ctx, db, owner, savedRule.ID, true, 0, 50)
	if err != nil {
		t.Fatalf("SimulateSavedRules: %v", err)
	}
	comp, ok := sim["comparison"].(comparison)
	if !ok || comp.Skipped != 1 || len(comp.Items) != 1 || len(comp.Items[0].After.Reasons) == 0 || comp.Items[0].After.Reasons[0] != "invalid_reference" {
		t.Fatalf("comparison = %#v, want 1 skipped item with invalid_reference", sim["comparison"])
	}
}

func TestWeatherTagConditionOnImportTriggersFieldTriggerWarning(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertAutomationTestUser(t, db, ctx)

	var weatherTagID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, is_system, system_code, category)
		VALUES ($1, 'Regen', '#0EA5E9', true, 'weather_rain', 'weather')
		RETURNING id::text`, userID).Scan(&weatherTagID); err != nil {
		t.Fatalf("insert weather tag: %v", err)
	}

	for _, tc := range []struct {
		field string
		op    string
	}{
		{"has_tag", "eq"},
		{"tags", "contains"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			r := model.AutomationRule{
				ID:              uuid.NewString(),
				UserID:          userID,
				Name:            "Weather on_import",
				IsActive:        true,
				TriggerEvent:    "on_import",
				ConditionsLogic: "and",
				Conditions:      json.RawMessage(`[{"field":"` + tc.field + `","op":"` + tc.op + `","value":"` + weatherTagID + `"}]`),
				Actions:         json.RawMessage(`[{"action":"set_field","params":{"field":"hide_map","value":true}}]`),
			}
			err := database.ValidateRuleTargets(ctx, pool, userID, r)
			if !errors.Is(err, database.ErrRuleReference) {
				t.Fatalf("ValidateRuleTargets err = %v, want ErrRuleReference", err)
			}
			ve, ok := errors.AsType[*rules.ValidationError](err)
			if !ok || ve.Code != "field_trigger" || ve.Path != "conditions[0].value" {
				t.Fatalf("ValidationError = %#v, want Path=conditions[0].value Code=field_trigger", ve)
			}

			r.TriggerEvent = "on_enrichment_complete"
			if err := database.ValidateRuleTargets(ctx, pool, userID, r); err != nil {
				t.Fatalf("on_enrichment_complete with weather tag returned unexpected err: %v", err)
			}
		})
	}

	// An existing saved on_import rule referencing a weather system tag UUID is
	// surfaced as field_trigger in SimulateSavedRules.
	var savedRuleID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO automation_rules (user_id, name, is_active, trigger_event, conditions_logic, conditions, actions)
		VALUES ($1, 'Saved weather on_import', true, 'on_import', 'and',
			('[{"field":"has_tag","op":"eq","value":"' || $2 || '"}]')::jsonb,
			'[{"action":"set_field","params":{"field":"hide_map","value":true}}]'::jsonb)
		RETURNING id::text`, userID, weatherTagID).Scan(&savedRuleID); err != nil {
		t.Fatalf("insert saved rule: %v", err)
	}
	_ = insertTagConditionActivity(t, db, ctx, userID, "running")

	sim, err := SimulateSavedRules(ctx, db, userID, savedRuleID, true, 0, 50)
	if err != nil {
		t.Fatalf("SimulateSavedRules: %v", err)
	}
	comp, ok := sim["comparison"].(comparison)
	if !ok || comp.Skipped != 1 || len(comp.Items) != 1 || len(comp.Items[0].After.Reasons) == 0 || comp.Items[0].After.Reasons[0] != "field_trigger" {
		t.Fatalf("comparison = %#v, want 1 skipped item with field_trigger", sim["comparison"])
	}
}

func TestSimulateSavedRulesCompareReadonlyTagConditionsNoDiff(t *testing.T) {
	owner := testdb.Open(t)
	roDSN := testdb.ReadonlyDSN(t)
	ctx := context.Background()

	db := &database.DB{Pool: owner}
	if err := db.OpenReadonly(ctx, roDSN); err != nil {
		t.Fatalf("OpenReadonly: %v", err)
	}
	t.Cleanup(db.ReadonlyPool.Close)

	userID := insertAutomationTestUser(t, db, ctx)
	tagAlpha, err := db.CreateTag(ctx, userID, "Alpha", "#10B981", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag Alpha: %v", err)
	}
	tagBeta, err := db.CreateTag(ctx, userID, "Beta", "#F59E0B", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag Beta: %v", err)
	}
	tagResult, err := db.CreateTag(ctx, userID, "Result", "#6366F1", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag Result: %v", err)
	}

	actAlpha := insertTagConditionActivity(t, db, ctx, userID, "running")
	actBeta := insertTagConditionActivity(t, db, ctx, userID, "cycling")
	if _, err := db.AssignActivitiesToTag(ctx, tagAlpha.ID, userID, []string{actAlpha}); err != nil {
		t.Fatalf("AssignActivitiesToTag Alpha: %v", err)
	}
	if _, err := db.AssignActivitiesToTag(ctx, tagBeta.ID, userID, []string{actBeta}); err != nil {
		t.Fatalf("AssignActivitiesToTag Beta: %v", err)
	}

	// Flat conditions (has_tag eq + neq)
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Flat has_tag",
		Priority:        1,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(`[{"field":"has_tag","op":"eq","value":"` + tagAlpha.ID + `"},{"field":"has_tag","op":"neq","value":"` + tagBeta.ID + `"}]`),
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tagResult.ID + `"}}]`),
	}); err != nil {
		t.Fatalf("CreateRule flat: %v", err)
	}
	// Condition groups (tags contains + not_contains)
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Grouped tags",
		Priority:        2,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		ConditionGroups: json.RawMessage(`[{"logic":"and","conditions":[{"field":"tags","op":"contains","value":"` + tagAlpha.ID + `"},{"field":"tags","op":"not_contains","value":"` + tagBeta.ID + `"}]}]`),
		Actions:         json.RawMessage(`[{"action":"set_field","params":{"field":"hide_map","value":true}}]`),
	}); err != nil {
		t.Fatalf("CreateRule groups: %v", err)
	}
	// Branches (if / else_if / else)
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:         "Branched tag rules",
		Priority:     3,
		TriggerEvent: "on_enrichment_complete",
		Branches: json.RawMessage(`[
			{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_tag","op":"eq","value":"` + tagAlpha.ID + `"}]}],"actions":[{"action":"set_field","params":{"field":"exclude_from_stats","value":true}}]},
			{"type":"else_if","condition_groups":[{"logic":"and","conditions":[{"field":"tags","op":"contains","value":"` + tagBeta.ID + `"}]}],"actions":[{"action":"set_field","params":{"field":"hide_map","value":true}}]},
			{"type":"else","condition_groups":[],"actions":[{"action":"notify","params":{"template":"fallback"}}]}
		]`),
	}); err != nil {
		t.Fatalf("CreateRule branches: %v", err)
	}

	assertNoCompareDiff := func(t *testing.T) {
		t.Helper()
		sim, err := SimulateSavedRules(ctx, db, userID, "", true, 0, 50)
		if err != nil {
			t.Fatalf("SimulateSavedRules(compare=true): %v", err)
		}
		if got, _ := sim["total_matches"].(int); got != 2 {
			t.Fatalf("total_matches = %v, want 2", sim["total_matches"])
		}
		comp, ok := sim["comparison"].(comparison)
		if !ok {
			t.Fatalf("comparison type = %T, want comparison", sim["comparison"])
		}
		if comp.Added != 0 || comp.Removed != 0 || comp.Changed != 0 || comp.Skipped != 0 || len(comp.Items) != 0 {
			t.Fatalf("expected zero comparison diff under skadia_readonly, got %+v", comp)
		}
	}

	assertNoCompareDiff(t)

	// Renaming the referenced tag keeps compare=true parity without artificial diffs.
	if _, err := db.UpdateTag(ctx, tagAlpha.ID, userID, "AlphaRenamed", "#10B981", "#FFFFFF", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
		t.Fatalf("UpdateTag AlphaRenamed: %v", err)
	}
	assertNoCompareDiff(t)
}
