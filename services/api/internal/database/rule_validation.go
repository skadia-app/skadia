package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// validateAutomationRuleJSON is the full stateless save-time check for a
// complete rule: sport taxonomy plus action params and the per-rule webhook cap.
func validateAutomationRuleJSON(input rules.SportTaxonomyRuleJSON) error {
	if err := validateSportTaxonomyRuleJSON(input); err != nil {
		return err
	}
	return rules.ValidateRuleActionParamsJSON(input.Actions, input.Branches)
}

func validateSportTaxonomyRuleJSON(input rules.SportTaxonomyRuleJSON) error {
	return rules.MarkSportTaxonomyValidationError(rules.ValidateSportTaxonomyRuleJSON(input))
}

var (
	// ErrInvalidRuleReference marks a rule action referencing a tag, gear or
	// task schedule that does not exist or belongs to another user, or a
	// schedule a rule cannot start.
	ErrInvalidRuleReference = errors.New("invalid rule reference")
	ErrInvalidRuleSchedule  = fmt.Errorf("%w: task_schedule", ErrInvalidRuleReference)
	// ErrSystemRuleActionsImmutable marks an attempt to change the actions or
	// branches of an editable system rule.
	ErrSystemRuleActionsImmutable = errors.New("system rule actions cannot be changed")
	ErrSystemRuleReadOnly         = errors.New("this system rule is read-only")
)

// IsInvalidRule reports whether err says that a rule itself is wrong. Any other
// error of a check, such as a lost connection, says nothing about the rule.
func IsInvalidRule(err error) bool {
	for _, invalid := range []error{
		ErrSystemRuleActionsImmutable, ErrInvalidRuleReference, ErrRuleReference,
		rules.ErrInvalidActionParams, rules.ErrInvalidConditionValue, rules.ErrWebhookLimitExceeded,
	} {
		if errors.Is(err, invalid) {
			return true
		}
	}
	return false
}

// The workshop also scans nested objects for references when saving. An
// operand must never introduce a lookup outside the typed condition and
// action targets checked by the preview.
func draftGearTargets(r model.AutomationRule) ([]string, error) {
	refs, err := rules.ConditionReferences(r)
	if err != nil {
		return nil, err
	}
	_, ids, _, err := rules.ExtractReferencedActionIDs(r.Actions, r.Branches)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if ref.Kind == "gear" {
			ids = append(ids, ref.ID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	workshopIDs, err := workshopRuleGearIDs(rules.SportTaxonomyRuleJSON{
		Conditions: r.Conditions, ConditionGroups: r.ConditionGroups, Actions: r.Actions, Branches: r.Branches,
	})
	if err != nil || !slices.Equal(ids, workshopIDs) {
		return nil, ErrInvalidRuleReference
	}
	return ids, nil
}

// ValidateDraftTargets uses the save-time reference policies without taking
// workshop locks or reserving capacity for a rule that will never be saved.
func ValidateDraftTargets(ctx context.Context, tx pgx.Tx, userID string, r model.AutomationRule) error {
	ids, err := draftGearTargets(r)
	if err != nil {
		return err
	}
	if len(ids) != 0 {
		var n int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1 AND id=ANY($2::uuid[]) AND `+workshop.ConfirmedSQL, userID, ids).Scan(&n)
		if err != nil {
			return err
		}
		if n != len(ids) {
			return ErrInvalidRuleReference
		}
	}
	return validateRuleReferences(ctx, tx, userID, r.Actions, r.Branches, nil)
}

// validateRuleReferences checks that every tag_id and gear_id referenced by
// the given actions and branches belongs to userID, and that every
// schedule_id (run_task) names a schedule a rule of userID may start: the
// user's own user-scope schedule of kind manual, interval or calendar, not
// retired and not the hidden schedule of a direct start. Disabled schedules
// are accepted; the run is refused when the rule fires. Schedule ids in
// keptScheduleIDs (canonical, already stored in the rule) are not checked.
func validateRuleReferences(ctx context.Context, q Querier, userID string, actions, branches json.RawMessage, keptScheduleIDs []string) error {
	tagIDs, gearIDs, scheduleIDs, err := rules.ExtractReferencedActionIDs(actions, branches)
	if err != nil {
		return fmt.Errorf("validate rule: %w", err)
	}
	scheduleIDs = slices.DeleteFunc(scheduleIDs, func(id string) bool { return slices.Contains(keptScheduleIDs, id) })
	if len(tagIDs) > 0 {
		var n int
		if err := q.QueryRow(ctx,
			`SELECT COUNT(*) FROM tags WHERE user_id = $1 AND id = ANY($2::uuid[])`,
			userID, tagIDs,
		).Scan(&n); err != nil {
			return fmt.Errorf("validate rule tag references: %w", err)
		}
		if n != len(tagIDs) {
			return fmt.Errorf("%w: tag", ErrInvalidRuleReference)
		}
	}
	if len(gearIDs) > 0 {
		var n int
		if err := q.QueryRow(ctx,
			`SELECT COUNT(*) FROM gear WHERE user_id = $1 AND id = ANY($2::uuid[])`,
			userID, gearIDs,
		).Scan(&n); err != nil {
			return fmt.Errorf("validate rule gear references: %w", err)
		}
		if n != len(gearIDs) {
			return fmt.Errorf("%w: gear", ErrInvalidRuleReference)
		}
	}
	if len(scheduleIDs) > 0 {
		var n int
		if err := q.QueryRow(ctx,
			`SELECT COUNT(*) FROM task_schedules
			  WHERE id = ANY($2::uuid[]) AND scope = 'user' AND user_id = $1::uuid
			    AND NOT interactive AND NOT retired AND kind IN ('manual', 'interval', 'calendar')`,
			userID, scheduleIDs,
		).Scan(&n); err != nil {
			return fmt.Errorf("validate rule schedule references: %w", err)
		}
		if n != len(scheduleIDs) {
			return ErrInvalidRuleSchedule
		}
	}
	return nil
}

// enforceActiveWebhookRuleCap rejects saving an active rule with webhook
// actions when the user already has MaxActiveWebhookRulesPerUser other active
// webhook rules. excludeRuleID is the rule being updated ("" on create). A
// transaction-scoped advisory lock serialises concurrent saves per user.
func enforceActiveWebhookRuleCap(ctx context.Context, q Querier, userID, excludeRuleID string, actions, branches json.RawMessage) error {
	if rules.CountWebhookActions(actions, branches) == 0 {
		return nil
	}
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('automation_webhook_cap:' || $1::text))`, userID); err != nil {
		return fmt.Errorf("lock webhook rule cap: %w", err)
	}
	var exclude any
	if excludeRuleID != "" {
		exclude = excludeRuleID
	}
	var count int
	if err := q.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM automation_rules ar
		WHERE ar.user_id = $1
		  AND ar.is_active = true
		  AND ar.id <> COALESCE($2::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
		  AND (
		    EXISTS (
		      SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.actions) = 'array' THEN ar.actions ELSE '[]'::jsonb END) elem
		      WHERE elem->>'action' = 'webhook'
		    )
		    OR EXISTS (
		      SELECT 1
		      FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.branches) = 'array' THEN ar.branches ELSE '[]'::jsonb END) br,
		           jsonb_array_elements(CASE WHEN jsonb_typeof(br->'actions') = 'array' THEN br->'actions' ELSE '[]'::jsonb END) elem
		      WHERE elem->>'action' = 'webhook'
		    )
		  )`, userID, exclude).Scan(&count); err != nil {
		return fmt.Errorf("count active webhook rules: %w", err)
	}
	if count >= rules.MaxActiveWebhookRulesPerUser {
		return fmt.Errorf("%w: max %d active webhook rules per user", rules.ErrWebhookLimitExceeded, rules.MaxActiveWebhookRulesPerUser)
	}
	return nil
}

// CheckRuleEdit refuses an edit that the kind of the rule does not allow.
// effective is the definition the edit leads to.
func CheckRuleEdit(ctx context.Context, q Querier, userID string, current model.AutomationRule, update *model.AutomationRuleUpdate, effective rules.SportTaxonomyRuleJSON) error {
	if IsReadonlySyncRule(current) {
		return ErrSystemRuleReadOnly
	}
	if !current.IsSystem {
		return nil
	}
	return guardSystemRuleActions(ctx, q, userID, current.SystemType, update, current.Actions, current.Branches, effective)
}

// guardSystemRuleActions enforces the edit contract of editable system rules:
// conditions, priority, name and activation may change, actions and branches
// may not (beyond semantically identical resubmission). The commute rule keeps
// its user-managed route branches but may only ever tag the user's own
// "Pendeln" system tag or set the commute flag.
func guardSystemRuleActions(ctx context.Context, q Querier, userID string, sysType *string, update *model.AutomationRuleUpdate, currentActions, currentBranches json.RawMessage, effective rules.SportTaxonomyRuleJSON) error {
	if update.Actions == nil && update.Branches == nil {
		return nil
	}
	if sysType != nil && *sysType == "commute_auto" {
		var pendelTagID string
		err := q.QueryRow(ctx,
			`SELECT id::text FROM tags WHERE user_id = $1 AND system_code = 'is_commute' AND is_system = true`,
			userID,
		).Scan(&pendelTagID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("resolve commute system tag: %w", err)
		}
		var lists [][]map[string]any
		if trimmed := bytes.TrimSpace(effective.Actions); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var flat []map[string]any
			if err := json.Unmarshal(trimmed, &flat); err != nil {
				return fmt.Errorf("%w: undecodable actions", ErrSystemRuleActionsImmutable)
			}
			lists = append(lists, flat)
		}
		if model.HasNonEmptyBranches(effective.Branches) {
			var branches []struct {
				Actions []map[string]any `json:"actions"`
			}
			if err := json.Unmarshal(effective.Branches, &branches); err != nil {
				return fmt.Errorf("%w: undecodable branches", ErrSystemRuleActionsImmutable)
			}
			for _, br := range branches {
				lists = append(lists, br.Actions)
			}
		}
		for _, list := range lists {
			for _, action := range list {
				if !isCanonicalCommuteAction(action, pendelTagID) {
					return fmt.Errorf("%w: the commute rule may only tag activities as commutes", ErrSystemRuleActionsImmutable)
				}
			}
		}
		return nil
	}
	if update.Actions != nil && !jsonActionsEqual(*update.Actions, currentActions) {
		return fmt.Errorf("%w: actions of system rules are fixed", ErrSystemRuleActionsImmutable)
	}
	if update.Branches != nil && (!jsonBranchesEmpty(update.Branches) || !jsonBranchesEmpty(currentBranches)) {
		return fmt.Errorf("%w: system rules cannot have branches", ErrSystemRuleActionsImmutable)
	}
	return nil
}

func isCanonicalCommuteAction(action map[string]any, pendelTagID string) bool {
	name, _ := action["action"].(string)
	params, _ := action["params"].(map[string]any)
	switch name {
	case "add_tag":
		tagID, _ := params["tag_id"].(string)
		return pendelTagID != "" && strings.EqualFold(tagID, pendelTagID)
	case "set_commute":
		v, ok := params["commute"].(bool)
		return ok && v
	case "set_field":
		field, _ := params["field"].(string)
		v, ok := params["value"].(bool)
		return field == "is_commute" && ok && v
	default:
		return false
	}
}

// jsonActionsEqual compares two action arrays semantically (whitespace and key
// order are irrelevant). Absent and null count as an empty array.
func jsonActionsEqual(a, b json.RawMessage) bool {
	left, okA := decodeActionsForCompare(a)
	right, okB := decodeActionsForCompare(b)
	return okA && okB && reflect.DeepEqual(left, right)
}

func decodeActionsForCompare(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []any{}, true
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return nil, false
	}
	return v, true
}

// jsonBranchesEmpty reports whether raw is absent, "", null or [].
func jsonBranchesEmpty(raw json.RawMessage) bool {
	return !model.HasNonEmptyBranches(raw)
}

func isReadonlySyncRuleType(systemType *string) bool {
	if systemType == nil {
		return false
	}
	for _, sync := range readonlySystemModifierTagSyncs() {
		if *systemType == sync.SystemType {
			return true
		}
	}
	return false
}
