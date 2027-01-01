package tools

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func ListAutomationRulesTool() *Tool {
	return &Tool{
		Name:                "list_automation_rules",
		Group:               GroupAutomationTags,
		Rights:              rightsIn(agent.ScopeTags),
		ForeignText:         ForeignTextNone,
		Input:               catalogInput,
		Description:         "Page own rules (2 by default). Filter by literal stored name fragment OR rule_id. Select by full name only if total=1 and intent clear. Labels may translate or collide: ask by ID, recheck it before edits. Never select by page position or shortened text. Total counts rules. Show each once, separating stored warning (possibly older) from current structure, reference and manual action checks. Report unchecked rows. Gear delivery false means preview only. No proof of runs, sending or consent.",
		ExternalDescription: "Page own rules (2 by default). Filter by literal stored name fragment OR rule_id. Select by full name only if total=1 and intent clear. Labels may translate or collide: ask by ID. Never select by page position or shortened text. Total counts rules. Show each once, separating stored warning (possibly older) from current structure, reference and manual action checks. Report unchecked rows. Gear delivery false means preview only. No proof of runs, sending or consent.",
		InputSchema:         json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","minLength":1},"rule_id":{"type":"string","format":"uuid"},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:          PermissionRead, IsUserOwned: true, Replay: ReplayNever,
		ExecuteRead: executeListAutomationRules,
	}
}

func executeListAutomationRules(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	return readCatalogSnapshot(ctx, deps, userID, raw, 2, rulePage)
}

func rulePage(ctx context.Context, tx pgx.Tx, userID string, in catalogArgs) (map[string]any, error) {
	rights := agent.AccessRightsFrom(ctx)
	check := rights.CanRead(agent.ScopeActivities) && rights.CanRead(agent.ScopeGear)
	items, total, err := database.RulePage(ctx, tx, userID, trimmedStringValue(in.Query), trimmedStringValue(in.RuleID), in.Offset, in.Limit)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(items))
	for _, rule := range items {
		row := ruleListEntry(rule)
		if check {
			if err := checkListedRule(ctx, tx, userID, rule, row); err != nil {
				return nil, err
			}
		}
		rows = append(rows, row)
	}
	return catalogPage(total, in.Offset, rows), nil
}

func ruleListEntry(rule model.AutomationRule) map[string]any {
	row := map[string]any{
		"id": rule.ID, "priority": rule.Priority, "version": rule.Version,
		"is_active": rule.IsActive, "is_system": rule.IsSystem, "readonly_sync": database.IsReadonlySyncRule(rule),
		"trigger_event": knownCatalogCode(rule.TriggerEvent, slices.Contains(rules.Triggers, rule.TriggerEvent)),
		"check":         "not_checked", "reason": "access_required",
	}
	catalogText(row, "name", rule.Name, 40)
	if t := rule.SystemType; t != nil && *t != "" {
		row["system_type"] = knownCatalogCode(*t, automation.IsValidSystemType(*t))
	}
	if rule.TriggerEvent == "on_gear_usage_update" {
		row["delivery_enabled"] = rule.DeliveryEnabled
	}
	if code := rule.LastWarningCode; code != nil && *code != "" {
		row["last_warning_code"] = storedWarningCode(*code)
		if at := rule.LastWarningAt; at != nil && !at.IsZero() && at.Year() >= 1 && at.Year() <= 9999 {
			row["last_warning_at"] = at.UTC().Format(time.RFC3339Nano)
		}
	}
	return row
}

func storedWarningCode(code string) string {
	switch code {
	case database.RuleWarningGearReferenceInvalid, database.RuleWarningTaskNotFound, database.RuleWarningTaskDisabled, database.RuleWarningTaskNotStartable, "invalid_reference", "webhook_not_queued":
		return code
	}
	return "unknown"
}

func checkListedRule(ctx context.Context, tx pgx.Tx, userID string, rule model.AutomationRule, row map[string]any) error {
	warnings, checked, err := database.RestrictedRuleWarnings(ctx, tx, userID, rule)
	if err != nil {
		return err
	}
	if !checked {
		row["reason"] = "source_unavailable"
		return nil
	}
	row["check"] = "checked"
	delete(row, "reason")
	if len(warnings) > 0 {
		row["diagnostic"] = safeRuleDiagnostic(warnings[0])
	}
	return nil
}

var diagnosticPath = regexp.MustCompile(`^(trigger_event|conditions_logic|branches|condition_groups|conditions|actions)(\[[0-9]+\]|\.(type|condition_groups|conditions|logic|actions|action|field|op|value|polygon|segment_id|params|gear_id|tag_id|schedule_id|intensity|visibility|sub_type|sport_type|template))*$`)

func safeRuleDiagnostic(d model.RuleDiagnostic) model.RuleDiagnostic {
	switch d.Code {
	case "invalid_trigger", "invalid_logic", "invalid_array", "invalid_branch", "unexpected_groups", "missing_groups", "missing_conditions", "missing_actions", "webhook_limit", "unknown_field", "field_trigger", "invalid_operator", "invalid_operand", "legacy_time_of_day", "invalid_action", "action_trigger", "invalid_params", "action_conflicts_tag", "invalid_reference", "invalid_value", "external_suppressed":
	default:
		d.Code = "unknown"
	}
	if len(d.Path) > 64 || !diagnosticPath.MatchString(d.Path) {
		d.Path = "rule"
	}
	return d
}
