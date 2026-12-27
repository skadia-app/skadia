package migrations_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

const (
	ruleTagConditionsUUIDUpFile   = "000442_rule_tag_conditions_uuid.up.sql"
	ruleTagConditionsUUIDDownFile = "000442_rule_tag_conditions_uuid.down.sql"
)

func readRuleTagConditionsUUIDSQL(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func beginRuleTagConditionsUUIDTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return ctx, tx
}

func insertRuleTagConditionsUUIDUserTx(t *testing.T, ctx context.Context, tx pgx.Tx, prefix string) string {
	t.Helper()
	uid := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)
	`, uid, prefix+uid[:8], prefix+uid[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return uid
}

func TestMigration_RuleTagConditionsUUID_BackfillParityAndConversion(t *testing.T) {
	ctx, tx := beginRuleTagConditionsUUIDTx(t)
	upSQL := readRuleTagConditionsUUIDSQL(t, ruleTagConditionsUUIDUpFile)
	downSQL := readRuleTagConditionsUUIDSQL(t, ruleTagConditionsUUIDDownFile)

	userID := insertRuleTagConditionsUUIDUserTx(t, ctx, tx, "rtcu_u1_")
	otherUserID := insertRuleTagConditionsUUIDUserTx(t, ctx, tx, "rtcu_u2_")

	insertTag := func(uid, name, category string, isSystem bool, systemCode *string) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, system_code)
			VALUES ($1, $2, '#6366F1', '#FFFFFF', $3, $4, false, $5)
			RETURNING lower(id::text)
		`, uid, name, category, isSystem, systemCode).Scan(&id); err != nil {
			t.Fatalf("insert tag %q: %v", name, err)
		}
		return id
	}

	strPtr := func(s string) *string { return &s }

	alpenID := insertTag(userID, "Alpen", "custom", false, nil)
	kammID := insertTag(userID, "Kamm", "custom", false, nil)
	removedCustomID := insertTag(userID, "RemovedCustom", "custom", false, nil)
	frostSysID := insertTag(userID, "Frost", "system", true, strPtr("frost"))
	frostLowerID := insertTag(userID, "frost", "custom", false, nil)
	raceSysID := insertTag(userID, "Wettkampf", "system", true, strPtr("race"))
	manualSysID := insertTag(userID, "manuell", "system", true, strPtr("manual_entry"))
	ebikeSysID := insertTag(userID, "E-Bike", "system", true, strPtr("is_electric"))
	indoorSysID := insertTag(userID, "Indoor", "system", true, strPtr("is_indoor"))
	existingManualID := insertTag(userID, "ManualLink", "custom", false, nil)

	_ = insertTag(otherUserID, "ForeignOnly", "custom", false, nil)

	// Seed legacy array-only activities with modifier trigger sync AND tag-rename
	// guard enabled so the BEFORE/AFTER triggers do not normalize away the legacy
	// drifted rows before 000442 executes.
	if _, err := tx.Exec(ctx, `
		SELECT set_config('skadia.skip_system_modifier_tag_sync', 'true', true),
		       set_config('skadia.tag_rename_in_progress', 'true', true)
	`); err != nil {
		t.Fatalf("set seed trigger guards: %v", err)
	}

	actArrayOnly := uuid.NewString()
	actCaseVariants := uuid.NewString()
	actRemovalsAndIneligible := uuid.NewString()
	actEligibleEBike := uuid.NewString()
	actNoMatch := uuid.NewString()

	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, is_electric, is_indoor, started_at)
		VALUES
			($1, $6, 'legacy-array-only', 'running',
				ARRAY['Alpen', ' removedcustom ', 'kamm', 'ManualLink', ' Kamm ', 'Kamm', 'ForeignOnly', 'NonExistent']::text[],
				false, false, NOW()),
			($2, $6, 'case-variants', 'running',
				ARRAY['Frost', 'frost', 'FROST']::text[],
				false, false, NOW()),
			($3, $6, 'removals-and-ineligible', 'running',
				ARRAY['RemovedCustom', 'Wettkampf', 'manuell', 'E-Bike', 'Indoor']::text[],
				true, false, NOW()),
			($4, $6, 'eligible-ebike', 'cycling',
				ARRAY['E-Bike']::text[],
				true, false, NOW()),
			($5, $6, 'no-tags', 'running',
				ARRAY[]::text[],
				false, false, NOW())
	`, actArrayOnly, actCaseVariants, actRemovalsAndIneligible, actEligibleEBike, actNoMatch, userID); err != nil {
		t.Fatalf("insert activities: %v", err)
	}

	// Pre-existing manual junction on actArrayOnly must retain assigned_by='manual'.
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		VALUES ($1, $2, 'manual')
	`, actArrayOnly, existingManualID); err != nil {
		t.Fatalf("insert pre-existing manual junction: %v", err)
	}

	// Match a removed name by case and whitespace alongside valid and unresolved names.
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)
	`, actArrayOnly, removedCustomID); err != nil {
		t.Fatal(err)
	}
	// The second activity has only removed or ineligible names.
	for _, tagID := range []string{removedCustomID, raceSysID, manualSysID} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_tag_removals (activity_id, tag_id)
			VALUES ($1, $2)
		`, actRemovalsAndIneligible, tagID); err != nil {
			t.Fatalf("insert removal %s: %v", tagID, err)
		}
	}

	// Also seed an ineligible cycling activity with is_electric=false and stale 'E-Bike' in tags[].
	actCyclingFlagFalse := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, is_electric, started_at)
		VALUES ($1, $2, 'cycling-flag-false', 'cycling', ARRAY['E-Bike']::text[], false, NOW())
	`, actCyclingFlagFalse, userID); err != nil {
		t.Fatalf("insert actCyclingFlagFalse: %v", err)
	}

	if _, err := tx.Exec(ctx, `
		SELECT set_config('skadia.skip_system_modifier_tag_sync', 'false', true),
		       set_config('skadia.tag_rename_in_progress', 'false', true)
	`); err != nil {
		t.Fatalf("clear seed trigger guards: %v", err)
	}

	// Confirm the legacy drifted rows truly contain stale modifier tags with false flags before 000442 runs.
	var seededDrifted bool
	if err := tx.QueryRow(ctx, `
		SELECT ('E-Bike' = ANY(tags) AND 'Indoor' = ANY(tags) AND is_indoor = false AND sport_type = 'running')
		FROM activities WHERE id = $1
	`, actRemovalsAndIneligible).Scan(&seededDrifted); err != nil || !seededDrifted {
		t.Fatalf("expected legacy drifted row before 000442: drifted=%v err=%v", seededDrifted, err)
	}

	// Seed pre-migration name-based rules under user RLS context.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS: %v", err)
	}

	parityRuleID := uuid.NewString()
	mixedRuleID := uuid.NewString()
	upperUUID := strings.ToUpper(kammID)
	// An owned ID wins over a conflicting label. A UUID-shaped label
	// without a matching ID is still an ordinary legacy tag name.
	_ = insertTag(userID, upperUUID, "custom", false, nil)
	uuidLabel := strings.ToUpper(uuid.NewString())
	uuidLabelID := insertTag(userID, uuidLabel, "custom", false, nil)
	preParityConds := `[{"field":"has_tag","op":"eq","value":"Alpen"}]`
	preMixedConds := `[` +
		`{"field":"has_tag","op":"eq","value":"Frost"},` +
		`{"field":"has_tag","op":"eq","value":"frost"},` +
		`{"field":"has_tag","op":"eq","value":"FROST"},` +
		`{"field":"tags","op":"contains","value":"alpen"},` +
		`{"field":"has_tag","op":"eq","value":"` + upperUUID + `"},` +
		`{"field":"has_tag","op":"eq","value":"` + uuidLabel + `"},` +
		`{"field":"has_tag","op":"eq","value":"ForeignOnly"}` +
		`]`
	preMixedGroups := `[{"logic":"and","conditions":[{"field":"tags","op":"contains","value":["Frost","frost","kamm"]}]}]`
	preMixedBranches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_tag","op":"eq","value":"Alpen"}]}],"actions":[{"action":"set_field","params":{"field":"hide_map","value":true}}]}]`

	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, actions, trigger_event)
		VALUES ($1, $2, 'Parity Rule', false, true, 1, $3::jsonb, 'and', '[{"action":"set_field","params":{"field":"hide_map","value":true}}]'::jsonb, 'on_enrichment_complete')
	`, parityRuleID, userID, preParityConds); err != nil {
		t.Fatalf("insert parityRule: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, condition_groups, actions, branches, trigger_event)
		VALUES ($1, $2, 'Mixed Rule', false, true, 2, $3::jsonb, 'and', $4::jsonb, '[]'::jsonb, $5::jsonb, 'on_enrichment_complete')
	`, mixedRuleID, userID, preMixedConds, preMixedGroups, preMixedBranches); err != nil {
		t.Fatalf("insert mixedRule: %v", err)
	}

	// Capture PRE-MIGRATION rule matching decision for legacy array-only activity.
	preRule := model.AutomationRule{
		ID:              parityRuleID,
		UserID:          userID,
		Name:            "Parity Rule",
		IsActive:        true,
		TriggerEvent:    "on_enrichment_complete",
		ConditionsLogic: "and",
		Conditions:      json.RawMessage(preParityConds),
		Actions:         json.RawMessage(`[{"action":"set_field","params":{"field":"hide_map","value":true}}]`),
	}
	var preArrTags, preNoMatchTags []string
	if err := tx.QueryRow(ctx, `SELECT tags FROM activities WHERE id = $1`, actArrayOnly).Scan(&preArrTags); err != nil {
		t.Fatalf("read pre tags actArrayOnly: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT tags FROM activities WHERE id = $1`, actNoMatch).Scan(&preNoMatchTags); err != nil {
		t.Fatalf("read pre tags actNoMatch: %v", err)
	}
	preDecisionMatch := rules.LegacyDecision(preRule, map[string]any{"tags": preArrTags})
	preDecisionNoMatch := rules.LegacyDecision(preRule, map[string]any{"tags": preNoMatchTags})
	if preDecisionMatch.Status != "matched" || preDecisionNoMatch.Status != "no_match" {
		t.Fatalf("pre-migration legacy decisions = (%s, %s), want (matched, no_match)", preDecisionMatch.Status, preDecisionNoMatch.Status)
	}

	// Clear app.current_user_id before running 000442 upSQL to verify FORCE-RLS safety.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear RLS: %v", err)
	}

	// Execute 000442 UP.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("000442 up migration failed: %v", err)
	}

	// A second connection cannot take the lock required for rule edits
	// until the entire rewrite commits, including inserts for new users.
	t.Run("rule writers excluded until commit", func(t *testing.T) {
		_, writer := beginRuleTagConditionsUUIDTx(t)
		_, err := writer.Exec(ctx, `LOCK TABLE public.automation_rules IN ROW EXCLUSIVE MODE NOWAIT`)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "55P03" {
			t.Fatalf("concurrent rule writer lock: got %v, want lock_not_available", err)
		}
	})

	// Verify materialized junctions and assigned_by provenance.
	checkJunction := func(actID, tagID string, wantExists bool, wantAssignedBy string) {
		t.Helper()
		var gotAssignedBy string
		err := tx.QueryRow(ctx, `
			SELECT assigned_by FROM activity_tags WHERE activity_id = $1 AND tag_id = $2
		`, actID, tagID).Scan(&gotAssignedBy)
		if !wantExists {
			if err == nil {
				t.Fatalf("unexpected activity_tags row for (%s, %s) with assigned_by=%q", actID, tagID, gotAssignedBy)
			}
			if err != pgx.ErrNoRows {
				t.Fatalf("query activity_tags (%s, %s): %v", actID, tagID, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("expected activity_tags row for (%s, %s): %v", actID, tagID, err)
		}
		if gotAssignedBy != wantAssignedBy {
			t.Fatalf("activity_tags (%s, %s) assigned_by = %q, want %q", actID, tagID, gotAssignedBy, wantAssignedBy)
		}
	}

	checkJunction(actArrayOnly, alpenID, true, "migration")
	checkJunction(actArrayOnly, kammID, true, "migration")
	checkJunction(actArrayOnly, existingManualID, true, "manual")
	checkJunction(actCaseVariants, frostSysID, true, "migration")
	checkJunction(actCaseVariants, frostLowerID, true, "migration")
	checkJunction(actEligibleEBike, ebikeSysID, true, "system")

	// Removals & ineligible modifiers must NOT be materialized.
	checkJunction(actArrayOnly, removedCustomID, false, "")
	checkJunction(actRemovalsAndIneligible, removedCustomID, false, "")
	checkJunction(actRemovalsAndIneligible, raceSysID, false, "")
	checkJunction(actRemovalsAndIneligible, manualSysID, false, "")
	checkJunction(actRemovalsAndIneligible, ebikeSysID, false, "")
	checkJunction(actRemovalsAndIneligible, indoorSysID, false, "")
	checkJunction(actCyclingFlagFalse, ebikeSysID, false, "")

	// Verify ambiguous 'FROST' alone on another activity is NOT materialized.
	actAmbiguousOnly := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, started_at)
		VALUES ($1, $2, 'ambiguous-only', 'running', ARRAY['FROST']::text[], NOW())
	`, actAmbiguousOnly, userID); err != nil {
		t.Fatalf("insert actAmbiguousOnly: %v", err)
	}
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("idempotent re-run of 000442 up failed: %v", err)
	}
	checkJunction(actAmbiguousOnly, frostSysID, false, "")
	checkJunction(actAmbiguousOnly, frostLowerID, false, "")

	// Verify tags.activity_count matches actual junction counts.
	for _, tc := range []struct {
		name string
		id   string
		want int
	}{
		{"Alpen", alpenID, 1},
		{"Kamm", kammID, 1},
		{"Frost", frostSysID, 1},
		{"frost", frostLowerID, 1},
		{"E-Bike", ebikeSysID, 1},
		{"RemovedCustom", removedCustomID, 0},
		{"Wettkampf", raceSysID, 0},
		{"manuell", manualSysID, 0},
		{"Indoor", indoorSysID, 0},
	} {
		var stored, actual int
		if err := tx.QueryRow(ctx, `
			SELECT t.activity_count, (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = t.id)
			FROM tags t WHERE t.id = $1
		`, tc.id).Scan(&stored, &actual); err != nil {
			t.Fatalf("query activity_count for %s: %v", tc.name, err)
		}
		if stored != tc.want || actual != tc.want {
			t.Fatalf("tag %s activity_count: stored=%d actual=%d, want %d", tc.name, stored, actual, tc.want)
		}
	}

	// Verify automation_rules condition conversion + POST-MIGRATION rule matching parity.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS to inspect rules: %v", err)
	}
	var postParityConds []byte
	if err := tx.QueryRow(ctx, `SELECT conditions FROM automation_rules WHERE id = $1`, parityRuleID).Scan(&postParityConds); err != nil {
		t.Fatalf("query parityRule: %v", err)
	}
	if !strings.Contains(string(postParityConds), `"`+alpenID+`"`) {
		t.Fatalf("parityRule conditions = %s, want Alpen UUID %s", postParityConds, alpenID)
	}

	postRule := preRule
	postRule.Conditions = json.RawMessage(postParityConds)
	loadTagIDs := func(actID string) []string {
		t.Helper()
		var ids []string
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(ARRAY(
				SELECT DISTINCT lower(at.tag_id::text)
				FROM activity_tags at
				JOIN tags t ON t.id = at.tag_id AND t.user_id = $2
				WHERE at.activity_id = $1
				ORDER BY 1
			), '{}'::text[])
		`, actID, userID).Scan(&ids); err != nil {
			t.Fatalf("load tag_ids for %s: %v", actID, err)
		}
		return ids
	}
	postDecisionMatch := rules.Decide(postRule, map[string]any{"tag_ids": loadTagIDs(actArrayOnly)}, true)
	postDecisionNoMatch := rules.Decide(postRule, map[string]any{"tag_ids": loadTagIDs(actNoMatch)}, true)
	if postDecisionMatch.Status != preDecisionMatch.Status || postDecisionNoMatch.Status != preDecisionNoMatch.Status {
		t.Fatalf("post-migration parity mismatch: got (%s, %s), want (%s, %s)",
			postDecisionMatch.Status, postDecisionNoMatch.Status, preDecisionMatch.Status, preDecisionNoMatch.Status)
	}

	// Verify mixed rule exact-case-first, CI fallback, ambiguous untouched, foreign untouched, groups, and branches.
	var gotConds, gotGroups, gotBranches []byte
	if err := tx.QueryRow(ctx, `
		SELECT conditions, condition_groups, branches FROM automation_rules WHERE id = $1
	`, mixedRuleID).Scan(&gotConds, &gotGroups, &gotBranches); err != nil {
		t.Fatalf("query mixedRule: %v", err)
	}
	var condList []map[string]any
	if err := json.Unmarshal(gotConds, &condList); err != nil {
		t.Fatalf("unmarshal mixedRule conditions: %v", err)
	}
	wantCondVals := []string{frostSysID, frostLowerID, "FROST", alpenID, kammID, uuidLabelID, "ForeignOnly"}
	if len(condList) != len(wantCondVals) {
		t.Fatalf("mixedRule conditions len = %d, want %d", len(condList), len(wantCondVals))
	}
	for i, want := range wantCondVals {
		if got, _ := condList[i]["value"].(string); got != want {
			t.Fatalf("mixedRule conditions[%d].value = %q, want %q", i, got, want)
		}
	}
	var parsedGroups []struct {
		Conditions []struct {
			Value []string `json:"value"`
		} `json:"conditions"`
	}
	if err := json.Unmarshal(gotGroups, &parsedGroups); err != nil {
		t.Fatalf("unmarshal mixedRule condition_groups: %v", err)
	}
	wantGroupVals := []string{frostSysID, frostLowerID, kammID}
	if len(parsedGroups) != 1 || len(parsedGroups[0].Conditions) != 1 || !slices.Equal(parsedGroups[0].Conditions[0].Value, wantGroupVals) {
		t.Fatalf("mixedRule condition_groups = %s, want %v", gotGroups, wantGroupVals)
	}
	if !strings.Contains(string(gotBranches), `"`+alpenID+`"`) {
		t.Fatalf("mixedRule branches = %s, want Alpen UUID %s", gotBranches, alpenID)
	}

	assertNames := func(id string, want ...string) {
		t.Helper()
		var got []string
		if err := tx.QueryRow(ctx, "SELECT tags FROM activities WHERE user_id = $1 AND id = $2", userID, id).Scan(&got); err != nil || got == nil || !slices.Equal(got, want) {
			t.Fatalf("activity %s tags = %#v, want %v, err=%v", id, got, want, err)
		}
	}
	assertNames(actArrayOnly, "Alpen", "Kamm", "ManualLink", "ForeignOnly", "NonExistent")
	assertNames(actCaseVariants, "Frost", "frost", "FROST")
	assertNames(actAmbiguousOnly, "FROST")
	assertNames(actEligibleEBike, "E-Bike")
	assertNames(actRemovalsAndIneligible)
	assertNames(actCyclingFlagFalse)
	var removalCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM activity_tag_removals WHERE activity_id IN ($1, $2)
	`, actArrayOnly, actRemovalsAndIneligible).Scan(&removalCount); err != nil || removalCount != 4 {
		t.Fatalf("removal history count = %d, want 4, err=%v", removalCount, err)
	}
	db := &database.DB{}
	if _, err := db.UpdateTagTx(ctx, tx, kammID, userID, "Renamed", "", "", nil, nil, nil, nil, nil, nil, nil, false); err != nil {
		t.Fatalf("rename canonical tag: %v", err)
	}
	assertNames(actArrayOnly, "Alpen", "Renamed", "ManualLink", "ForeignOnly", "NonExistent")
	if _, err := db.DeleteTagTx(ctx, tx, kammID, userID); err != nil {
		t.Fatalf("delete canonical tag: %v", err)
	}
	assertNames(actArrayOnly, "Alpen", "ManualLink", "ForeignOnly", "NonExistent")
	checkJunction(actArrayOnly, kammID, false, "")

	// Verify DOWN restores tag names cleanly without error.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear RLS before down: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("000442 down migration failed: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS after down: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT conditions FROM automation_rules WHERE id = $1`, parityRuleID).Scan(&postParityConds); err != nil {
		t.Fatalf("query parityRule after down: %v", err)
	}
	if !strings.Contains(string(postParityConds), `"Alpen"`) {
		t.Fatalf("parityRule conditions after down = %s, want \"Alpen\"", postParityConds)
	}
}

func TestMigration_RuleTagConditionsUUID_RestrictedRoleUpDownUp(t *testing.T) {
	ctx, tx := beginRuleTagConditionsUUIDTx(t)
	upSQL := readRuleTagConditionsUUIDSQL(t, ruleTagConditionsUUIDUpFile)
	downSQL := readRuleTagConditionsUUIDSQL(t, ruleTagConditionsUUIDDownFile)

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("prepare preceding schema: %v", err)
	}
	userID := insertRuleTagConditionsUUIDUserTx(t, ctx, tx, "rtcu_rls_")
	var alpenID, bergID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'Alpen', '#10B981', '#FFFFFF', 'custom', false, false)
		RETURNING lower(id::text)
	`, userID).Scan(&alpenID); err != nil {
		t.Fatalf("insert Alpen tag: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		VALUES ($1, 'Berg', '#3B82F6', '#FFFFFF', 'custom', false, false)
		RETURNING lower(id::text)
	`, userID).Scan(&bergID); err != nil {
		t.Fatalf("insert Berg tag: %v", err)
	}

	actID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, title, sport_type, tags, started_at)
		VALUES ($1, $2, 'rls-array-only', 'running', ARRAY['Alpen']::text[], NOW())
	`, actID, userID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	deletedUUID := strings.ToLower(uuid.NewString())
	ruleID := uuid.NewString()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatalf("set RLS: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO automation_rules (id, user_id, name, is_system, is_active, priority, conditions, conditions_logic, condition_groups, actions, branches, trigger_event)
		VALUES ($1, $2, 'RLS Rule', false, true, 10, $3::jsonb, 'and', $4::jsonb, '[]'::jsonb, $5::jsonb, 'on_enrichment_complete')
	`, ruleID, userID,
		`[{"field":"has_tag","op":"eq","value":"Alpen"},{"field":"has_tag","op":"neq","value":"`+deletedUUID+`"}]`,
		`[{"logic":"and","conditions":[{"field":"tags","op":"contains","value":["Berg","`+deletedUUID+`"]}]}]`,
		`[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_tag","op":"eq","value":"Berg"}]}],"actions":[{"action":"set_field","params":{"field":"hide_map","value":true}}]}]`,
	); err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
		t.Fatalf("clear RLS: %v", err)
	}

	// Create a NOBYPASSRLS role owning the touched tables inside this rolled-back TX
	// so FORCE ROW LEVEL SECURITY on automation_rules is strictly enforced.
	roleName := "rtcu_nobypass_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := tx.Exec(ctx, `CREATE ROLE `+roleName+` NOLOGIN NOSUPERUSER NOBYPASSRLS`); err != nil {
		t.Fatalf("create role: %v", err)
	}
	for _, stmt := range []string{
		`GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO ` + roleName,
		`GRANT ALL ON SCHEMA public TO ` + roleName,
		`GRANT ALL ON ALL TABLES IN SCHEMA public TO ` + roleName,
		`GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO ` + roleName,
		`GRANT ALL ON ALL FUNCTIONS IN SCHEMA public TO ` + roleName,
		`ALTER TABLE users OWNER TO ` + roleName,
		`ALTER TABLE tags OWNER TO ` + roleName,
		`ALTER TABLE activities OWNER TO ` + roleName,
		`ALTER TABLE activity_tags OWNER TO ` + roleName,
		`ALTER TABLE activity_tag_removals OWNER TO ` + roleName,
		`ALTER TABLE automation_rules OWNER TO ` + roleName,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("grant/owner %q: %v", stmt, err)
		}
	}

	if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+roleName); err != nil {
		t.Fatalf("set local role: %v", err)
	}

	readRule := func() (conds, groups, branches string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
			t.Fatalf("set RLS: %v", err)
		}
		if err := tx.QueryRow(ctx, `
			SELECT conditions::text, condition_groups::text, branches::text
			FROM automation_rules WHERE id = $1
		`, ruleID).Scan(&conds, &groups, &branches); err != nil {
			t.Fatalf("read rule: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '', true)`); err != nil {
			t.Fatalf("clear RLS: %v", err)
		}
		return conds, groups, branches
	}

	// Step 1: UP under NOBYPASSRLS.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("first UP under NOBYPASSRLS failed: %v", err)
	}
	conds, groups, branches := readRule()
	if !strings.Contains(conds, alpenID) || !strings.Contains(conds, deletedUUID) ||
		!strings.Contains(groups, bergID) || !strings.Contains(groups, deletedUUID) ||
		!strings.Contains(branches, bergID) {
		t.Fatalf("after first UP: conds=%s groups=%s branches=%s", conds, groups, branches)
	}
	var linked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2)`, actID, alpenID).Scan(&linked); err != nil || !linked {
		t.Fatalf("expected array-only Alpen linked under NOBYPASSRLS: linked=%v err=%v", linked, err)
	}

	// Step 2: DOWN under NOBYPASSRLS (missing/deleted UUID must stay untouched without error).
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("DOWN under NOBYPASSRLS failed: %v", err)
	}
	conds, groups, branches = readRule()
	if !strings.Contains(conds, `"Alpen"`) || !strings.Contains(conds, deletedUUID) ||
		!strings.Contains(groups, `"Berg"`) || !strings.Contains(groups, deletedUUID) ||
		!strings.Contains(branches, `"Berg"`) {
		t.Fatalf("after DOWN: conds=%s groups=%s branches=%s", conds, groups, branches)
	}

	// Step 3: Re-UP under NOBYPASSRLS.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("second UP under NOBYPASSRLS failed: %v", err)
	}
	conds, groups, branches = readRule()
	if !strings.Contains(conds, alpenID) || !strings.Contains(conds, deletedUUID) ||
		!strings.Contains(groups, bergID) || !strings.Contains(groups, deletedUUID) ||
		!strings.Contains(branches, bergID) {
		t.Fatalf("after second UP: conds=%s groups=%s branches=%s", conds, groups, branches)
	}

	var storedCount int
	if err := tx.QueryRow(ctx, `SELECT activity_count FROM tags WHERE id = $1`, alpenID).Scan(&storedCount); err != nil {
		t.Fatalf("query activity_count after re-UP: %v", err)
	}
	if storedCount != 1 {
		t.Fatalf("Alpen activity_count after Up->Down->Up = %d, want 1", storedCount)
	}
}
