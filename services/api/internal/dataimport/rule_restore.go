package dataimport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// A newer archive may intentionally use the previous default as a custom rule.
const lightAndTemperatureDefaultsMigration = 444

// Match the old default only after tag IDs have been remapped. A sparse
// update must not inherit the missing parts of the signature from the
// local rule. The enabled state and display name are preserved.
func isLegacyClimateDefault(row map[string]any, r model.AutomationRule, template automation.SystemRuleSpec, baseline json.RawMessage) bool {
	var oldConditions string
	switch template.SystemType {
	case "frost":
		oldConditions = `[{"field":"min_temperature_c","op":"lte","value":0}]`
	case "nacht":
		oldConditions = `[{"field":"sun_elevation","op":"lte","value":-6}]`
	default:
		return false
	}
	for _, key := range []string{"conditions", "actions", "trigger_event", "priority", "conditions_logic", "stop_on_match", "apply_retroactively"} {
		if row[key] == nil {
			return false
		}
	}
	return r.TriggerEvent == "on_import" && r.Priority == template.Priority && r.ConditionsLogic == "and" &&
		!r.StopOnMatch && !r.ApplyRetroactive && !r.HasBranches() && !model.HasNonEmptyBranches(r.ConditionGroups) &&
		jsonSemanticEqual(r.Conditions, json.RawMessage(oldConditions)) && jsonSemanticEqual(r.Actions, baseline)
}

func systemRuleWarning(row int) string {
	return fmt.Sprintf("table automation_rules row %d: skipped unknown, protected or invalid system rule", row)
}

func isRecoverableRuleRestoreErr(err error) bool {
	// A converted item must not become a rule target again, even in an
	// inactive definition. A concurrent conversion requires a fresh check.
	if errors.Is(err, database.ErrWorkshopTarget) || errors.Is(err, database.ErrWorkshopStale) {
		return false
	}
	return errors.Is(err, database.ErrSystemRuleActionsImmutable) ||
		errors.Is(err, database.ErrInvalidRuleReference) ||
		errors.Is(err, database.ErrRuleReference) ||
		errors.Is(err, rules.ErrInvalidActionParams) ||
		errors.Is(err, rules.ErrInvalidConditionValue) ||
		errors.Is(err, rules.ErrWebhookLimitExceeded)
}

// resolveLegacyTagConditionNames rewrites legacy name-based has_tag/tags
// condition values in conditions, condition_groups, and branches into target
// tag lowercase UUIDs before rule validation runs.
//
// Resolution order for each string operand:
//  1. Keep remapped IDs. Only legacy archives can use a UUID-shaped label
//     when the value does not identify a tag owned by the destination.
//  2. restoredTags exact-case-first lookup (then unambiguous case-insensitive
//     fallback); if the folded name is ambiguous among backup tags, do not fall
//     back to target DB case-insensitive lookup.
//  3. Target DB fallback for pre-existing local tags not listed in the backup:
//     exact case-sensitive match first, then single-match case-insensitive lookup.
//
// Ambiguous or unresolvable names are left unchanged so ValidateRestoredRule
// downgrades user rules to inactive for repair.
func resolveLegacyTagConditionNames(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	row map[string]any,
	restoredTags *restoredTagIndex,
	put func(key string, value any),
) error {
	dbCache := make(map[string]string)
	resolveName := func(raw string) (string, bool, error) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return raw, false, nil
		}
		if id, err := uuid.Parse(trimmed); err == nil {
			// A missing modern ID must never bind to an unrelated tag by name.
			owned := false
			legacy := restoredTags != nil && restoredTags.legacyConditionNames
			if legacy && tx != nil {
				if err := tx.QueryRow(ctx,
					`SELECT EXISTS (SELECT 1 FROM tags WHERE user_id = $1 AND id = $2)`,
					userID, id,
				).Scan(&owned); err != nil {
					return "", false, fmt.Errorf("check restored tag identity: %w", err)
				}
			}
			if !legacy || owned {
				lower := strings.ToLower(trimmed)
				return lower, lower != raw, nil
			}
		}
		if targetID, ok := restoredTags.resolveTargetTagID(raw); ok && strings.TrimSpace(targetID) != "" {
			resolved := strings.ToLower(strings.TrimSpace(targetID))
			return resolved, resolved != raw, nil
		}
		if restoredTags != nil && restoredTags.isAmbiguousLower(trimmed) {
			return raw, false, nil
		}
		if cached, ok := dbCache[trimmed]; ok {
			if cached == "" {
				return raw, false, nil
			}
			return cached, cached != raw, nil
		}
		if tx == nil || strings.TrimSpace(userID) == "" {
			dbCache[trimmed] = ""
			return raw, false, nil
		}

		// Target DB exact-case match first (unique per user_id + name).
		var exactID string
		err := tx.QueryRow(ctx,
			`SELECT lower(id::text) FROM tags WHERE user_id = $1 AND name = $2 LIMIT 1`,
			userID, trimmed,
		).Scan(&exactID)
		if err == nil && exactID != "" {
			dbCache[trimmed] = exactID
			return exactID, exactID != raw, nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", false, fmt.Errorf("resolve legacy tag condition exact %q: %w", trimmed, err)
		}

		// Unambiguous target DB case-insensitive fallback.
		rows, err := tx.Query(ctx,
			`SELECT lower(id::text) FROM tags WHERE user_id = $1 AND lower(name) = lower($2) LIMIT 2`,
			userID, trimmed,
		)
		if err != nil {
			return "", false, fmt.Errorf("resolve legacy tag condition %q: %w", trimmed, err)
		}
		var matches []string
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				rows.Close()
				return "", false, fmt.Errorf("scan legacy tag condition %q: %w", trimmed, scanErr)
			}
			matches = append(matches, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", false, fmt.Errorf("iterate legacy tag condition %q: %w", trimmed, err)
		}
		rows.Close()
		if len(matches) == 1 {
			dbCache[trimmed] = matches[0]
			return matches[0], matches[0] != raw, nil
		}
		dbCache[trimmed] = ""
		return raw, false, nil
	}

	var walk func(val any) (bool, error)
	walk = func(val any) (bool, error) {
		switch v := val.(type) {
		case []any:
			changed := false
			for _, child := range v {
				c, err := walk(child)
				if err != nil {
					return false, err
				}
				if c {
					changed = true
				}
			}
			return changed, nil
		case map[string]any:
			field, _ := v["field"].(string)
			if field == "has_tag" || field == "tags" {
				switch operand := v["value"].(type) {
				case string:
					resolved, changed, err := resolveName(operand)
					if err != nil {
						return false, err
					}
					if changed {
						v["value"] = resolved
					}
					return changed, nil
				case []any:
					changed := false
					for i, item := range operand {
						s, ok := item.(string)
						if !ok {
							continue
						}
						resolved, c, err := resolveName(s)
						if err != nil {
							return false, err
						}
						if c {
							operand[i] = resolved
							changed = true
						}
					}
					return changed, nil
				}
				return false, nil
			}
			changed := false
			for _, child := range v {
				c, err := walk(child)
				if err != nil {
					return false, err
				}
				if c {
					changed = true
				}
			}
			return changed, nil
		default:
			return false, nil
		}
	}

	for _, col := range []string{"conditions", "condition_groups", "branches"} {
		val := row[col]
		if val == nil {
			continue
		}
		decoded := false
		switch val.(type) {
		case string, json.RawMessage, []byte:
			raw, present, err := rawMessageFromRowValue(val)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			if err := json.Unmarshal(raw, &val); err != nil {
				return err
			}
			decoded = true
		}
		changed, err := walk(val)
		if err != nil {
			return err
		}
		if changed || decoded {
			put(col, val)
		}
	}
	return nil
}

// Apply the historical JSONB remapper exactly once, only to the incoming
// values. Rewriting the whole target table after import could also change
// existing local rules and would bypass validation of the final references.
func remapImportedRuleReferences(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	row map[string]any,
	ids *IDMap,
	restoredTags *restoredTagIndex,
	put func(string, any),
) error {
	for _, key := range jsonbRemapFields["automation_rules"] {
		raw, present, err := rawMessageFromRowValue(row[key])
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		var v any
		if err = json.Unmarshal(raw, &v); err != nil {
			return err
		}
		put(key, walkAndRemap(v, ids))
	}
	return resolveLegacyTagConditionNames(ctx, tx, userID, row, restoredTags, put)
}

func prepareImportedRule(
	ctx context.Context,
	tx pgx.Tx,
	userID, existingID string,
	row map[string]any,
	cols []string,
	ids *IDMap,
	restoredTags *restoredTagIndex,
) ([]string, insertResult, error) {
	cols = slices.Clone(cols)
	put := func(key string, value any) {
		row[key] = value
		if !slices.Contains(cols, key) {
			cols = append(cols, key)
		}
	}
	if err := remapImportedRuleReferences(ctx, tx, userID, row, ids, restoredTags, put); err != nil {
		return cols, failed, err
	}
	// Use only the typed importable fields. A sparse backup can legitimately
	// omit columns, in which case the locked local values must survive.
	r := model.AutomationRule{TriggerEvent: "on_import", ConditionsLogic: "and", IsActive: true}
	if existingID != "" {
		if err := tx.QueryRow(ctx, `SELECT name,priority,is_active,conditions,conditions_logic,condition_groups,actions,branches,trigger_event,stop_on_match,apply_retroactively
 FROM automation_rules WHERE user_id=$1 AND id=$2 AND is_system`, userID, existingID).Scan(&r.Name, &r.Priority, &r.IsActive, &r.Conditions, &r.ConditionsLogic, &r.ConditionGroups, &r.Actions, &r.Branches, &r.TriggerEvent, &r.StopOnMatch, &r.ApplyRetroactive); err != nil {
			return cols, failed, err
		}
	}
	if boolValue(row["is_system"]) && row["conditions_logic"] == nil {
		if err := normalizeAutomationRuleSportJSON(row, r.ConditionsLogic); err != nil {
			return cols, skippedSystemRule, nil
		}
	}
	hadGroups := model.HasNonEmptyBranches(r.ConditionGroups)
	patch := map[string]any{}
	for _, k := range []string{"name", "priority", "is_system", "system_type", "is_active", "conditions", "conditions_logic", "condition_groups", "actions", "branches", "trigger_event", "stop_on_match", "apply_retroactively"} {
		if v, ok := row[k]; ok {
			patch[k] = v
		}
	}
	encoded, err := json.Marshal(patch)
	if err != nil {
		return cols, failed, err
	}
	if err = json.Unmarshal(encoded, &r); err != nil {
		if boolValue(row["is_system"]) {
			return cols, skippedSystemRule, nil
		}
		return cols, failed, fmt.Errorf("automation_rules: invalid field types")
	}
	// A sparse system-rule update must not expose an old flat mirror by
	// clearing the groups without specifying replacement conditions.
	if hadGroups && !model.HasNonEmptyBranches(r.ConditionGroups) && !r.HasBranches() && row["conditions"] == nil {
		return cols, skippedSystemRule, nil
	}
	r.UserID, r.ID = userID, existingID
	var baseline json.RawMessage
	if r.IsSystem {
		if r.SystemType == nil || !automation.IsValidSystemType(*r.SystemType) || strings.TrimSpace(r.Name) == "" {
			return cols, skippedSystemRule, nil
		}
		if template, found := automation.SystemRuleSpecByType(*r.SystemType); found {
			if len(template.Actions) == 0 {
				// These non-executable sync rules are owned by local provisioning.
				if existingID != "" || r.Name != template.TagName || r.Priority != template.Priority || !r.IsActive || r.TriggerEvent != template.TriggerEvent || r.StopOnMatch || r.ApplyRetroactive || r.ConditionsLogic != "and" || model.HasNonEmptyBranches(r.Conditions) || model.HasNonEmptyBranches(r.ConditionGroups) || model.HasNonEmptyBranches(r.Branches) || model.HasNonEmptyBranches(r.Actions) {
					return cols, skippedSystemRule, nil
				}
				put("conditions", json.RawMessage("[]"))
				put("actions", json.RawMessage("[]"))
				return cols, inserted, nil
			}
			tagID, _, err := database.GetSystemTagByCodeTx(ctx, tx, userID, template.TagCode)
			if errors.Is(err, pgx.ErrNoRows) {
				return cols, skippedSystemRule, nil
			}
			if err != nil {
				return cols, failed, err
			}
			raw, err := json.Marshal(template.Actions)
			if err != nil {
				return cols, failed, err
			}
			baseline = json.RawMessage(strings.ReplaceAll(string(raw), "{{TAG_ID}}", tagID))
			if restoredTags != nil && restoredTags.legacySystemRules && isLegacyClimateDefault(row, r, template, baseline) {
				r.Conditions = json.RawMessage(template.Conditions)
				r.TriggerEvent = template.TriggerEvent
				put("trigger_event", r.TriggerEvent)
			}
		} else if *r.SystemType != "commute_auto" || !r.HasBranches() || r.TriggerEvent != "on_enrichment_complete" {
			return cols, skippedSystemRule, nil
		}
	}
	if err := database.ValidateRestoredRule(ctx, tx, userID, &r, baseline); err != nil {
		if !isRecoverableRuleRestoreErr(err) {
			return cols, failed, err
		}
		if r.IsSystem {
			return cols, skippedSystemRule, nil
		}
		// Preserve the original, otherwise importable definition for repair.
		put("is_active", false)
		for _, key := range []string{"conditions", "actions"} {
			if row[key] == nil {
				put(key, json.RawMessage("[]"))
			}
		}
		return cols, insertedInactiveRule, nil
	}
	put("conditions", r.Conditions)
	put("conditions_logic", r.ConditionsLogic)
	put("actions", r.Actions)
	if model.HasNonEmptyBranches(r.ConditionGroups) {
		put("condition_groups", r.ConditionGroups)
	} else if _, ok := row["condition_groups"]; ok {
		put("condition_groups", nil)
	}
	if r.HasBranches() {
		put("branches", r.Branches)
	} else if _, ok := row["branches"]; ok {
		put("branches", nil)
	}
	return cols, inserted, nil
}

// isUnmodifiedSeededRecommendedRule reports whether existingID is still an
// untouched, never-evaluated default rule produced by database.SeedRecommendedRules.
func isUnmodifiedSeededRecommendedRule(ctx context.Context, tx pgx.Tx, userID, existingID string) (bool, error) {
	var (
		name             string
		isActive         bool
		priority         int
		conditions       json.RawMessage
		conditionsLogic  string
		conditionGroups  json.RawMessage
		actions          json.RawMessage
		branches         json.RawMessage
		triggerEvent     string
		stopOnMatch      bool
		applyRetro       bool
		timesApplied     int
		lastMatchedCount int
		lastEvaluatedAt  *time.Time
	)
	err := tx.QueryRow(ctx, `
		SELECT name, is_active, priority, conditions, conditions_logic, condition_groups,
		       actions, branches, trigger_event, stop_on_match, apply_retroactively,
		       COALESCE(times_applied, 0), COALESCE(last_matched_count, 0), last_evaluated_at
		FROM automation_rules
		WHERE user_id = $1 AND id = $2 AND is_system = false`,
		userID, existingID,
	).Scan(
		&name, &isActive, &priority, &conditions, &conditionsLogic, &conditionGroups,
		&actions, &branches, &triggerEvent, &stopOnMatch, &applyRetro,
		&timesApplied, &lastMatchedCount, &lastEvaluatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load local rule %s for recommended seed check: %w", existingID, err)
	}
	if timesApplied != 0 || lastMatchedCount != 0 || lastEvaluatedAt != nil {
		return false, nil
	}
	if !isActive || conditionsLogic != "and" || stopOnMatch || !applyRetro || model.HasNonEmptyBranches(conditionGroups) {
		return false, nil
	}

	lookupLocalCustomTagID := func(tagName string) (string, bool, error) {
		var tagID string
		err := tx.QueryRow(ctx,
			`SELECT lower(id::text) FROM tags WHERE user_id = $1 AND name = $2 AND is_system = false LIMIT 1`,
			userID, tagName,
		).Scan(&tagID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("lookup recommended seed tag %q: %w", tagName, err)
		}
		return tagID, true, nil
	}

	switch name {
	case "Laufdistanz":
		if priority != 10 || triggerEvent != "on_import" {
			return false, nil
		}
		if model.HasNonEmptyBranches(conditions) || model.HasNonEmptyBranches(actions) {
			return false, nil
		}
		ultraID, ok, err := lookupLocalCustomTagID("Ultramarathon")
		if err != nil || !ok {
			return false, err
		}
		maraID, ok, err := lookupLocalCustomTagID("Marathon")
		if err != nil || !ok {
			return false, err
		}
		halbID, ok, err := lookupLocalCustomTagID("Halbmarathon")
		if err != nil || !ok {
			return false, err
		}
		expectedBranches := json.RawMessage(`[` +
			`{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"},{"field":"distance_m","op":"gte","value":50000}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + ultraID + `"}}]},` +
			`{"type":"else_if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"},{"field":"distance_m","op":"gte","value":42000},{"field":"distance_m","op":"lt","value":50000}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + maraID + `"}}]},` +
			`{"type":"else_if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"},{"field":"distance_m","op":"gte","value":21000}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + halbID + `"}}]}` +
			`]`)
		return jsonSemanticEqual(branches, expectedBranches), nil

	case "Intervalltraining":
		return matchFlatRecommendedRuleSeed(
			priority, 40, triggerEvent, "on_enrichment_complete",
			conditions, actions, branches,
			`[{"field":"has_structured_intervals","op":"eq","value":true}]`,
			"Intervalltraining", lookupLocalCustomTagID,
		)

	case "Mit Einkehr":
		return matchFlatRecommendedRuleSeed(
			priority, 50, triggerEvent, "on_enrichment_complete",
			conditions, actions, branches,
			`[{"field":"has_gastronomy_stop","op":"eq","value":true}]`,
			"Mit Einkehr", lookupLocalCustomTagID,
		)

	case "Grenzquerung":
		return matchFlatRecommendedRuleSeed(
			priority, 60, triggerEvent, "on_enrichment_complete",
			conditions, actions, branches,
			`[{"field":"border_crossing_count","op":"gt","value":0}]`,
			"Grenzquerung", lookupLocalCustomTagID,
		)

	default:
		return false, nil
	}
}

func matchFlatRecommendedRuleSeed(
	gotPriority, wantPriority int,
	gotTrigger, wantTrigger string,
	gotConditions, gotActions, gotBranches json.RawMessage,
	wantConditionsJSON, tagName string,
	lookupTag func(string) (string, bool, error),
) (bool, error) {
	if gotPriority != wantPriority || gotTrigger != wantTrigger || model.HasNonEmptyBranches(gotBranches) {
		return false, nil
	}
	tagID, ok, err := lookupTag(tagName)
	if err != nil || !ok {
		return false, err
	}
	wantActions := json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tagID + `"}}]`)
	return jsonSemanticEqual(gotConditions, json.RawMessage(wantConditionsJSON)) &&
		jsonSemanticEqual(gotActions, wantActions), nil
}

func jsonSemanticEqual(a, b json.RawMessage) bool {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// prepareRecommendedRuleReplacement constructs a fresh model.AutomationRule
// exclusively from the backup row (never inheriting columns such as branches
// from the local seeded rule), remaps embedded UUIDs, resolves legacy tag-name
// conditions to target tag UUIDs, and validates it under the import tx.
func prepareRecommendedRuleReplacement(
	ctx context.Context,
	tx pgx.Tx,
	userID, existingID string,
	row map[string]any,
	ids *IDMap,
	restoredTags *restoredTagIndex,
) (*model.AutomationRule, insertResult, error) {
	put := func(key string, value any) {
		row[key] = value
	}
	if err := remapImportedRuleReferences(ctx, tx, userID, row, ids, restoredTags, put); err != nil {
		return nil, failed, err
	}

	r := model.AutomationRule{
		ID:              existingID,
		UserID:          userID,
		TriggerEvent:    "on_import",
		ConditionsLogic: "and",
		IsActive:        true,
	}
	patch := map[string]any{}
	for _, k := range []string{
		"name", "priority", "is_active", "conditions", "conditions_logic",
		"condition_groups", "actions", "branches", "trigger_event",
		"stop_on_match", "apply_retroactively",
		"last_warning_at", "last_warning_code", "last_warning_message",
	} {
		v, ok := row[k]
		if !ok {
			continue
		}
		if k == "last_warning_at" {
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
				continue
			}
		}
		patch[k] = v
	}
	encoded, err := json.Marshal(patch)
	if err != nil {
		return nil, failed, err
	}
	if err := json.Unmarshal(encoded, &r); err != nil {
		return nil, failed, fmt.Errorf("automation_rules: invalid field types")
	}
	r.ID = existingID
	r.UserID = userID
	r.IsSystem = false
	r.SystemType = nil
	if len(bytes.TrimSpace(r.Conditions)) == 0 || string(bytes.TrimSpace(r.Conditions)) == "null" {
		r.Conditions = json.RawMessage("[]")
	}
	if len(bytes.TrimSpace(r.Actions)) == 0 || string(bytes.TrimSpace(r.Actions)) == "null" {
		r.Actions = json.RawMessage("[]")
	}
	if strings.TrimSpace(r.ConditionsLogic) == "" {
		r.ConditionsLogic = "and"
	}
	if strings.TrimSpace(r.TriggerEvent) == "" {
		r.TriggerEvent = "on_import"
	}

	if err := database.ValidateRestoredRule(ctx, tx, userID, &r, nil); err != nil {
		if !isRecoverableRuleRestoreErr(err) {
			return nil, failed, err
		}
		// Preserve backup definition for repair, downgraded to inactive.
		r.IsActive = false
		if len(bytes.TrimSpace(r.Conditions)) == 0 || string(bytes.TrimSpace(r.Conditions)) == "null" {
			r.Conditions = json.RawMessage("[]")
		}
		if len(bytes.TrimSpace(r.Actions)) == 0 || string(bytes.TrimSpace(r.Actions)) == "null" {
			r.Actions = json.RawMessage("[]")
		}
		return &r, insertedInactiveRule, nil
	}
	if !model.HasNonEmptyBranches(r.ConditionGroups) {
		r.ConditionGroups = nil
	}
	if !r.HasBranches() {
		r.Branches = nil
	}
	return &r, inserted, nil
}
