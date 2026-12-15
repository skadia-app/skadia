package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

var (
	automationTriggerEvents = namesSet(rules.Triggers)
	automationActionNames   = func() map[string]bool {
		names := map[string]bool{}
		for _, a := range rules.Actions {
			names[a.Action] = true
		}
		return names
	}()
	createAutomationRuleInputSchema = automationRuleSchema(false)
	updateAutomationRuleInputSchema = automationRuleSchema(true)
)

// Keep the shared wire grammar small. Field-specific shapes, phase
// constraints and ownership are checked again against the merged rule.
func automationRuleSchema(update bool) json.RawMessage {
	type schema = map[string]any
	fields := make([]string, 0, len(rules.Fields))
	operators := map[string]bool{}
	for _, f := range rules.Fields {
		fields = append(fields, f.Field)
		for _, op := range f.Operators {
			operators[op] = true
		}
	}
	text := schema{"type": "string", "minLength": 1}
	boolean := schema{"type": "boolean"}
	enum := func(values []string) schema { return schema{"type": "string", "enum": values} }
	array := func(def string, nullable bool) schema {
		shape := schema{"type": "array", "items": schema{"$ref": "#/$defs/" + def}}
		if nullable {
			shape["type"] = []string{"array", "null"}
		}
		return shape
	}
	object := func(props schema, required ...string) schema {
		obj := schema{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			obj["required"] = required
		}
		return obj
	}
	params := schema{}
	for _, a := range rules.Actions {
		for _, key := range a.Params {
			params[key] = schema{"type": "string"}
		}
	}
	for _, key := range []string{"indoor", "electric", "commute", "virtual", "value", "overwrite_manual", "only_if_empty"} {
		params[key] = boolean
	}
	params["schedule_id"] = schema{"type": "string", "description": "An owned manual, interval or calendar schedule UUID. If the ID is unavailable, ask the user for it."}
	params["field"] = enum(slices.Sorted(maps.Keys(rules.AllowedSetFieldBoolColumns)))
	conds := array("condition", false)
	conds["minItems"] = 1
	defs := schema{
		"condition": object(schema{
			"field": enum(fields), "op": enum(slices.Sorted(maps.Keys(operators))),
			"value": schema{"type": []string{"string", "number", "boolean", "array", "object", "null"}, "description": "Omit for is_null and is_not_null. Segment thresholds use {segment_id,rank} or {segment_id,time_s}. Sensor selections use a nonempty string list."},
		}, "field", "op"),
		"condition_group": object(schema{"logic": text, "conditions": conds}, "conditions"),
		"action":          object(schema{"action": enum(slices.Sorted(maps.Keys(automationActionNames))), "params": object(params)}, "action", "params"),
		"branch":          object(schema{"type": enum([]string{"if", "else_if", "else"}), "condition_groups": array("condition_group", true), "actions": array("action", false)}, "type", "actions"),
	}
	props := schema{
		"name": text, "is_active": boolean, "priority": schema{"type": "integer"}, "trigger_event": enum(rules.Triggers),
		"conditions": array("condition", false), "condition_groups": array("condition_group", true), "conditions_logic": text, "actions": array("action", false),
		"stop_on_match": boolean, "apply_retroactively": boolean, "branches": array("branch", true),
	}
	root := object(props, "name")
	if update {
		patch := object(props)
		patch["minProperties"] = 1
		root = object(schema{"rule_id": text, "fields": patch, "expected_version": schema{"type": "integer", "minimum": 1}}, "rule_id", "fields")
	}
	root["$defs"] = defs
	raw, err := json.Marshal(root)
	if err != nil {
		panic(err)
	}
	return raw
}

var ruleIDInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "rule_id": {"type": "string", "minLength": 1},
    "expected_version": {"type":"integer", "minimum":1}
  },
  "required": ["rule_id"],
  "additionalProperties": false
}`)

func WriteRuleTools() []*Tool {
	return []*Tool{
		CreateAutomationRuleTool(),
		UpdateAutomationRuleTool(),
		DeleteAutomationRuleTool(),
		EnableAutomationRuleTool(),
		DisableAutomationRuleTool(),
	}
}

func RegisterRuleWriteTools(reg *Registry) {
	for _, tool := range WriteRuleTools() {
		reg.Register(tool)
	}
}

func CreateAutomationRuleTool() *Tool {
	return &Tool{
		Name:                 "create_automation_rule",
		Description:          "Create an automation rule after user confirmation.",
		InputSchema:          createAutomationRuleInputSchema,
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeCreateAutomationRule,
		PrepareWrite:         prepareRuleCreate,
		SummaryParams:        []string{"rule", "trigger"},
		ExecuteWrite:         executeCreateAutomationRule,
	}
}

func UpdateAutomationRuleTool() *Tool {
	return &Tool{
		Name:                 "update_automation_rule",
		Description:          "Update an automation rule after user confirmation.",
		InputSchema:          updateAutomationRuleInputSchema,
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeUpdateAutomationRule,
		PrepareWrite:         prepareRuleEdit(nil),
		SummaryParams:        []string{"fields", "rule"},
		ExecuteWrite:         executeUpdateAutomationRule,
	}
}

func DeleteAutomationRuleTool() *Tool {
	return &Tool{
		Name:                 "delete_automation_rule",
		Description:          "Delete an automation rule after user confirmation.",
		InputSchema:          ruleIDInputSchema,
		Permission:           PermissionWriteDestructive,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeDeleteAutomationRule,
		PrepareWrite:         prepareRuleDelete,
		SummaryParams:        []string{"rule"},
		ExecuteWrite:         executeDeleteAutomationRule,
	}
}

func EnableAutomationRuleTool() *Tool {
	return toggleAutomationRuleTool("enable_automation_rule", "Enable an automation rule after user confirmation.", true)
}

func DisableAutomationRuleTool() *Tool {
	return toggleAutomationRuleTool("disable_automation_rule", "Disable an automation rule after user confirmation.", false)
}

func toggleAutomationRuleTool(name, description string, active bool) *Tool {
	return &Tool{
		Name:                 name,
		Description:          description,
		InputSchema:          ruleIDInputSchema,
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryParams:        []string{"rule"},
		PrepareWrite:         prepareRuleEdit(&active),
		SummaryForUser: func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
			return summarizeToggleAutomationRule(ctx, deps, userID, args, active)
		},
		ExecuteWrite: func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
			return executeToggleAutomationRule(ctx, deps, userID, args, active)
		},
	}
}

type updateAutomationRuleArgs struct {
	ExpectedVersion *int                       `json:"expected_version,omitempty"`
	RuleID          string                     `json:"rule_id"`
	Fields          model.AutomationRuleUpdate `json:"fields"`
}

type automationRuleIDArgs struct {
	ExpectedVersion *int   `json:"expected_version,omitempty"`
	RuleID          string `json:"rule_id"`
}

func executeCreateAutomationRule(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	var create model.AutomationRuleCreate
	if err := json.Unmarshal(args, &create); err != nil {
		return nil, err
	}
	rule, err := deps.DB.CreateRuleTx(ctx, deps.Tx, userID, &create)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": rule.ID, "rule_id": rule.ID, "status": "ok"}, nil
}

func executeUpdateAutomationRule(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, update, err := decodeUpdateAutomationRuleArgs(ctx, deps.Deps, userID, args)
	if err != nil {
		return nil, err
	}
	if in.ExpectedVersion == nil {
		return nil, database.ErrRuleVersionMismatch
	}
	update.ExpectedVersion = in.ExpectedVersion
	rule, err := deps.DB.UpdateRuleTx(ctx, deps.Tx, in.RuleID, userID, update)
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return nil, fmt.Errorf("FORBIDDEN")
	}
	return map[string]any{"affected_id": rule.ID, "rule_id": rule.ID, "status": "ok"}, nil
}

func executeDeleteAutomationRule(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, err := decodeAutomationRuleIDArgs(args)
	if err != nil {
		return nil, err
	}
	if _, err := lockConfirmedRule(ctx, deps, userID, in); err != nil {
		return nil, err
	}
	if err := deps.DB.DeleteRuleTx(ctx, deps.Tx, in.RuleID, userID); err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": in.RuleID, "rule_id": in.RuleID, "status": "ok"}, nil
}

func executeToggleAutomationRule(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage, active bool) (any, error) {
	in, err := decodeAutomationRuleIDArgs(args)
	if err != nil {
		return nil, err
	}
	if in.ExpectedVersion == nil {
		return nil, database.ErrRuleVersionMismatch
	}
	rule, err := deps.DB.UpdateRuleTx(ctx, deps.Tx, in.RuleID, userID, &model.AutomationRuleUpdate{IsActive: &active, ExpectedVersion: in.ExpectedVersion})
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return nil, fmt.Errorf("FORBIDDEN")
	}
	return map[string]any{"affected_id": rule.ID, "rule_id": rule.ID, "status": "ok"}, nil
}

func summarizeCreateAutomationRule(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	return preparedRuleSummary(prepareRuleCreate(ctx, deps, userID, args))
}

func preparedRuleSummary(prepared *PreparedWrite, err error) (WriteSummary, error) {
	if err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{Text: prepared.Summary, Params: prepared.SummaryParams}, nil
}

func prepareRuleCreate(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
	create, err := decodeCreateAutomationRuleArgs(ctx, deps, userID, args)
	if err != nil {
		return nil, err
	}
	pinned, err := json.Marshal(create)
	if err != nil {
		return nil, err
	}
	candidate := ruleFromCreate(create)
	preview, err := previewRule(ctx, deps, userID, candidate, nil)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		Summary:       fmt.Sprintf("Create new automation rule '%s' (trigger: %s)", create.Name, create.TriggerEvent),
		SummaryParams: map[string]any{"rule": create.Name, "trigger": create.TriggerEvent},
		Preview:       preview, Args: pinned, RequireManualConfirm: len(preview.SensitiveActions) > 0,
	}, nil
}

func ruleFromCreate(create *model.AutomationRuleCreate) model.AutomationRule {
	return model.AutomationRule{
		Name: create.Name, IsActive: create.IsActive == nil || *create.IsActive, Priority: create.Priority,
		Conditions: create.Conditions, ConditionsLogic: create.ConditionsLogic, ConditionGroups: create.ConditionGroups,
		Actions: create.Actions, TriggerEvent: create.TriggerEvent, StopOnMatch: create.StopOnMatch,
		ApplyRetroactive: create.ApplyRetroactive, Branches: create.Branches,
	}
}

// Bind the normalized patch, including explicit clears, to the revision
// used for the confirmation. Never send untouched fields as an update.
func prepareRuleEdit(active *bool) func(context.Context, *Deps, string, json.RawMessage) (*PreparedWrite, error) {
	return func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
		in, _, err := decodeUpdateAutomationRuleArgs(ctx, deps, userID, args)
		if err != nil {
			return nil, err
		}
		current, err := ownedAutomationRule(ctx, deps, userID, in.RuleID)
		if err != nil {
			return nil, err
		}
		if active != nil {
			in.Fields.IsActive = active
		}
		tags, err := automationRuleTagCodes(ctx, deps, userID)
		if err != nil {
			return nil, err
		}
		candidate, err := prepareCandidateRule(*current, in.Fields, tags)
		if err != nil {
			return nil, err
		}
		var before *model.AutomationRule
		var payload any = automationRuleIDArgs{RuleID: current.ID, ExpectedVersion: &current.Version}
		if active == nil {
			before = current
			in.ExpectedVersion = &current.Version
			u := &in.Fields
			if u.Conditions != nil {
				u.Conditions = &candidate.Conditions
			}
			if u.ConditionGroups != nil {
				u.ConditionGroups = &candidate.ConditionGroups
			}
			if u.ConditionsLogic != nil {
				u.ConditionsLogic = &candidate.ConditionsLogic
			}
			if u.Actions != nil {
				u.Actions = &candidate.Actions
			}
			if u.Branches != nil {
				u.Branches = candidate.Branches
			}
			payload = in
		}
		pinned, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		preview, err := previewRule(ctx, deps, userID, candidate, before)
		if err != nil {
			return nil, err
		}
		out := &PreparedWrite{Args: pinned, SummaryParams: map[string]any{"rule": current.Name}, Preview: preview, RequireManualConfirm: (active == nil || *active) && len(preview.SensitiveActions) > 0}
		if active == nil {
			fields := strings.Join(updateAutomationRuleFieldNames(in), ", ")
			out.Summary = fmt.Sprintf("Update rule '%s': %s", current.Name, fields)
			out.SummaryParams["fields"] = fields
		} else if *active {
			out.Summary = fmt.Sprintf("Enable rule '%s'", current.Name)
		} else {
			out.Summary = fmt.Sprintf("Disable rule '%s'", current.Name)
		}
		return out, nil
	}
}

func summarizeUpdateAutomationRule(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	return ruleEditSummary(ctx, deps, userID, args, nil)
}

func ruleEditSummary(ctx context.Context, deps *Deps, userID string, args json.RawMessage, active *bool) (WriteSummary, error) {
	return preparedRuleSummary(prepareRuleEdit(active)(ctx, deps, userID, args))
}

func summarizeDeleteAutomationRule(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	return preparedRuleSummary(prepareRuleDelete(ctx, deps, userID, args))
}

func prepareRuleDelete(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
	in, err := decodeAutomationRuleIDArgs(args)
	if err != nil {
		return nil, err
	}
	rule, err := ownedAutomationRule(ctx, deps, userID, in.RuleID)
	if err != nil {
		return nil, err
	}
	in.ExpectedVersion = &rule.Version
	pinned, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	preview, err := previewRule(ctx, deps, userID, *rule, nil)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{Summary: fmt.Sprintf("Delete rule '%s'", rule.Name), SummaryParams: map[string]any{"rule": rule.Name}, Preview: preview, Args: pinned}, nil
}

func summarizeToggleAutomationRule(ctx context.Context, deps *Deps, userID string, args json.RawMessage, active bool) (WriteSummary, error) {
	return ruleEditSummary(ctx, deps, userID, args, &active)
}

func decodeCreateAutomationRuleArgs(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*model.AutomationRuleCreate, error) {
	var create model.AutomationRuleCreate
	if err := json.Unmarshal(args, &create); err != nil {
		return nil, err
	}
	if create.TriggerEvent == "" {
		create.TriggerEvent = "on_import"
	}
	create.Name = strings.TrimSpace(create.Name)
	if create.Name == "" {
		return nil, fmt.Errorf("INVALID_ARGUMENT")
	}
	if err := validateAutomationTriggerEvent(create.TriggerEvent); err != nil {
		return nil, err
	}
	if err := normalizeAutomationRuleCreate(ctx, deps, userID, &create); err != nil {
		return nil, err
	}
	return &create, nil
}

func decodeUpdateAutomationRuleArgs(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (updateAutomationRuleArgs, *model.AutomationRuleUpdate, error) {
	var in updateAutomationRuleArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, nil, err
	}
	if strings.TrimSpace(in.RuleID) == "" {
		return in, nil, fmt.Errorf("INVALID_ARGUMENT")
	}
	if in.Fields.Name != nil {
		name := strings.TrimSpace(*in.Fields.Name)
		if name == "" {
			return in, nil, fmt.Errorf("INVALID_ARGUMENT")
		}
		in.Fields.Name = &name
	}
	if in.Fields.TriggerEvent != nil {
		if err := validateAutomationTriggerEvent(*in.Fields.TriggerEvent); err != nil {
			return in, nil, err
		}
	}
	return in, &in.Fields, nil
}

func decodeAutomationRuleIDArgs(args json.RawMessage) (automationRuleIDArgs, error) {
	var in automationRuleIDArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, err
	}
	if strings.TrimSpace(in.RuleID) == "" {
		return in, fmt.Errorf("INVALID_ARGUMENT")
	}
	return in, nil
}

func normalizeAutomationRuleCreate(ctx context.Context, deps *Deps, userID string, create *model.AutomationRuleCreate) error {
	rewritten, _, err := rules.NormalizeAndValidateSportTaxonomyRuleJSON(rules.SportTaxonomyRuleJSON{
		ConditionsLogic: create.ConditionsLogic,
		Conditions:      create.Conditions,
		ConditionGroups: create.ConditionGroups,
		Branches:        create.Branches,
		Actions:         create.Actions,
	})
	if err != nil {
		return err
	}
	candidate := model.AutomationRule{Conditions: rewritten.Conditions, ConditionGroups: rewritten.ConditionGroups, ConditionsLogic: create.ConditionsLogic, Actions: rewritten.Actions, Branches: rewritten.Branches, TriggerEvent: create.TriggerEvent}
	tagCodes, err := automationRuleTagCodes(ctx, deps, userID)
	if err != nil {
		return err
	}
	if err = rules.NormalizeRule(&candidate, tagCodes); err != nil {
		return err
	}
	create.Conditions, create.ConditionGroups, create.ConditionsLogic = candidate.Conditions, candidate.ConditionGroups, candidate.ConditionsLogic
	create.Actions, create.Branches = candidate.Actions, candidate.Branches
	return nil
}

// Validate the complete candidate during confirmation. UpdateRuleTx must
// repeat this after acquiring the owner-scoped row lock at execution.
func prepareCandidateRule(current model.AutomationRule, u model.AutomationRuleUpdate, tagCodes map[string]string) (model.AutomationRule, error) {
	if u.Name != nil {
		current.Name = *u.Name
	}
	if u.IsActive != nil {
		current.IsActive = *u.IsActive
	}
	if u.Priority != nil {
		current.Priority = *u.Priority
	}
	if u.StopOnMatch != nil {
		current.StopOnMatch = *u.StopOnMatch
	}
	if u.ApplyRetroactive != nil {
		current.ApplyRetroactive = *u.ApplyRetroactive
	}
	// Renaming and disabling remain available for obsolete rules.
	if u.TriggerEvent == nil && u.Conditions == nil && u.ConditionsLogic == nil && u.ConditionGroups == nil && u.Actions == nil && u.Branches == nil && u.Priority == nil && u.StopOnMatch == nil && u.ApplyRetroactive == nil && (u.IsActive == nil || !*u.IsActive) {
		return current, nil
	}
	if err := rules.RewriteSportTaxonomyUpdate(&u, current.ConditionsLogic); err != nil {
		return current, err
	}
	if u.TriggerEvent != nil {
		current.TriggerEvent = *u.TriggerEvent
	}
	if u.Conditions != nil {
		current.Conditions = *u.Conditions
	}
	if u.ConditionsLogic != nil {
		current.ConditionsLogic = *u.ConditionsLogic
	}
	if u.Actions != nil {
		current.Actions = *u.Actions
	}
	if u.Branches != nil {
		current.Branches = u.Branches
	}
	if u.ConditionGroups != nil {
		if !model.HasNonEmptyBranches(*u.ConditionGroups) && model.HasNonEmptyBranches(current.ConditionGroups) && u.Conditions == nil && !current.HasBranches() {
			return current, &rules.ValidationError{Path: "condition_groups", Code: "missing_conditions"}
		}
		current.ConditionGroups = *u.ConditionGroups
	}
	err := rules.NormalizeRule(&current, tagCodes)
	return current, err
}

func validateAutomationTriggerEvent(event string) error {
	if _, ok := automationTriggerEvents[event]; !ok {
		return fmt.Errorf("invalid trigger_event %q", event)
	}
	return nil
}

func automationRuleTagCodes(ctx context.Context, deps *Deps, userID string) (map[string]string, error) {
	rows, err := queryRowsForUser(ctx, deps, userID, `SELECT lower(id::text) AS id, system_code AS tag_key FROM tags WHERE user_id = $1 AND is_system AND system_code IS NOT NULL AND system_code <> ''`, userID)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	keys := make(map[string]string, len(rows))
	for _, row := range rows {
		keys[stringValue(row["id"])] = stringValue(row["tag_key"])
	}
	return keys, nil
}

func ownedAutomationRule(ctx context.Context, deps *Deps, userID, ruleID string) (*model.AutomationRule, error) {
	rule, err := deps.DB.GetRule(ctx, ruleID, userID)
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return nil, fmt.Errorf("FORBIDDEN")
	}
	return rule, nil
}

func updateAutomationRuleFieldNames(in updateAutomationRuleArgs) []string {
	var fields []string
	if in.Fields.Name != nil {
		fields = append(fields, "name")
	}
	if in.Fields.IsActive != nil {
		fields = append(fields, "is_active")
	}
	if in.Fields.Priority != nil {
		fields = append(fields, "priority")
	}
	if in.Fields.TriggerEvent != nil {
		fields = append(fields, "trigger_event")
	}
	if in.Fields.Conditions != nil {
		fields = append(fields, "conditions")
	}
	if in.Fields.ConditionGroups != nil {
		fields = append(fields, "condition_groups")
	}
	if in.Fields.ConditionsLogic != nil {
		fields = append(fields, "conditions_logic")
	}
	if in.Fields.Actions != nil {
		fields = append(fields, "actions")
	}
	if in.Fields.StopOnMatch != nil {
		fields = append(fields, "stop_on_match")
	}
	if in.Fields.ApplyRetroactive != nil {
		fields = append(fields, "apply_retroactively")
	}
	if in.Fields.Branches != nil {
		fields = append(fields, "branches")
	}
	return fields
}
