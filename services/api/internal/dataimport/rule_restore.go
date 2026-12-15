package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func systemRuleWarning(row int) string {
	return fmt.Sprintf("table automation_rules row %d: skipped unknown, protected or invalid system rule", row)
}

func isRecoverableRuleRestoreErr(err error) bool {
	return errors.Is(err, database.ErrSystemRuleActionsImmutable) ||
		errors.Is(err, database.ErrInvalidRuleReference) ||
		errors.Is(err, database.ErrRuleReference) ||
		errors.Is(err, rules.ErrInvalidActionParams) ||
		errors.Is(err, rules.ErrInvalidConditionValue) ||
		errors.Is(err, rules.ErrWebhookLimitExceeded)
}

// rewriteRuleTagConditionNames rewrites name-based has_tag/tags condition
// values in conditions, condition_groups, and branches to the authoritative
// current local tag names resolved via each restored backup tag's mapped UUID.
// Exact case-sensitive backup names are resolved first; case-insensitive
// fallback is permitted only when unambiguous. Condition values remain
// name-based.
func rewriteRuleTagConditionNames(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	row map[string]any,
	restoredTags *restoredTagIndex,
	put func(key string, value any),
) error {
	if restoredTags == nil || restoredTags.isEmpty() {
		return nil
	}

	liveNameCache := make(map[string]string)
	lookupLiveName := func(targetID string) (string, error) {
		if name, ok := liveNameCache[targetID]; ok {
			return name, nil
		}
		names, err := resolveLiveTagNamesTx(ctx, tx, userID, []string{targetID}, restoredTags)
		if err != nil {
			return "", err
		}
		name := names[targetID]
		liveNameCache[targetID] = name
		return name, nil
	}

	resolveName := func(raw string) (string, bool, error) {
		if strings.TrimSpace(raw) == "" {
			return raw, false, nil
		}
		targetID, ok := restoredTags.resolveTargetTagID(raw)
		if !ok {
			return raw, false, nil
		}
		liveName, err := lookupLiveName(targetID)
		if err != nil {
			return "", false, err
		}
		if liveName == "" {
			return raw, false, nil
		}
		return liveName, liveName != raw, nil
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
	for _, key := range jsonbRemapFields["automation_rules"] {
		raw, present, err := rawMessageFromRowValue(row[key])
		if err != nil {
			return cols, failed, err
		}
		if !present {
			continue
		}
		var v any
		if err = json.Unmarshal(raw, &v); err != nil {
			return cols, failed, err
		}
		put(key, walkAndRemap(v, ids))
	}
	if err := rewriteRuleTagConditionNames(ctx, tx, userID, row, restoredTags, put); err != nil {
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
