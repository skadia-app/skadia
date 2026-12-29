package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

const ruleSelectCols = `id, user_id, name, is_active, priority, conditions, conditions_logic, condition_groups, actions, times_applied, COALESCE(created_at, updated_at), is_system, system_type, trigger_event, stop_on_match, apply_retroactively, last_evaluated_at, last_matched_count, last_warning_at, last_warning_code, last_warning_message, branches, gear_delivery_digest, version, updated_at`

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
		&r.Branches, &digest, &r.Version, &r.UpdatedAt,
	)
	if err != nil {
		return err
	}
	setDeliveryStatus(r, digest)
	return nil
}

// ListRules returns the rules of a user for their evaluation. TimesApplied is
// the stored number, which the read-only rules of system tags do not keep.
func (db *DB) ListRules(ctx context.Context, userID string) ([]model.AutomationRule, error) {
	return db.listRules(ctx, userID, false)
}

// ListRulesWithCounts returns the rules of a user for display. For the read-only
// rules of system tags it counts the assignments of the tag, which reads all of
// them, so an import that lists the rules for every file leaves that out.
func (db *DB) ListRulesWithCounts(ctx context.Context, userID string) ([]model.AutomationRule, error) {
	return db.listRules(ctx, userID, true)
}

func (db *DB) listRules(ctx context.Context, userID string, countTags bool) ([]model.AutomationRule, error) {
	var items []model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		items, err = listRulesOn(ctx, tx, userID, countTags)
		return err
	})
	return items, err
}

func listRulesOn(ctx context.Context, q Querier, userID string, countTags bool) ([]model.AutomationRule, error) {
	var readonlySyncs []systemModifierTagSync
	if countTags {
		readonlySyncs = readonlySystemModifierTagSyncs()
	}
	args := []any{userID}
	caseParts := make([]string, 0, len(readonlySyncs))
	for _, sync := range readonlySyncs {
		systemTypeParam := len(args) + 1
		args = append(args, sync.SystemType)
		codeParam := len(args) + 1
		args = append(args, sync.ModifierKey)
		caseParts = append(caseParts, fmt.Sprintf(
			"WHEN ar.system_type = $%d THEN (SELECT count(*) FROM activity_tags at JOIN tags t ON t.id = at.tag_id WHERE t.user_id = ar.user_id AND t.is_system = true AND t.system_code = $%d)",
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
				        COALESCE(ar.created_at, ar.updated_at), ar.is_system, ar.system_type,
				        ar.trigger_event, ar.stop_on_match, ar.apply_retroactively,
				        ar.last_evaluated_at, ar.last_matched_count,
				        ar.last_warning_at, ar.last_warning_code, ar.last_warning_message,
				        ar.branches, ar.gear_delivery_digest, ar.version, ar.updated_at
				 FROM automation_rules ar WHERE ar.user_id = $1 ORDER BY ar.priority, ar.name, ar.id`, timesAppliedExpr)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	return scanList(rows, scanRuleRow, "rule", "rules")
}

func (db *DB) CreateRule(ctx context.Context, userID string, create *model.AutomationRuleCreate) (*model.AutomationRule, error) {
	var rule *model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		rule, err = db.createRuleOn(ctx, tx, userID, create)
		return err
	})
	return rule, err
}

func (db *DB) CreateRuleTx(ctx context.Context, tx pgx.Tx, userID string, create *model.AutomationRuleCreate) (*model.AutomationRule, error) {
	return db.createRuleOn(ctx, tx, userID, create)
}

func (db *DB) createRuleOn(ctx context.Context, tx pgx.Tx, userID string, create *model.AutomationRuleCreate) (*model.AutomationRule, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("create rule: %w", err)
	}
	q := tx
	condLogic := create.ConditionsLogic
	if condLogic == "" {
		condLogic = "and"
	}
	triggerEvent := create.TriggerEvent
	if triggerEvent == "" {
		triggerEvent = "on_import"
	}
	if err := validateAutomationRuleJSON(rules.SportTaxonomyRuleJSON{
		Conditions:      create.Conditions,
		ConditionGroups: create.ConditionGroups,
		Actions:         create.Actions,
		Branches:        create.Branches,
	}); err != nil {
		return nil, fmt.Errorf("validate rule: %w", err)
	}
	if err := rules.ValidateConditionValuesJSON(create.Conditions, create.ConditionGroups, create.Branches); err != nil {
		return nil, fmt.Errorf("validate rule: %w", err)
	}
	candidate := model.AutomationRule{UserID: userID, Conditions: create.Conditions, ConditionsLogic: condLogic, ConditionGroups: create.ConditionGroups, Actions: create.Actions, Branches: create.Branches, TriggerEvent: triggerEvent}
	if err := normalizeForWrite(ctx, q, userID, &candidate, nil); err != nil {
		return nil, fmt.Errorf("validate rule: %w", err)
	}
	normalized := *create
	normalized.Conditions, normalized.ConditionGroups, normalized.Actions, normalized.Branches = candidate.Conditions, candidate.ConditionGroups, candidate.Actions, candidate.Branches
	create = &normalized
	condLogic = candidate.ConditionsLogic
	if err := validateWorkshopRuleGearTx(ctx, tx, userID, rules.SportTaxonomyRuleJSON{
		Conditions: create.Conditions, ConditionGroups: create.ConditionGroups, Actions: create.Actions, Branches: create.Branches,
	}); err != nil {
		return nil, err
	}
	if err := validateRuleReferences(ctx, q, userID, create.Actions, create.Branches, nil); err != nil {
		return nil, err
	}
	active := create.IsActive == nil || *create.IsActive
	if active {
		if err := enforceActiveWebhookRuleCap(ctx, q, userID, "", create.Actions, create.Branches); err != nil {
			return nil, err
		}
	}
	// Absent, null or empty branches are stored as SQL NULL, never as a JSONB
	// 'null' scalar.
	var branchesArg any
	if model.HasNonEmptyBranches(create.Branches) {
		branchesArg = create.Branches
	}
	var r model.AutomationRule
	err := scanRuleRow(&r, q.QueryRow(ctx,
		`INSERT INTO automation_rules (user_id, name, priority, conditions, conditions_logic, condition_groups, actions, trigger_event, stop_on_match, apply_retroactively, branches, is_active)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		 RETURNING `+ruleSelectCols,
		userID, create.Name, create.Priority, create.Conditions, condLogic, create.ConditionGroups, create.Actions,
		triggerEvent, create.StopOnMatch, create.ApplyRetroactive, branchesArg, active,
	))
	if err != nil {
		return nil, fmt.Errorf("create rule: %w", err)
	}
	if err := RefreshTagAutomationTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	return &r, nil
}

// ErrRuleVersionMismatch accompanies the locked revision that rejected a write.
var ErrRuleVersionMismatch = errors.New("automation rule version mismatch")

func (db *DB) UpdateRule(ctx context.Context, id string, userID string, update *model.AutomationRuleUpdate) (*model.AutomationRule, error) {
	var rule *model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		rule, err = db.updateRuleOn(ctx, tx, id, userID, update)
		return err
	})
	return rule, err
}

func (db *DB) UpdateRuleTx(ctx context.Context, tx pgx.Tx, id string, userID string, update *model.AutomationRuleUpdate) (*model.AutomationRule, error) {
	return db.updateRuleOn(ctx, tx, id, userID, update)
}

func (db *DB) updateRuleOn(ctx context.Context, tx pgx.Tx, id string, userID string, update *model.AutomationRuleUpdate) (*model.AutomationRule, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("update rule: %w", err)
	}
	q := tx
	// Server-side guard: sync rules are fully read-only.
	current, loadErr := scanRule(q.QueryRow(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID))
	if loadErr != nil || current == nil {
		return nil, loadErr
	}
	if update.ExpectedVersion != nil && *update.ExpectedVersion != current.Version {
		return current, ErrRuleVersionMismatch
	}
	currentIsActive, isSystem, sysType := current.IsActive, current.IsSystem, current.SystemType
	currentConditions, currentConditionGroups, currentActions, currentBranches := current.Conditions, current.ConditionGroups, current.Actions, current.Branches
	if isReadonlySyncRuleType(sysType) {
		return nil, fmt.Errorf("this system rule is read-only")
	}
	patch := *update
	if err := rules.RewriteSportTaxonomyUpdate(&patch, current.ConditionsLogic); err != nil {
		return nil, fmt.Errorf("validate rule: %w", rules.MarkSportTaxonomyValidationError(err))
	}
	update = &patch
	branchesSubmitted := update.Branches != nil
	branchesNonEmpty := model.HasNonEmptyBranches(update.Branches)

	effective := rules.SportTaxonomyRuleJSON{
		Conditions:      currentConditions,
		ConditionGroups: currentConditionGroups,
		Actions:         currentActions,
		Branches:        currentBranches,
	}
	if update.Conditions != nil {
		effective.Conditions = *update.Conditions
	}
	if update.ConditionGroups != nil {
		effective.ConditionGroups = *update.ConditionGroups
	}
	if update.Actions != nil {
		effective.Actions = *update.Actions
	}
	if branchesSubmitted {
		if branchesNonEmpty {
			effective.Branches = update.Branches
		} else {
			effective.Branches = nil
		}
	}
	if isSystem {
		if err := guardSystemRuleActions(ctx, q, userID, sysType, update, currentActions, currentBranches, effective); err != nil {
			return nil, err
		}
	}
	if update.RequiresValidation() {
		if err := validateSportTaxonomyRuleJSON(effective); err != nil {
			return nil, fmt.Errorf("validate rule: %w", err)
		}
		if err := rules.ValidateConditionGroupUpdate(update, currentConditionGroups, effective.Branches); err != nil {
			return nil, err
		}
		candidate := *current
		candidate.Conditions, candidate.ConditionGroups, candidate.Actions, candidate.Branches = effective.Conditions, effective.ConditionGroups, effective.Actions, effective.Branches
		if update.TriggerEvent != nil {
			candidate.TriggerEvent = *update.TriggerEvent
		}
		if update.ConditionsLogic != nil {
			candidate.ConditionsLogic = *update.ConditionsLogic
		}
		if err := normalizeForWrite(ctx, q, userID, &candidate, current); err != nil {
			return nil, fmt.Errorf("validate rule: %w", err)
		}
		if patch.Conditions != nil {
			patch.Conditions = &candidate.Conditions
			effective.Conditions = candidate.Conditions
		}
		if patch.ConditionGroups != nil {
			patch.ConditionGroups = &candidate.ConditionGroups
			effective.ConditionGroups = candidate.ConditionGroups
		}
		if patch.Actions != nil {
			patch.Actions = &candidate.Actions
		}
		if patch.ConditionsLogic != nil {
			patch.ConditionsLogic = &candidate.ConditionsLogic
		}
		if branchesNonEmpty {
			patch.Branches = candidate.Branches
		}
		effective.Actions, effective.Branches = candidate.Actions, candidate.Branches
		if err := rules.ValidateWebhookActionCount(effective.Actions, effective.Branches); err != nil {
			return nil, err
		}
	}
	b := newSetBuilder(1)

	if update.Name != nil {
		b.Set("name", *update.Name)
	}
	if update.IsActive != nil {
		b.Set("is_active", *update.IsActive)
	}
	if update.Priority != nil {
		b.Set("priority", *update.Priority)
	}
	if update.Conditions != nil {
		b.Set("conditions", *update.Conditions)
	}
	if update.ConditionsLogic != nil {
		b.Set("conditions_logic", *update.ConditionsLogic)
	}
	if update.ConditionGroups != nil {
		b.Set("condition_groups", *update.ConditionGroups)
	}
	if update.Actions != nil {
		b.Set("actions", *update.Actions)
	}
	if update.TriggerEvent != nil {
		b.Set("trigger_event", *update.TriggerEvent)
	}
	if update.StopOnMatch != nil {
		b.Set("stop_on_match", *update.StopOnMatch)
	}
	if update.ApplyRetroactive != nil {
		b.Set("apply_retroactively", *update.ApplyRetroactive)
	}
	if branchesSubmitted {
		if branchesNonEmpty {
			b.Set("branches", update.Branches)
		} else {
			// "branches": null or [] clears stored branches (SQL NULL).
			b.Set("branches", nil)
		}
	}

	// A schedule the rule already references is not checked again: the rule
	// keeps its run_task action when that schedule was deleted, switched off
	// or changed since, and execution answers with a rule warning. New
	// references are checked in full.
	_, storedGearIDs, storedScheduleIDs, storedErr := rules.ExtractReferencedActionIDs(currentActions, currentBranches)
	if storedErr != nil {
		storedGearIDs, storedScheduleIDs = nil, nil
	}
	if update.RequiresValidation() {
		if err := validateWorkshopRuleGearTx(ctx, tx, userID, effective); err != nil {
			return nil, err
		}
		if err := validateRuleReferences(ctx, q, userID, effective.Actions, effective.Branches, storedScheduleIDs); err != nil {
			return nil, err
		}
	}
	if update.Actions != nil || branchesSubmitted {
		// A changed reference makes a warning about the old one stale.
		_, gearIDs, scheduleIDs, err := rules.ExtractReferencedActionIDs(effective.Actions, effective.Branches)
		if err != nil {
			return nil, fmt.Errorf("validate rule: %w", err)
		}
		var stale []string
		if storedErr != nil || !sameIDSet(storedGearIDs, gearIDs) {
			stale = append(stale, GearRuleWarnings...)
		}
		if storedErr != nil || !sameIDSet(storedScheduleIDs, scheduleIDs) {
			stale = append(stale, RunTaskRuleWarnings...)
		}
		if len(stale) > 0 {
			if _, err := q.Exec(ctx, `
				UPDATE automation_rules
				   SET last_warning_at = NULL, last_warning_code = NULL, last_warning_message = NULL
				 WHERE id = $1 AND user_id = $2 AND last_warning_code = ANY($3::text[])`,
				id, userID, stale); err != nil {
				return nil, fmt.Errorf("clear stale rule warning: %w", err)
			}
		}
	}
	effectiveIsActive := currentIsActive
	if update.IsActive != nil {
		effectiveIsActive = *update.IsActive
	}
	// The cap applies only when this update turns the rule into an active
	// webhook rule that was not counted before (activation of a webhook rule,
	// or adding a first webhook to an active rule). Users already over the cap
	// can still rename, reorder or otherwise edit their existing rules.
	currentCounted := currentIsActive && rules.CountWebhookActions(currentActions, currentBranches) > 0
	if effectiveIsActive && !currentCounted {
		if err := enforceActiveWebhookRuleCap(ctx, q, userID, id, effective.Actions, effective.Branches); err != nil {
			return nil, err
		}
	}

	if !b.HasSets() {
		// No changes
		r, err := scanRule(q.QueryRow(ctx,
			`SELECT `+ruleSelectCols+` FROM automation_rules WHERE id = $1 AND user_id = $2`, id, userID,
		))
		if err != nil {
			return nil, fmt.Errorf("get rule: %w", err)
		}
		return r, nil
	}

	args := append(b.Args(), id, userID)
	query := fmt.Sprintf(
		`UPDATE automation_rules SET %s, version = version + 1, updated_at = NOW() WHERE id = $%d AND user_id = $%d
		 RETURNING `+ruleSelectCols,
		b.Clause(), b.NextIdx(), b.NextIdx()+1,
	)

	r, err := scanRule(q.QueryRow(ctx, query, args...))
	if err != nil {
		return nil, fmt.Errorf("update rule: %w", err)
	}
	if r == nil {
		return nil, nil
	}
	if err := RefreshTagAutomationTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	return r, nil
}

func (db *DB) DeleteRule(ctx context.Context, id string, userID string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		return db.deleteRuleOn(ctx, tx, id, userID)
	})
}

func (db *DB) DeleteRuleTx(ctx context.Context, tx pgx.Tx, id string, userID string) error {
	return db.deleteRuleOn(ctx, tx, id, userID)
}

// GetRuleTx reads the owner's saved rule without leaving a caller's transaction.
func (db *DB) GetRuleTx(ctx context.Context, tx pgx.Tx, id, userID string) (*model.AutomationRule, error) {
	return scanRule(tx.QueryRow(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id = $1 AND user_id = $2`, id, userID))
}

func (db *DB) GetRule(ctx context.Context, id string, userID string) (*model.AutomationRule, error) {
	var rule *model.AutomationRule
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		rule, err = db.GetRuleTx(ctx, tx, id, userID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get rule: %w", err)
	}
	return rule, nil
}

func (db *DB) deleteRuleOn(ctx context.Context, tx pgx.Tx, id string, userID string) error {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	q := tx
	// Server-side guard: system rules cannot be deleted
	var isSystem bool
	if err := q.QueryRow(ctx,
		`SELECT is_system FROM automation_rules WHERE id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&isSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("rule not found")
		}
		return err
	}
	if isSystem {
		return fmt.Errorf("system rules cannot be deleted")
	}

	tag, err := q.Exec(ctx, `DELETE FROM automation_rules WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("rule not found")
	}
	if err := RefreshTagAutomationTx(ctx, tx, userID); err != nil {
		return err
	}
	return nil
}

func (db *DB) IncrementRuleApplied(ctx context.Context, id string, userID string) error {
	err := db.IncrementRuleAppliedBy(ctx, id, userID, 1)
	if err != nil {
		return fmt.Errorf("increment rule applied: %w", err)
	}
	return nil
}

func (db *DB) SetRuleEvaluation(ctx context.Context, ruleID, userID string, matchedCount *int) error {
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if matchedCount == nil {
			_, err := tx.Exec(ctx, `
				UPDATE automation_rules
				SET last_evaluated_at = NOW()
				WHERE id = $1 AND user_id = $2`,
				ruleID, userID)
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET last_evaluated_at = NOW(), last_matched_count = $1
			WHERE id = $2 AND user_id = $3`,
			*matchedCount, ruleID, userID)
		return err
	})
	if err != nil {
		return fmt.Errorf("set rule evaluation: %w", err)
	}
	return nil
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

// sameIDSet reports whether a and b hold the same distinct ids.
func sameIDSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		if !slices.Contains(b, id) {
			return false
		}
	}
	return true
}

// RulePage reads full definitions for delivery status and target checks, but
// skips the display counters. Run both statements in one repeatable snapshot.
func RulePage(ctx context.Context, tx pgx.Tx, userID, query, id string, offset, limit int) ([]model.AutomationRule, int, error) {
	filter := " FROM automation_rules WHERE user_id = $1"
	args := []any{userID}
	switch {
	case id != "":
		filter += " AND id = $2"
		args = append(args, id)
	case query != "":
		filter += " AND name ILIKE $2"
		args = append(args, "%"+EscapeLike(query)+"%")
	}
	var total int
	if err := tx.QueryRow(ctx, "SELECT count(*)"+filter, args...).Scan(&total); err != nil || offset >= total {
		return nil, total, err
	}
	order := fmt.Sprintf(" ORDER BY priority, name, id LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	rows, err := tx.Query(ctx, "SELECT "+ruleSelectCols+filter+order, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	items, err := scanList(rows, scanRuleRow, "rule", "rules")
	return items, total, err
}

// IsReadonlySyncRule matches the guard used for rule updates.
func IsReadonlySyncRule(rule model.AutomationRule) bool {
	return isReadonlySyncRuleType(rule.SystemType)
}
