package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Rule warning codes (automation_rules.last_warning_code). A rule has one
// warning slot; the codes an action sets form its family.
const (
	// RuleWarningGearReferenceInvalid: a set_gear action skipped its gear.
	RuleWarningGearReferenceInvalid = "gear_reference_invalid"
	// RuleWarningTaskNotFound: the run_task schedule is gone or not the
	// rule owner's.
	RuleWarningTaskNotFound = "task_not_found"
	// RuleWarningTaskDisabled: the run_task schedule is switched off.
	RuleWarningTaskDisabled = "task_disabled"
	// RuleWarningTaskNotStartable: the run_task schedule cannot be started
	// by a rule (kind, retired, task not offered or switched off).
	RuleWarningTaskNotStartable = "task_not_startable"
)

// Warning families: the codes one action owns. An action replaces and
// clears only warnings of its own family.
var (
	GearRuleWarnings    = []string{RuleWarningGearReferenceInvalid}
	RunTaskRuleWarnings = []string{RuleWarningTaskNotFound, RuleWarningTaskDisabled, RuleWarningTaskNotStartable}
)

// ruleWarningFamily returns the family of code; a code of no known family
// is a family of its own.
func ruleWarningFamily(code string) []string {
	for _, family := range [][]string{GearRuleWarnings, RunTaskRuleWarnings} {
		if slices.Contains(family, code) {
			return family
		}
	}
	return []string{code}
}

// SetRuleWarning sets the rule's warning when its single slot is empty or
// holds a warning of the same family (the same action): a warning another
// action set stays until that action clears it, so the oldest unresolved
// problem of another action stays visible and no action erases another's
// warning, neither by clearing nor by overwriting.
func (db *DB) SetRuleWarning(ctx context.Context, ruleID, userID, code, message string) error {
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET last_warning_at = NOW(), last_warning_code = $1, last_warning_message = $2
			WHERE id = $3 AND user_id = $4
			  AND (last_warning_code IS NULL OR last_warning_code = ANY($5::text[]))`,
			code, message, ruleID, userID, ruleWarningFamily(code))
		return err
	})
	if err != nil {
		return fmt.Errorf("set rule warning: %w", err)
	}
	return nil
}

// ClearRuleWarningCode clears the rule's warning when its code is one of
// codes, so that an action clears only the warnings it sets itself (its
// family, GearRuleWarnings or RunTaskRuleWarnings).
func (db *DB) ClearRuleWarningCode(ctx context.Context, ruleID, userID string, codes ...string) error {
	if len(codes) == 0 {
		return nil
	}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET last_warning_at = NULL, last_warning_code = NULL, last_warning_message = NULL
			WHERE id = $1 AND user_id = $2 AND last_warning_code = ANY($3::text[])`,
			ruleID, userID, codes)
		return err
	})
	if err != nil {
		return fmt.Errorf("clear rule warning: %w", err)
	}
	return nil
}
