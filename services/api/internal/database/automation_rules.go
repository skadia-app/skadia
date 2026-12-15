package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const ruleSelectCols = `id, user_id, name, is_active, priority, conditions, conditions_logic, condition_groups, actions, times_applied, created_at, is_system, system_type, trigger_event, stop_on_match, apply_retroactively, last_evaluated_at, last_matched_count, last_warning_at, last_warning_code, last_warning_message, branches, gear_delivery_digest`

func scanRule(row pgx.Row) (*model.AutomationRule, error) {
	return scanOptionalRow(row, scanRuleRow)
}

func scanRuleRow(r *model.AutomationRule, row pgx.Row) error {
	var digest []byte
	err := row.Scan(
		&r.ID, &r.UserID, &r.Name, &r.IsActive, &r.Priority,
		&r.Conditions, &r.ConditionsLogic, &r.ConditionGroups,
		&r.Actions, &r.TimesApplied, &r.CreatedAt,
		&r.IsSystem, &r.SystemType,
		&r.TriggerEvent, &r.StopOnMatch, &r.ApplyRetroactive,
		&r.LastEvaluatedAt, &r.LastMatchedCount,
		&r.LastWarningAt, &r.LastWarningCode, &r.LastWarningMsg,
		&r.Branches, &digest,
	)
	if err != nil {
		return err
	}
	setDeliveryStatus(r, digest)
	return nil
}

func (db *DB) ListRules(ctx context.Context, userID string) ([]model.AutomationRule, error) {
	var items []model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		items, err = db.listRulesOn(ctx, tx, userID)
		return err
	})
	return items, err
}

func (db *DB) listRulesOn(ctx context.Context, q Querier, userID string) ([]model.AutomationRule, error) {
	readonlySyncs := readonlySystemModifierTagSyncs()
	args := []any{userID}
	caseParts := make([]string, 0, len(readonlySyncs))
	for _, sync := range readonlySyncs {
		systemTypeParam := len(args) + 1
		args = append(args, sync.SystemType)
		codeParam := len(args) + 1
		args = append(args, sync.ModifierKey)
		caseParts = append(caseParts, fmt.Sprintf(
			"WHEN ar.system_type = $%d THEN COALESCE((SELECT t.activity_count FROM tags t WHERE t.user_id = ar.user_id AND t.is_system = true AND t.system_code = $%d LIMIT 1), 0)",
			systemTypeParam, codeParam,
		))
	}
	timesAppliedExpr := "ar.times_applied"
	if len(caseParts) > 0 {
		timesAppliedExpr = "CASE " + strings.Join(caseParts, " ") + " ELSE ar.times_applied END"
	}
	query := fmt.Sprintf(`SELECT ar.id, ar.user_id, ar.name, ar.is_active, ar.priority,
			        ar.conditions, ar.conditions_logic, ar.condition_groups, ar.actions,
				        %s,
				        ar.created_at, ar.is_system, ar.system_type,
				        ar.trigger_event, ar.stop_on_match, ar.apply_retroactively,
				        ar.last_evaluated_at, ar.last_matched_count,
				        ar.last_warning_at, ar.last_warning_code, ar.last_warning_message,
				        ar.branches,ar.gear_delivery_digest
				 FROM automation_rules ar WHERE ar.user_id = $1 ORDER BY ar.priority, ar.name, ar.id`, timesAppliedExpr)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	return scanList(rows, scanRuleRow, "rule", "rules")
}

func (db *DB) GetRule(ctx context.Context, id string, userID string) (*model.AutomationRule, error) {
	var rule *model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		rule, err = scanRule(tx.QueryRow(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id = $1 AND user_id = $2`, id, userID))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get rule: %w", err)
	}
	return rule, nil
}

// GetRuleBySystemType returns the first is_system rule with the given system_type for a user.
// Returns nil, nil when no such rule exists.
func (db *DB) GetRuleBySystemType(ctx context.Context, userID, systemType string) (*model.AutomationRule, error) {
	var rule *model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		rule, err = db.getRuleBySystemTypeOn(ctx, tx, userID, systemType)
		return err
	})
	return rule, err
}

func (db *DB) getRuleBySystemTypeOn(ctx context.Context, q Querier, userID, systemType string) (*model.AutomationRule, error) {
	r, err := scanRule(q.QueryRow(ctx,
		`SELECT `+ruleSelectCols+`
		 FROM automation_rules
		 WHERE user_id = $1 AND system_type = $2 AND is_system = true
		 LIMIT 1`,
		userID, systemType,
	))
	if err != nil {
		return nil, fmt.Errorf("get rule by system type: %w", err)
	}
	return r, nil
}
