package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

var (
	// ErrSystemTagNameImmutable is returned when a caller attempts to rename a system tag.
	ErrSystemTagNameImmutable = errors.New("system tag name cannot be changed")
	// ErrSystemTagFieldImmutable is returned when a caller attempts to mutate a
	// non-presentation field (location, category, conditions, is_auto, is_system,
	// system_code) on a system tag.
	ErrSystemTagFieldImmutable = errors.New("only color, text_color, and description can be updated on system tags")
	// ErrSystemTagProtected is returned when a caller attempts to delete a system tag.
	ErrSystemTagProtected = errors.New("system tag cannot be deleted")
	// ErrTagNameConflict is returned when a tag insert/rename violates UNIQUE(user_id, name).
	ErrTagNameConflict = errors.New("tag name already exists")
)

// LockUserTagAutomationLifecycleTx acquires a per-user transaction-scoped
// advisory lock serializing tag lifecycle mutations (update/rename/delete/merge)
// and automation rule mutations (create/update/delete/seed/commute/restore),
// including RefreshTagAutomationTx.
//
// Global lock hierarchy: always acquire this advisory lock BEFORE locking
// activities, tags, or automation_rules rows.
func LockUserTagAutomationLifecycleTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('skadia_tag_automation_lifecycle'), hashtext($1::text))`,
		userID,
	); err != nil {
		return fmt.Errorf("lock user tag automation lifecycle: %w", err)
	}
	return nil
}

// TagRuleRef identifies an automation rule referencing a tag.
type TagRuleRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TagMergeRuleConflict describes why an automation rule blocks merging a source tag into a target tag.
type TagMergeRuleConflict struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// TagMergeConflictError is returned by MergeTag/MergeTagTx when a merge cannot proceed safely.
type TagMergeConflictError struct {
	Reason           string
	ConflictingRules []TagMergeRuleConflict
}

func (e *TagMergeConflictError) Error() string {
	return e.Reason
}

// TagMergePreview summarizes the impact and potential conflicts of merging sourceTagID into targetTagID.
type TagMergePreview struct {
	ActivityAssignments       int                    `json:"activity_assignments"`
	TransferableAssignments   int                    `json:"transferable_assignments"`
	AlreadyPresentAssignments int                    `json:"already_present_assignments"`
	DiscardedAssignments      int                    `json:"discarded_assignments"`
	RouteLinks                int                    `json:"route_links"`
	SourceHasZone             bool                   `json:"source_has_zone"`
	TargetHasZone             bool                   `json:"target_has_zone"`
	AffectedRules             []TagRuleRef           `json:"affected_rules"`
	BlockedReason             *string                `json:"blocked_reason,omitempty"`
	ConflictingRules          []TagMergeRuleConflict `json:"conflicting_rules,omitempty"`
}

// MergeTagResult captures the surviving target tag together with the complete
// pre-merge activity snapshots needed for unbounded post-commit reconciliation.
type MergeTagResult struct {
	Tag              *model.Tag
	AffectedIDs      []string
	BeforeSnapshots  map[string]*model.Activity
	TargetIsModifier bool
	RecheckUsers     []string
}

// IsSystemModifierCode reports whether systemCode is one of the registry-backed
// activity modifier system codes (is_indoor, is_commute, is_virtual, is_electric).
func IsSystemModifierCode(systemCode string) bool {
	if systemCode == "" {
		return false
	}
	_, ok := tags.SystemTagSyncByModifierKey(systemCode)
	return ok
}

// GetSystemTagByCodeTx resolves a user's system tag by its stable system_code.
func GetSystemTagByCodeTx(ctx context.Context, q Querier, userID, systemCode string) (id, name string, err error) {
	err = q.QueryRow(ctx, `
		SELECT id::text, name
		FROM tags
		WHERE user_id = $1 AND system_code = $2 AND is_system = true`,
		userID, systemCode,
	).Scan(&id, &name)
	return id, name, err
}

// GetSystemTagIDByCode returns the tag ID for a user's system tag by system_code.
func (db *DB) GetSystemTagIDByCode(ctx context.Context, userID, systemCode string) (string, error) {
	id, _, err := GetSystemTagByCodeTx(ctx, db.Pool, userID, systemCode)
	return id, err
}

// EnsureSystemTagTx ensures a system tag with systemCode exists for userID via
// skadia_ensure_system_tag (anti-hijacking with bounded name disambiguation)
// and returns its (id, liveName).
func EnsureSystemTagTx(ctx context.Context, q Querier, userID, systemCode, defaultName, color, textColor, category, description string) (id, name string, err error) {
	if category == "" {
		category = "system"
	}
	if err := q.QueryRow(ctx, `
		SELECT skadia_ensure_system_tag($1::uuid, $2, $3, $4, $5, $6, $7)::text`,
		userID, systemCode, defaultName, color, textColor, category, description,
	).Scan(&id); err != nil {
		return "", "", fmt.Errorf("ensure system tag %s: %w", systemCode, err)
	}
	if err := q.QueryRow(ctx, `SELECT name FROM tags WHERE id = $1 AND user_id = $2`, id, userID).Scan(&name); err != nil {
		return "", "", fmt.Errorf("load ensured system tag %s name: %w", systemCode, err)
	}
	return id, name, nil
}

// RefreshTagAutomationTx recomputes tags.has_automation for userID inside tx
// using structured, jsonb_typeof-guarded JSONB inspection covering:
//  1. active add_tag actions in effective actions (branches if non-empty, else actions),
//  2. positive modifier actions (set_commute/set_indoor/set_electric/set_virtual/set_field),
//  3. active *_sync system rules (electric_sync/indoor_sync/virtual_sync).
//
// Callers must hold LockUserTagAutomationLifecycleTx for userID so concurrent
// rule and tag lifecycle transactions cannot commit an outdated automation snapshot.
// Sets app.current_user_id locally in tx because automation_rules enforces FORCE RLS.
func RefreshTagAutomationTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return fmt.Errorf("refresh tag automation: set RLS context: %w", err)
	}
	// Lock user's tag rows in deterministic PK order before updating has_automation.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE user_id = $1 ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
		return fmt.Errorf("refresh tag automation: lock tags: %w", err)
	}
	_, err := tx.Exec(ctx, `
		UPDATE tags t
		SET has_automation = EXISTS (
			SELECT 1
			FROM automation_rules ar
			WHERE ar.user_id = t.user_id
			  AND ar.is_active = true
			  AND (
				  (
					  ar.is_system = true
					  AND (
						  (t.system_code = 'is_electric' AND ar.system_type = 'electric_sync')
						  OR (t.system_code = 'is_indoor' AND ar.system_type = 'indoor_sync')
						  OR (t.system_code = 'is_virtual' AND ar.system_type = 'virtual_sync')
					  )
				  )
				  OR EXISTS (
					  SELECT 1
					  FROM (
						  SELECT elem
						  FROM jsonb_array_elements(
							  CASE
								  WHEN jsonb_typeof(ar.branches) = 'array' AND jsonb_array_length(ar.branches) > 0 THEN '[]'::jsonb
								  WHEN jsonb_typeof(ar.actions) = 'array' THEN ar.actions
								  ELSE '[]'::jsonb
							  END
						  ) AS elem
						  UNION ALL
						  SELECT act_elem AS elem
						  FROM jsonb_array_elements(
							  CASE
								  WHEN jsonb_typeof(ar.branches) = 'array' AND jsonb_array_length(ar.branches) > 0 THEN ar.branches
								  ELSE '[]'::jsonb
							  END
						  ) AS br
						  CROSS JOIN LATERAL jsonb_array_elements(
							  CASE
								  WHEN jsonb_typeof(br) = 'object' AND jsonb_typeof(br->'actions') = 'array' THEN br->'actions'
								  ELSE '[]'::jsonb
							  END
						  ) AS act_elem
					  ) AS eff_actions
					  WHERE jsonb_typeof(eff_actions.elem) = 'object'
						AND jsonb_typeof(eff_actions.elem->'params') = 'object'
						AND (
							(
								eff_actions.elem->>'action' = 'add_tag'
								AND lower(COALESCE(eff_actions.elem->'params'->>'tag_id', '')) = lower(t.id::text)
							)
							OR (
								t.system_code = 'is_commute'
								AND (
									(
										eff_actions.elem->>'action' = 'set_commute'
										AND (
											eff_actions.elem->'params'->'commute' = 'true'::jsonb
											OR (NOT (eff_actions.elem->'params' ? 'commute') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
										)
									)
									OR (
										eff_actions.elem->>'action' = 'set_field'
										AND eff_actions.elem->'params'->>'field' = 'is_commute'
										AND eff_actions.elem->'params'->'value' = 'true'::jsonb
									)
								)
							)
							OR (
								t.system_code = 'is_indoor'
								AND (
									(
										eff_actions.elem->>'action' = 'set_indoor'
										AND (
											eff_actions.elem->'params'->'indoor' = 'true'::jsonb
											OR (NOT (eff_actions.elem->'params' ? 'indoor') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
										)
									)
									OR (
										eff_actions.elem->>'action' = 'set_field'
										AND eff_actions.elem->'params'->>'field' = 'is_indoor'
										AND eff_actions.elem->'params'->'value' = 'true'::jsonb
									)
								)
							)
							OR (
								t.system_code = 'is_electric'
								AND (
									(
										eff_actions.elem->>'action' = 'set_electric'
										AND (
											eff_actions.elem->'params'->'electric' = 'true'::jsonb
											OR (NOT (eff_actions.elem->'params' ? 'electric') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
										)
									)
									OR (
										eff_actions.elem->>'action' = 'set_field'
										AND eff_actions.elem->'params'->>'field' = 'is_electric'
										AND eff_actions.elem->'params'->'value' = 'true'::jsonb
									)
								)
							)
							OR (
								t.system_code = 'is_virtual'
								AND (
									(
										eff_actions.elem->>'action' = 'set_virtual'
										AND (
											eff_actions.elem->'params'->'virtual' = 'true'::jsonb
											OR (NOT (eff_actions.elem->'params' ? 'virtual') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
										)
									)
									OR (
										eff_actions.elem->>'action' = 'set_field'
										AND eff_actions.elem->'params'->>'field' = 'is_virtual'
										AND eff_actions.elem->'params'->'value' = 'true'::jsonb
									)
								)
							)
						)
				  )
			  )
		)
		WHERE t.user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("refresh tag automation state: %w", err)
	}
	return nil
}

// RefreshTagAutomation recomputes tags.has_automation inside a serialized
// user-scoped transaction.
func (db *DB) RefreshTagAutomation(ctx context.Context, userID string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		return RefreshTagAutomationTx(ctx, tx, userID)
	})
}

const tagAutomationRuleRefsWhereSQL = `
	ar.user_id = $1
	AND (
		-- Flat actions
		EXISTS (
			SELECT 1
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.actions) = 'array' THEN ar.actions ELSE '[]'::jsonb END) AS act
			WHERE jsonb_typeof(act) = 'object'
			  AND act->>'action' IN ('add_tag', 'remove_tag')
			  AND jsonb_typeof(act->'params') = 'object'
			  AND $2 <> ''
			  AND lower(COALESCE(act->'params'->>'tag_id', '')) = lower($2)
		)
		-- Branch actions
		OR EXISTS (
			SELECT 1
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.branches) = 'array' THEN ar.branches ELSE '[]'::jsonb END) AS br
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(br) = 'object' AND jsonb_typeof(br->'actions') = 'array' THEN br->'actions' ELSE '[]'::jsonb END) AS act
			WHERE jsonb_typeof(act) = 'object'
			  AND act->>'action' IN ('add_tag', 'remove_tag')
			  AND jsonb_typeof(act->'params') = 'object'
			  AND $2 <> ''
			  AND lower(COALESCE(act->'params'->>'tag_id', '')) = lower($2)
		)
		-- Flat conditions (UUID or exact legacy tag name)
		OR EXISTS (
			SELECT 1
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.conditions) = 'array' THEN ar.conditions ELSE '[]'::jsonb END) AS c
			WHERE jsonb_typeof(c) = 'object'
			  AND c->>'field' IN ('has_tag', 'tags')
			  AND (
				  (jsonb_typeof(c->'value') = 'string' AND (
					  ($2 <> '' AND lower(btrim(c->>'value')) = lower($2))
					  OR ($3 <> '' AND c->>'value' = $3)
				  ))
				  OR (jsonb_typeof(c->'value') = 'array' AND EXISTS (
					  SELECT 1 FROM jsonb_array_elements_text(c->'value') AS v(val)
					  WHERE ($2 <> '' AND lower(btrim(v.val)) = lower($2))
					     OR ($3 <> '' AND v.val = $3)
				  ))
			  )
		)
		-- Top-level condition_groups (UUID or exact legacy tag name)
		OR EXISTS (
			SELECT 1
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.condition_groups) = 'array' THEN ar.condition_groups ELSE '[]'::jsonb END) AS grp
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(grp) = 'object' AND jsonb_typeof(grp->'conditions') = 'array' THEN grp->'conditions' ELSE '[]'::jsonb END) AS c
			WHERE jsonb_typeof(c) = 'object'
			  AND c->>'field' IN ('has_tag', 'tags')
			  AND (
				  (jsonb_typeof(c->'value') = 'string' AND (
					  ($2 <> '' AND lower(btrim(c->>'value')) = lower($2))
					  OR ($3 <> '' AND c->>'value' = $3)
				  ))
				  OR (jsonb_typeof(c->'value') = 'array' AND EXISTS (
					  SELECT 1 FROM jsonb_array_elements_text(c->'value') AS v(val)
					  WHERE ($2 <> '' AND lower(btrim(v.val)) = lower($2))
					     OR ($3 <> '' AND v.val = $3)
				  ))
			  )
		)
		-- Branch condition_groups (UUID or exact legacy tag name)
		OR EXISTS (
			SELECT 1
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(ar.branches) = 'array' THEN ar.branches ELSE '[]'::jsonb END) AS br
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(br) = 'object' AND jsonb_typeof(br->'condition_groups') = 'array' THEN br->'condition_groups' ELSE '[]'::jsonb END) AS grp
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(grp) = 'object' AND jsonb_typeof(grp->'conditions') = 'array' THEN grp->'conditions' ELSE '[]'::jsonb END) AS c
			WHERE jsonb_typeof(c) = 'object'
			  AND c->>'field' IN ('has_tag', 'tags')
			  AND (
				  (jsonb_typeof(c->'value') = 'string' AND (
					  ($2 <> '' AND lower(btrim(c->>'value')) = lower($2))
					  OR ($3 <> '' AND c->>'value' = $3)
				  ))
				  OR (jsonb_typeof(c->'value') = 'array' AND EXISTS (
					  SELECT 1 FROM jsonb_array_elements_text(c->'value') AS v(val)
					  WHERE ($2 <> '' AND lower(btrim(v.val)) = lower($2))
					     OR ($3 <> '' AND v.val = $3)
				  ))
			  )
		)
	)`

// ListTagAutomationRuleRefsTx returns all automation rules owned by userID that
// reference tagID (or its current exact tag name for transitional has_tag/tags
// conditions) via structured JSONB fields (actions, branches, conditions,
// condition_groups). Sets app.current_user_id locally inside tx.
func ListTagAutomationRuleRefsTx(ctx context.Context, tx pgx.Tx, userID, tagID string) ([]TagRuleRef, error) {
	var tagName string
	if err := tx.QueryRow(ctx, `SELECT name FROM tags WHERE id = $1 AND user_id = $2`, tagID, userID).Scan(&tagName); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("list tag rule refs: load tag name: %w", err)
	}
	return listTagAutomationRuleRefsWithNameTx(ctx, tx, userID, tagID, tagName)
}

func listTagAutomationRuleRefsWithNameTx(ctx context.Context, tx pgx.Tx, userID, tagID, tagName string) ([]TagRuleRef, error) {
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return nil, fmt.Errorf("list tag rule refs: set RLS context: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT ar.id::text, ar.name
		FROM automation_rules ar
		WHERE `+tagAutomationRuleRefsWhereSQL+`
		ORDER BY ar.id`,
		userID, tagID, tagName,
	)
	if err != nil {
		return nil, fmt.Errorf("list tag rule refs: %w", err)
	}
	defer rows.Close()
	refs := make([]TagRuleRef, 0)
	for rows.Next() {
		var r TagRuleRef
		if err := rows.Scan(&r.ID, &r.Name); err != nil {
			return nil, fmt.Errorf("scan tag rule ref: %w", err)
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tag rule refs: %w", err)
	}
	return refs, nil
}

// rewriteTagNameInAutomationRulesTx rewrites exact legacy tag-name references in
// has_tag/tags conditions (flat conditions, condition_groups, and branch
// condition_groups) from oldName to newName inside tx. UUID-based references are
// preserved unchanged. Callers must hold LockUserTagAutomationLifecycleTx.
func rewriteTagNameInAutomationRulesTx(ctx context.Context, tx pgx.Tx, userID, oldName, newName string) error {
	if oldName == "" || newName == "" || oldName == newName {
		return nil
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return fmt.Errorf("rename tag rules: set RLS context: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT ar.id::text, ar.conditions, ar.condition_groups, ar.branches
		FROM automation_rules ar
		WHERE `+tagAutomationRuleRefsWhereSQL+`
		ORDER BY ar.id
		FOR UPDATE`,
		userID, "", oldName,
	)
	if err != nil {
		return fmt.Errorf("rename tag rules: load rules: %w", err)
	}
	type ruleSlice struct {
		id              string
		conditions      json.RawMessage
		conditionGroups json.RawMessage
		branches        json.RawMessage
	}
	var loaded []ruleSlice
	for rows.Next() {
		var r ruleSlice
		if err := rows.Scan(&r.id, &r.conditions, &r.conditionGroups, &r.branches); err != nil {
			rows.Close()
			return fmt.Errorf("rename tag rules: scan rule: %w", err)
		}
		loaded = append(loaded, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("rename tag rules: iterate rules: %w", err)
	}

	for _, r := range loaded {
		newConds, cChanged, _, err := rewriteTagRefInConditionsJSON(r.conditions, "", "", oldName, newName)
		if err != nil {
			return fmt.Errorf("rename tag rules: rewrite conditions for %s: %w", r.id, err)
		}
		newGroups, gChanged, _, err := rewriteTagRefInConditionGroupsJSON(r.conditionGroups, "", "", oldName, newName)
		if err != nil {
			return fmt.Errorf("rename tag rules: rewrite condition_groups for %s: %w", r.id, err)
		}
		newBranches, _, _, bChanged, err := rewriteTagRefInBranchesJSON(r.branches, "", "", oldName, newName)
		if err != nil {
			return fmt.Errorf("rename tag rules: rewrite branches for %s: %w", r.id, err)
		}
		if !cChanged && !gChanged && !bChanged {
			continue
		}
		if _, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET conditions = $1,
			    condition_groups = $2,
			    branches = $3
			WHERE id = $4 AND user_id = $5`,
			newConds, newGroups, newBranches, r.id, userID,
		); err != nil {
			return fmt.Errorf("rename tag rules: update rule %s: %w", r.id, err)
		}
	}
	return nil
}

type rewrittenMergeRule struct {
	rule model.AutomationRule
}

// planMergeTagRulesTx loads all user rules referencing sourceTagID (or exact
// sourceName in transitional has_tag/tags conditions), rewrites every reference
// to targetTagID / targetName (preserving UUID vs exact-name representation and
// deduplicating only newly converged target actions), validates each rewritten
// rule through the full write contract, and verifies read-only and
// post-normalization system-rule action immutability.
func planMergeTagRulesTx(
	ctx context.Context,
	tx pgx.Tx,
	userID, sourceTagID, sourceName, targetTagID, targetName string,
	targetIsSystem bool,
	targetCategory string,
	forUpdate bool,
) ([]TagRuleRef, []rewrittenMergeRule, []TagMergeRuleConflict, error) {
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return nil, nil, nil, fmt.Errorf("plan merge rules: set RLS context: %w", err)
	}
	query := `
		SELECT ar.id::text, ar.user_id::text, ar.name, ar.is_active, ar.priority,
		       ar.conditions, ar.conditions_logic, ar.condition_groups, ar.actions,
		       ar.times_applied, ar.created_at, ar.is_system, ar.system_type,
		       ar.trigger_event, ar.stop_on_match, ar.apply_retroactively,
		       ar.branches
		FROM automation_rules ar
		WHERE ` + tagAutomationRuleRefsWhereSQL + `
		ORDER BY ar.id`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	rows, err := tx.Query(ctx, query, userID, sourceTagID, sourceName)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load rules referencing source tag: %w", err)
	}
	var loaded []model.AutomationRule
	for rows.Next() {
		var r model.AutomationRule
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.Name, &r.IsActive, &r.Priority,
			&r.Conditions, &r.ConditionsLogic, &r.ConditionGroups, &r.Actions,
			&r.TimesApplied, &r.CreatedAt, &r.IsSystem, &r.SystemType,
			&r.TriggerEvent, &r.StopOnMatch, &r.ApplyRetroactive,
			&r.Branches,
		); err != nil {
			rows.Close()
			return nil, nil, nil, fmt.Errorf("scan rule referencing source tag: %w", err)
		}
		loaded = append(loaded, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("iterate rules referencing source tag: %w", err)
	}

	refs := make([]TagRuleRef, 0, len(loaded))
	rewritten := make([]rewrittenMergeRule, 0, len(loaded))
	var conflicts []TagMergeRuleConflict
	srcLower := strings.ToLower(strings.TrimSpace(sourceTagID))
	tgtLower := strings.ToLower(strings.TrimSpace(targetTagID))

	for _, orig := range loaded {
		refs = append(refs, TagRuleRef{ID: orig.ID, Name: orig.Name})

		// 1. Read-only system sync rules cannot be modified at all.
		if isReadonlySyncRuleType(orig.SystemType) {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "system_rule_actions_immutable"})
			continue
		}

		next := orig
		var actionsMutated bool

		newActions, actChanged, err := rewriteTagIDInActionsJSON(orig.Actions, srcLower, tgtLower)
		if err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "invalid_actions"})
			continue
		}
		if actChanged {
			next.Actions = newActions
			actionsMutated = true
		}

		newConds, _, condRefsTarget, err := rewriteTagRefInConditionsJSON(orig.Conditions, srcLower, tgtLower, sourceName, targetName)
		if err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "invalid_conditions"})
			continue
		}
		next.Conditions = newConds

		newGroups, _, grpRefsTarget, err := rewriteTagRefInConditionGroupsJSON(orig.ConditionGroups, srcLower, tgtLower, sourceName, targetName)
		if err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "invalid_condition_groups"})
			continue
		}
		next.ConditionGroups = newGroups

		newBranches, brActChanged, brCondRefsTarget, _, err := rewriteTagRefInBranchesJSON(orig.Branches, srcLower, tgtLower, sourceName, targetName)
		if err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "invalid_branches"})
			continue
		}
		if brActChanged {
			actionsMutated = true
		}
		next.Branches = newBranches

		// 2. Weather system tag cannot be referenced by has_tag/tags on an on_import rule.
		if targetIsSystem && targetCategory == "weather" && orig.TriggerEvent == "on_import" && (condRefsTarget || grpRefsTarget || brCondRefsTarget) {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "field_trigger"})
			continue
		}

		// 3. Reject contradictory add_tag + remove_tag for the target tag in the same action list or branch.
		if ruleHasContradictoryTagActions(next.Actions, next.Branches, tgtLower) {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "conflicting_tag_actions"})
			continue
		}

		// 4. Full write contract: sport taxonomy, normalization (emits action_conflicts_tag on
		//    modifier vs tag conflicts), webhook cap, and reference ownership validation.
		effectiveBeforeNorm := rules.SportTaxonomyRuleJSON{
			Conditions:      next.Conditions,
			ConditionGroups: next.ConditionGroups,
			Actions:         next.Actions,
			Branches:        next.Branches,
		}
		if err := validateSportTaxonomyRuleJSON(effectiveBeforeNorm); err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: mergeRuleConflictReason(err)})
			continue
		}
		if err := normalizeForWrite(ctx, tx, userID, &next); err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: mergeRuleConflictReason(err)})
			continue
		}
		if err := rules.ValidateWebhookActionCount(next.Actions, next.Branches); err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: mergeRuleConflictReason(err)})
			continue
		}
		_, _, storedScheduleIDs, storedErr := rules.ExtractReferencedActionIDs(orig.Actions, orig.Branches)
		if storedErr != nil {
			storedScheduleIDs = nil
		}
		if err := validateRuleReferences(ctx, tx, userID, next.Actions, next.Branches, storedScheduleIDs); err != nil {
			conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: mergeRuleConflictReason(err)})
			continue
		}

		// 5. System rule action immutability checked AFTER normalization so normalization
		//    cannot silently alter immutable system-rule actions either.
		if orig.IsSystem {
			actionsCopy := next.Actions
			effectiveAfterNorm := rules.SportTaxonomyRuleJSON{
				Conditions:      next.Conditions,
				ConditionGroups: next.ConditionGroups,
				Actions:         next.Actions,
				Branches:        next.Branches,
			}
			guardUpdate := &model.AutomationRuleUpdate{
				Actions:  &actionsCopy,
				Branches: next.Branches,
			}
			if actionsMutated ||
				!jsonActionsEqual(orig.Actions, next.Actions) ||
				!jsonBranchActionsEqual(orig.Branches, next.Branches) ||
				guardSystemRuleActions(ctx, tx, userID, orig.SystemType, guardUpdate, orig.Actions, orig.Branches, effectiveAfterNorm) != nil {
				conflicts = append(conflicts, TagMergeRuleConflict{ID: orig.ID, Name: orig.Name, Reason: "system_rule_actions_immutable"})
				continue
			}
		}

		rewritten = append(rewritten, rewrittenMergeRule{rule: next})
	}

	return refs, rewritten, conflicts, nil
}

func mergeRuleConflictReason(err error) string {
	if ve, ok := errors.AsType[*rules.ValidationError](err); ok {
		return ve.Code
	}
	if errors.Is(err, rules.ErrActionConflictsTag) {
		return "action_conflicts_tag"
	}
	if errors.Is(err, rules.ErrWebhookLimitExceeded) {
		return "webhook_limit"
	}
	if errors.Is(err, ErrInvalidRuleReference) || errors.Is(err, ErrRuleReference) {
		return "invalid_reference"
	}
	return err.Error()
}

// jsonBranchActionsEqual reports whether two branch arrays have semantically
// identical action lists at every branch index.
func jsonBranchActionsEqual(a, b json.RawMessage) bool {
	leftEmpty := !model.HasNonEmptyBranches(a)
	rightEmpty := !model.HasNonEmptyBranches(b)
	if leftEmpty && rightEmpty {
		return true
	}
	if leftEmpty != rightEmpty {
		return false
	}
	var left, right []struct {
		Actions json.RawMessage `json:"actions"`
	}
	if err := json.Unmarshal(a, &left); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &right); err != nil {
		return false
	}
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if !jsonActionsEqual(left[i].Actions, right[i].Actions) {
			return false
		}
	}
	return true
}

// GetTagMergePreview returns the impact and rule-conflict preview for merging
// sourceTagID into targetTagID without mutating any data.
func (db *DB) GetTagMergePreview(ctx context.Context, userID, targetTagID, sourceTagID string) (*TagMergePreview, error) {
	if targetTagID == sourceTagID {
		return nil, fmt.Errorf("target and source tag must differ")
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("merge preview: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var targetName, targetCategory string
	var targetIsSystem bool
	var targetSystemCode *string
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, category, system_code FROM tags WHERE id = $1 AND user_id = $2`,
		targetTagID, userID,
	).Scan(&targetName, &targetIsSystem, &targetCategory, &targetSystemCode); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("merge preview: load target tag: %w", err)
	}
	var sourceName string
	var sourceIsSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	).Scan(&sourceName, &sourceIsSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("merge preview: load source tag: %w", err)
	}

	targetCode := ""
	if targetIsSystem && targetSystemCode != nil {
		targetCode = *targetSystemCode
	}
	onlySportType := ""
	modifierCol := ""
	if sync, isModifier := tags.SystemTagSyncByModifierKey(targetCode); isModifier {
		onlySportType = sync.OnlySportType
		if col, ok := ModifierKey(sync.ModifierKey).Column(); ok {
			modifierCol = col
		}
	}

	alreadyOnTargetExpr := `(
		EXISTS (SELECT 1 FROM activity_tags t2 WHERE t2.activity_id = a.id AND t2.tag_id = $3)
		OR $5 = ANY(COALESCE(a.tags, '{}'))
	)`
	if modifierCol != "" {
		alreadyOnTargetExpr = fmt.Sprintf(`(
			COALESCE(a.%s, false)
			OR EXISTS (SELECT 1 FROM activity_tags t2 WHERE t2.activity_id = a.id AND t2.tag_id = $3)
			OR $5 = ANY(COALESCE(a.tags, '{}'))
		)`, modifierCol)
	}

	preview := &TagMergePreview{
		AffectedRules: []TagRuleRef{},
	}
	countSQL := fmt.Sprintf(`
		WITH source_acts AS (
			SELECT a.id, a.sport_type, %s AS already_on_target
			FROM activities a
			WHERE a.user_id = $1
			  AND (
				  $4 = ANY(COALESCE(a.tags, '{}'))
				  OR EXISTS (SELECT 1 FROM activity_tags atg WHERE atg.activity_id = a.id AND atg.tag_id = $2)
			  )
		)
		SELECT
			(SELECT COUNT(*) FROM source_acts),
			(SELECT COUNT(*) FROM source_acts sa
			 WHERE ($6 = '' OR sa.sport_type = $6) AND NOT sa.already_on_target),
			(SELECT COUNT(*) FROM source_acts sa
			 WHERE ($6 = '' OR sa.sport_type = $6) AND sa.already_on_target),
			(SELECT COUNT(*) FROM source_acts sa
			 WHERE $6 <> '' AND sa.sport_type <> $6),
			(SELECT COUNT(*)
			 FROM route_tags rt
			 JOIN planned_routes pr ON pr.id = rt.route_id AND pr.user_id = $1
			 WHERE rt.tag_id = $2),
			EXISTS(SELECT 1 FROM tag_zones WHERE tag_id = $2),
			EXISTS(SELECT 1 FROM tag_zones WHERE tag_id = $3)`, alreadyOnTargetExpr)

	if err := tx.QueryRow(ctx, countSQL,
		userID, sourceTagID, targetTagID, sourceName, targetName, onlySportType,
	).Scan(
		&preview.ActivityAssignments,
		&preview.TransferableAssignments,
		&preview.AlreadyPresentAssignments,
		&preview.DiscardedAssignments,
		&preview.RouteLinks,
		&preview.SourceHasZone,
		&preview.TargetHasZone,
	); err != nil {
		return nil, fmt.Errorf("merge preview: counts: %w", err)
	}

	refs, _, conflicts, err := planMergeTagRulesTx(ctx, tx, userID, sourceTagID, sourceName, targetTagID, targetName, targetIsSystem, targetCategory, false)
	if err != nil {
		return nil, err
	}
	preview.AffectedRules = refs
	if sourceIsSystem {
		r := "source_is_system"
		preview.BlockedReason = &r
	} else if len(conflicts) > 0 {
		r := "rule_conflict"
		preview.BlockedReason = &r
		preview.ConflictingRules = conflicts
	}
	return preview, nil
}

// rewriteTagIDInActionsJSON rewrites add_tag/remove_tag references from
// srcLower to tgtLower and deduplicates ONLY newly converged target tag
// actions (without touching unrelated tags or collapsing distinct sequences).
func rewriteTagIDInActionsJSON(raw json.RawMessage, srcLower, tgtLower string) (json.RawMessage, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, false, nil
	}
	var actions []map[string]any
	if err := json.Unmarshal(trimmed, &actions); err != nil {
		return raw, false, err
	}

	// Pass 1: rewrite sourceTagID -> targetTagID and record which entries were rewritten.
	rewrittenIdx := make([]bool, len(actions))
	changed := false
	for i, act := range actions {
		name, _ := act["action"].(string)
		if name != "add_tag" && name != "remove_tag" {
			continue
		}
		params, ok := act["params"].(map[string]any)
		if !ok {
			continue
		}
		rawID, ok := params["tag_id"].(string)
		if !ok {
			continue
		}
		if strings.ToLower(strings.TrimSpace(rawID)) == srcLower {
			params["tag_id"] = tgtLower
			rewrittenIdx[i] = true
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}

	// Pass 2: deduplicate ONLY newly converged target-tag actions of the same kind
	// (add_tag or remove_tag) when no opposite target-tag action intervenes.
	// Unrelated tags and pre-existing non-converged sequences stay untouched.
	out := make([]map[string]any, 0, len(actions))
	lastTargetKind := ""
	lastTargetIdx := -1
	lastTargetWasRewritten := false
	for i, act := range actions {
		name, _ := act["action"].(string)
		isTargetAction := false
		if name == "add_tag" || name == "remove_tag" {
			if params, ok := act["params"].(map[string]any); ok {
				if rawID, ok := params["tag_id"].(string); ok && strings.ToLower(strings.TrimSpace(rawID)) == tgtLower {
					isTargetAction = true
				}
			}
		}
		if isTargetAction {
			if lastTargetKind == name && (rewrittenIdx[i] || lastTargetWasRewritten) {
				// Converged duplicate of the same target action without an intervening opposite action: drop duplicate.
				if lastTargetIdx >= 0 {
					lastTargetWasRewritten = lastTargetWasRewritten || rewrittenIdx[i]
				}
				continue
			}
			lastTargetKind = name
			lastTargetIdx = len(out)
			lastTargetWasRewritten = rewrittenIdx[i]
		}
		out = append(out, act)
	}

	b, err := json.Marshal(out)
	if err != nil {
		return raw, false, err
	}
	return b, true, nil
}

func rewriteTagRefInConditionsJSON(raw json.RawMessage, srcLower, tgtLower, srcName, tgtName string) (json.RawMessage, bool, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, false, false, nil
	}
	var conds []map[string]any
	if err := json.Unmarshal(trimmed, &conds); err != nil {
		return raw, false, false, err
	}
	changed := false
	refsTarget := false
	for _, c := range conds {
		field, _ := c["field"].(string)
		if field != "has_tag" && field != "tags" {
			continue
		}
		switch v := c["value"].(type) {
		case string:
			norm := strings.ToLower(strings.TrimSpace(v))
			if srcLower != "" && norm == srcLower {
				c["value"] = tgtLower
				changed = true
				refsTarget = true
			} else if srcName != "" && v == srcName {
				c["value"] = tgtName
				changed = true
				refsTarget = true
			} else if (tgtLower != "" && norm == tgtLower) || (tgtName != "" && v == tgtName) {
				refsTarget = true
			}
		case []any:
			out := make([]any, 0, len(v))
			seenTargetUUID := false
			seenTargetName := false
			arrChanged := false
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					out = append(out, item)
					continue
				}
				norm := strings.ToLower(strings.TrimSpace(s))
				if srcLower != "" && norm == srcLower {
					arrChanged = true
					refsTarget = true
					if seenTargetUUID {
						continue
					}
					seenTargetUUID = true
					out = append(out, tgtLower)
				} else if srcName != "" && s == srcName {
					arrChanged = true
					refsTarget = true
					if seenTargetName {
						continue
					}
					seenTargetName = true
					out = append(out, tgtName)
				} else if tgtLower != "" && norm == tgtLower {
					refsTarget = true
					if seenTargetUUID {
						arrChanged = true
						continue
					}
					seenTargetUUID = true
					out = append(out, item)
				} else if tgtName != "" && s == tgtName {
					refsTarget = true
					if seenTargetName {
						arrChanged = true
						continue
					}
					seenTargetName = true
					out = append(out, item)
				} else {
					out = append(out, item)
				}
			}
			if arrChanged {
				c["value"] = out
				changed = true
			}
		}
	}
	if !changed {
		return raw, false, refsTarget, nil
	}
	b, err := json.Marshal(conds)
	if err != nil {
		return raw, false, refsTarget, err
	}
	return b, true, refsTarget, nil
}

func rewriteTagRefInConditionGroupsJSON(raw json.RawMessage, srcLower, tgtLower, srcName, tgtName string) (json.RawMessage, bool, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, false, false, nil
	}
	var groups []map[string]any
	if err := json.Unmarshal(trimmed, &groups); err != nil {
		return raw, false, false, err
	}
	changed := false
	refsTarget := false
	for _, grp := range groups {
		rawConds, ok := grp["conditions"]
		if !ok || rawConds == nil {
			continue
		}
		condBytes, err := json.Marshal(rawConds)
		if err != nil {
			return raw, false, false, err
		}
		newBytes, cChanged, cRefs, err := rewriteTagRefInConditionsJSON(condBytes, srcLower, tgtLower, srcName, tgtName)
		if err != nil {
			return raw, false, false, err
		}
		if cRefs {
			refsTarget = true
		}
		if cChanged {
			var decoded any
			if err := json.Unmarshal(newBytes, &decoded); err != nil {
				return raw, false, false, err
			}
			grp["conditions"] = decoded
			changed = true
		}
	}
	if !changed {
		return raw, false, refsTarget, nil
	}
	b, err := json.Marshal(groups)
	if err != nil {
		return raw, false, refsTarget, err
	}
	return b, true, refsTarget, nil
}

func rewriteTagRefInBranchesJSON(raw json.RawMessage, srcLower, tgtLower, srcName, tgtName string) (json.RawMessage, bool, bool, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, false, false, false, nil
	}
	var branches []map[string]any
	if err := json.Unmarshal(trimmed, &branches); err != nil {
		return raw, false, false, false, err
	}
	changed := false
	actionsChanged := false
	condRefsTarget := false
	for _, br := range branches {
		if srcLower != "" {
			if rawActs, ok := br["actions"]; ok && rawActs != nil {
				actBytes, err := json.Marshal(rawActs)
				if err != nil {
					return raw, false, false, false, err
				}
				newActs, aChanged, err := rewriteTagIDInActionsJSON(actBytes, srcLower, tgtLower)
				if err != nil {
					return raw, false, false, false, err
				}
				if aChanged {
					var decoded any
					if err := json.Unmarshal(newActs, &decoded); err != nil {
						return raw, false, false, false, err
					}
					br["actions"] = decoded
					changed = true
					actionsChanged = true
				}
			}
		}
		if rawGrps, ok := br["condition_groups"]; ok && rawGrps != nil {
			grpBytes, err := json.Marshal(rawGrps)
			if err != nil {
				return raw, false, false, false, err
			}
			newGrps, gChanged, gRefs, err := rewriteTagRefInConditionGroupsJSON(grpBytes, srcLower, tgtLower, srcName, tgtName)
			if err != nil {
				return raw, false, false, false, err
			}
			if gRefs {
				condRefsTarget = true
			}
			if gChanged {
				var decoded any
				if err := json.Unmarshal(newGrps, &decoded); err != nil {
					return raw, false, false, false, err
				}
				br["condition_groups"] = decoded
				changed = true
			}
		}
	}
	if !changed {
		return raw, false, condRefsTarget, false, nil
	}
	b, err := json.Marshal(branches)
	if err != nil {
		return raw, false, condRefsTarget, false, err
	}
	return b, actionsChanged, condRefsTarget, true, nil
}

func actionsHaveContradictoryTag(raw json.RawMessage, tgtLower string) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var actions []map[string]any
	if err := json.Unmarshal(trimmed, &actions); err != nil {
		return false
	}
	var hasAdd, hasRemove bool
	for _, act := range actions {
		name, _ := act["action"].(string)
		if name != "add_tag" && name != "remove_tag" {
			continue
		}
		params, _ := act["params"].(map[string]any)
		if params == nil {
			continue
		}
		rawID, _ := params["tag_id"].(string)
		if strings.ToLower(strings.TrimSpace(rawID)) != tgtLower {
			continue
		}
		if name == "add_tag" {
			hasAdd = true
		} else {
			hasRemove = true
		}
		if hasAdd && hasRemove {
			return true
		}
	}
	return false
}

func ruleHasContradictoryTagActions(actions, branches json.RawMessage, tgtLower string) bool {
	if actionsHaveContradictoryTag(actions, tgtLower) {
		return true
	}
	trimmed := bytes.TrimSpace(branches)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var parsed []map[string]any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return false
	}
	for _, br := range parsed {
		rawActs, ok := br["actions"]
		if !ok || rawActs == nil {
			continue
		}
		actBytes, err := json.Marshal(rawActs)
		if err != nil {
			continue
		}
		if actionsHaveContradictoryTag(actBytes, tgtLower) {
			return true
		}
	}
	return false
}
