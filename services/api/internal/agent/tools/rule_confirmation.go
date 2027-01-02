package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type ruleConfirmationPreview struct {
	Kind             string                      `json:"kind"`
	Rule             map[string]any              `json:"rule"`
	TargetNames      map[string]string           `json:"target_names"`
	SensitiveActions []rules.SensitiveActionInfo `json:"sensitive_actions"`
	Changes          *[]ruleChange               `json:"changes,omitempty"`
	Filter           *ruleApplyFilter            `json:"filter,omitempty"`
	ActivityCount    *int                        `json:"activity_count,omitempty"`
	// ReachesOlder says that storing the rule changes older activities, which
	// apply_retroactively does not say for a system rule.
	ReachesOlder bool `json:"reaches_older_activities,omitempty"`
}

type ruleChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// Only the editable definition belongs in a confirmation. Decode nested raw
// JSON before redacting destinations in both the rule and its change list.
func ruleDefinition(r model.AutomationRule) (map[string]any, error) {
	raw, err := json.Marshal(map[string]any{
		"name": r.Name, "trigger_event": r.TriggerEvent, "is_active": r.IsActive, "priority": r.Priority,
		"stop_on_match": r.StopOnMatch, "apply_retroactively": r.ApplyRetroactive,
		"conditions_logic": r.ConditionsLogic, "conditions": r.Conditions, "condition_groups": r.ConditionGroups,
		"actions": r.Actions, "branches": r.Branches,
	})
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func previewRule(ctx context.Context, deps *Deps, userID string, candidate model.AutomationRule, before *model.AutomationRule) (*ruleConfirmationPreview, error) {
	definition, err := ruleDefinition(candidate)
	if err != nil {
		return nil, err
	}
	preview := &ruleConfirmationPreview{
		Kind: "automation_rule", Rule: sanitizeAuditValue(definition).(map[string]any),
		SensitiveActions: rules.CollectSensitiveActions(candidate),
	}
	targets := []model.AutomationRule{candidate}
	if before != nil {
		targets = append(targets, *before)
		prior, err := ruleDefinition(*before)
		if err != nil {
			return nil, err
		}
		changes := []ruleChange{}
		for _, field := range slices.Sorted(maps.Keys(definition)) {
			// Compare before masking so a change to a private parameter is visible.
			if !reflect.DeepEqual(prior[field], definition[field]) {
				changes = append(changes, ruleChange{Field: field, Before: sanitizeAuditValue(prior[field]), After: preview.Rule[field]})
			}
		}
		preview.Changes = &changes
	}
	preview.TargetNames, err = ruleTargetNames(ctx, deps, userID, targets)
	if err != nil {
		return nil, err
	}
	return preview, nil
}

// Unresolved targets stay unnamed. Owners may still need to disable or
// delete an old rule with invalid definitions or references.
func ruleTargetNames(ctx context.Context, deps *Deps, userID string, targets []model.AutomationRule) (map[string]string, error) {
	ids := map[string][]string{}
	for _, r := range targets {
		if refs, err := rules.ConditionReferences(r); err == nil {
			for _, ref := range refs {
				ids[ref.Kind] = append(ids[ref.Kind], ref.ID)
			}
		}
		if tags, gears, schedules, err := rules.ExtractReferencedActionIDs(r.Actions, r.Branches); err == nil {
			if len(tags) > 0 {
				ids["tag"] = append(ids["tag"], tags...)
			}
			if len(gears) > 0 {
				ids["gear"] = append(ids["gear"], gears...)
			}
			if len(schedules) > 0 {
				ids["schedule"] = append(ids["schedule"], schedules...)
			}
		}
	}
	names := map[string]string{}
	if len(ids) == 0 {
		return names, nil
	}
	rows, err := queryRowsForUser(ctx, deps, userID, `
  SELECT id::text AS id, name FROM tags WHERE user_id=$1 AND id=ANY($2::uuid[])
  UNION ALL SELECT id::text, name FROM gear WHERE user_id=$1 AND id=ANY($3::uuid[]) AND `+workshop.NotConvertedSQL+`
  UNION ALL SELECT id::text, COALESCE(NULLIF(custom_name,''),NULLIF(product_name,''),NULLIF(manufacturer,''),type)
    FROM devices WHERE user_id=$1 AND id=ANY($4::uuid[])
  UNION ALL SELECT id::text, name FROM segments WHERE created_by=$1 AND id=ANY($5::uuid[])
  UNION ALL SELECT id::text, COALESCE(NULLIF(label,''),task_key) FROM task_schedules
    WHERE user_id=$1 AND scope='user' AND id=ANY($6::uuid[])`,
		userID, ids["tag"], ids["gear"], ids["device"], ids["segment"], ids["schedule"])
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		names[stringValue(row["id"])] = stringValue(row["name"])
	}
	return names, nil
}

func lockConfirmedRule(ctx context.Context, deps *WriteExecutionDeps, userID string, args automationRuleIDArgs) (*model.AutomationRule, error) {
	if args.ExpectedVersion == nil {
		return nil, database.ErrRuleVersionMismatch
	}
	rule, err := deps.DB.GetRuleForUpdateTx(ctx, deps.Tx, args.RuleID, userID)
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return nil, fmt.Errorf("automation rule not found")
	}
	if rule.Version != *args.ExpectedVersion {
		return nil, database.ErrRuleVersionMismatch
	}
	return rule, nil
}
