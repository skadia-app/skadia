package dataimport

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (e *Engine) insertAutomationRule(
	ctx context.Context,
	tx pgx.Tx,
	spec tableSpec,
	row map[string]any,
	idMap *IDMap,
	oldID string,
	userID string,
	insertCols []string,
	geometryCols map[string]bool,
	restoredTags *restoredTagIndex,
) (insertResult, error) {
	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return failed, err
	}
	isSystem, valid := row["is_system"].(bool)
	if (!valid && row["is_system"] != nil) || (!isSystem && row["system_type"] != nil) {
		return skippedSystemRule, nil
	}
	// Revisions are local to this installation. Preserve the source timestamp
	// even for older archives that only recorded creation time.
	delete(row, "version")
	if row["updated_at"] == nil {
		row["updated_at"] = row["created_at"]
	}
	if row["updated_at"] == nil {
		delete(row, "updated_at") // use the database default on insert
	} else if !slices.Contains(insertCols, "updated_at") {
		insertCols = append(slices.Clip(insertCols), "updated_at")
	}
	row["is_system"] = isSystem
	existingID, found, err := findAutomationRuleForImport(ctx, tx, userID, row, isSystem)
	if err != nil {
		return failed, err
	}
	if isSystem || !found {
		var disposition insertResult
		insertCols, disposition, err = prepareImportedRule(ctx, tx, userID, existingID, row, insertCols, idMap, restoredTags)
		if err != nil || disposition == skippedSystemRule {
			return disposition, err
		}
		if !found {
			res, err := e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, nil)
			if res == inserted {
				return disposition, nil
			}
			return res, err
		}
		if oldID != "" {
			idMap.Set(oldID, existingID)
		}
		if err := updateExistingSystemAutomationRule(ctx, tx, existingID, userID, row, insertCols); err != nil {
			return failed, err
		}
		return skipped, nil
	}

	// Non-system rule matched an existing local rule by name. If the local rule
	// is still an unmodified, unused SeedRecommendedRules default, replace it
	// completely from the backup; otherwise keep the user's local rule untouched.
	unmodifiedSeed, err := isUnmodifiedSeededRecommendedRule(ctx, tx, userID, existingID)
	if err != nil {
		return failed, err
	}
	if !unmodifiedSeed {
		if oldID != "" {
			idMap.Set(oldID, existingID)
		}
		return skipped, nil
	}
	replacement, disposition, err := prepareRecommendedRuleReplacement(ctx, tx, userID, existingID, row, idMap, restoredTags)
	if err != nil {
		return failed, err
	}
	if err := replaceRecommendedAutomationRule(ctx, tx, existingID, userID, replacement, row["updated_at"]); err != nil {
		return failed, err
	}
	if oldID != "" {
		idMap.Set(oldID, existingID)
	}
	return disposition, nil
}

func replaceRecommendedAutomationRule(ctx context.Context, tx pgx.Tx, existingID, userID string, r *model.AutomationRule, updatedAt any) error {
	conditions := []byte(r.Conditions)
	if len(bytes.TrimSpace(conditions)) == 0 || string(bytes.TrimSpace(conditions)) == "null" {
		conditions = []byte("[]")
	}
	actions := []byte(r.Actions)
	if len(bytes.TrimSpace(actions)) == 0 || string(bytes.TrimSpace(actions)) == "null" {
		actions = []byte("[]")
	}
	var condGroups any
	if len(bytes.TrimSpace(r.ConditionGroups)) > 0 && string(bytes.TrimSpace(r.ConditionGroups)) != "null" {
		condGroups = []byte(r.ConditionGroups)
	}
	var branches any
	if len(bytes.TrimSpace(r.Branches)) > 0 && string(bytes.TrimSpace(r.Branches)) != "null" {
		branches = []byte(r.Branches)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE automation_rules
		SET name = $1,
		    is_active = $2,
		    priority = $3,
		    conditions = $4::jsonb,
		    conditions_logic = $5,
		    condition_groups = $6::jsonb,
		    actions = $7::jsonb,
		    branches = $8::jsonb,
		    trigger_event = $9,
		    stop_on_match = $10,
		    apply_retroactively = $11,
		    last_warning_at = $12,
		    last_warning_code = $13,
		    last_warning_message = $14,
		    version = version + 1,
		    updated_at = COALESCE($17::timestamptz, NOW())
		WHERE id = $15 AND user_id = $16 AND is_system = false`,
		r.Name,
		r.IsActive,
		r.Priority,
		conditions,
		r.ConditionsLogic,
		condGroups,
		actions,
		branches,
		r.TriggerEvent,
		r.StopOnMatch,
		r.ApplyRetroactive,
		r.LastWarningAt,
		r.LastWarningCode,
		r.LastWarningMsg,
		existingID,
		userID,
		updatedAt,
	)
	if err != nil {
		return fmt.Errorf("replace recommended automation rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("replace recommended automation rule: target rule %s not updated", existingID)
	}
	return nil
}

func findAutomationRuleForImport(ctx context.Context, tx pgx.Tx, userID string, row map[string]any, isSystem bool) (string, bool, error) {
	var query string
	var args []any
	if isSystem {
		systemType, ok := stringVal(row["system_type"])
		if !ok || strings.TrimSpace(systemType) == "" {
			return "", false, nil
		}
		query = `
			SELECT id::text
			FROM automation_rules
			WHERE user_id = $1 AND is_system = true AND system_type = $2
			LIMIT 1 FOR UPDATE`
		args = []any{userID, systemType}
	} else {
		name, ok := stringVal(row["name"])
		if !ok || strings.TrimSpace(name) == "" {
			return "", false, nil
		}
		query = `
			SELECT id::text
			FROM automation_rules
			WHERE user_id = $1 AND is_system = false AND name = $2
			LIMIT 1 FOR UPDATE`
		args = []any{userID, name}
	}

	var existingID string
	err := tx.QueryRow(ctx, query, args...).Scan(&existingID)
	if err == pgx.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find automation_rules import match: %w", err)
	}
	return existingID, true, nil
}

func updateExistingSystemAutomationRule(ctx context.Context, tx pgx.Tx, existingID, userID string, row map[string]any, insertCols []string) error {
	mutable := map[string]bool{
		"name":                true,
		"is_active":           true,
		"priority":            true,
		"conditions":          true,
		"conditions_logic":    true,
		"condition_groups":    true,
		"actions":             true,
		"trigger_event":       true,
		"stop_on_match":       true,
		"apply_retroactively": true,
		"branches":            true,
	}
	var sets []string
	var args []any
	for _, col := range insertCols {
		if !mutable[col] {
			continue
		}
		val, ok := row[col]
		if !ok {
			continue
		}
		converted, err := convertValue(val, col)
		if err != nil {
			return fmt.Errorf("update automation_rules.%s: %w", col, err)
		}
		args = append(args, converted)
		sets = append(sets, fmt.Sprintf("%s = $%d", pgx.Identifier{col}.Sanitize(), len(args)))
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, row["updated_at"])
	sets = append(sets, "version = version + 1", fmt.Sprintf("updated_at = COALESCE($%d::timestamptz, NOW())", len(args)))
	args = append(args, existingID, userID)
	query := fmt.Sprintf(
		`UPDATE automation_rules SET %s WHERE id = $%d AND user_id = $%d AND is_system = true`,
		strings.Join(sets, ", "),
		len(args)-1,
		len(args),
	)
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update existing system automation rule: %w", err)
	}
	return nil
}
