package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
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

func namesSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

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
	params["areas"] = schema{"type": "array", "items": enum(model.CountingAreas[:]), "minItems": 1, "uniqueItems": true}
	params["counts"] = schema{"type": "boolean", "description": "For set_counting, true includes the activity in the selected areas and false excludes it."}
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
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impactBroadSingle,
		Description:          "Create an automation rule after user confirmation.",
		ExternalDescription:  "Create a rule that changes activities automatically. It takes effect at once for activities that are added from now on. The user has to approve it in Skadia first if apply_retroactively is set or if it has a sensitive action such as a webhook. Test the draft with dry_run_rule.",
		InputSchema:          createAutomationRuleInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepareRuleCreate),
		PrepareWrite:         prepareRuleCreate,
		SummaryParams:        []string{"rule", "trigger"},
		ExecuteWrite:         executeCreateAutomationRule,
	}
}

func UpdateAutomationRuleTool() *Tool {
	prepare := prepareRuleEdit(nil)
	return &Tool{
		Name:                 "update_automation_rule",
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impactBroadSingle,
		Description:          "Update an automation rule after user confirmation.",
		ExternalDescription:  "Change one of the user's automation rules. The change takes effect at once, and fields that are not named stay as they are. The user has to approve it in Skadia first if the rule also applies to older activities or has a sensitive action such as a webhook.",
		InputSchema:          updateAutomationRuleInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepare),
		PrepareWrite:         prepare,
		SummaryParams:        []string{"fields", "rule"},
		ExecuteWrite:         executeUpdateAutomationRule,
	}
}

func DeleteAutomationRuleTool() *Tool {
	return &Tool{
		Name:                 "delete_automation_rule",
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Delete an automation rule after user confirmation.",
		ExternalDescription:  "Ask the user to let one of their automation rules be deleted. Nothing changes until the user approves it in Skadia. To stop a rule at once, use disable_automation_rule.",
		InputSchema:          ruleIDInputSchema,
		Permission:           PermissionWriteDestructive,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalApproval},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepareRuleDelete),
		PrepareWrite:         prepareRuleDelete,
		SummaryParams:        []string{"rule"},
		ExecuteWrite:         executeDeleteAutomationRule,
	}
}

func EnableAutomationRuleTool() *Tool {
	tool := toggleAutomationRuleTool("enable_automation_rule", "Enable an automation rule after user confirmation.", impactBroadSingle, true)
	tool.ExternalWrite.MayNeedApproval = true
	tool.ExternalDescription = "Switch one of the user's automation rules on. The change takes effect at once. The user has to approve it in Skadia first if the rule also applies to older activities or has a sensitive action such as a webhook."
	return tool
}

func DisableAutomationRuleTool() *Tool {
	tool := toggleAutomationRuleTool("disable_automation_rule", "Disable an automation rule after user confirmation.", impactSingle, false)
	tool.ExternalDescription = "Switch one of the user's automation rules off. The change takes effect at once, and the rule stays stored."
	return tool
}

func toggleAutomationRuleTool(name, description string, impact Impact, active bool) *Tool {
	prepare := prepareRuleEdit(&active)
	return &Tool{
		Name:                 name,
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impact,
		Description:          description,
		InputSchema:          ruleIDInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryParams:        []string{"rule"},
		PrepareWrite:         prepare,
		SummaryForUser:       ruleSummary(prepare),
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
	if err := requireRuleAreas(ctx, "create_automation_rule", ruleFromCreate(&create)); err != nil {
		return nil, err
	}
	rule, err := deps.DB.CreateRuleTx(ctx, deps.Tx, userID, &create)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": rule.ID, "rule_id": rule.ID, "status": "ok"}, nil
}

func executeUpdateAutomationRule(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, err := decodeUpdateAutomationRuleArgs(args)
	if err != nil {
		return nil, err
	}
	return applyRuleEdit(ctx, deps, userID, "update_automation_rule", in)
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
	return applyRuleEdit(ctx, deps, userID, ruleEditTool(&active), updateAutomationRuleArgs{
		RuleID: in.RuleID, ExpectedVersion: in.ExpectedVersion, Fields: model.AutomationRuleUpdate{IsActive: &active},
	})
}

const disableRuleTool = "disable_automation_rule"

// ruleEditTool names the tool that edits a rule, or only switches it if active
// is set.
func ruleEditTool(active *bool) string {
	switch {
	case active == nil:
		return "update_automation_rule"
	case *active:
		return "enable_automation_rule"
	}
	return disableRuleTool
}

func applyRuleEdit(ctx context.Context, deps *WriteExecutionDeps, userID, tool string, in updateAutomationRuleArgs) (any, error) {
	if in.ExpectedVersion == nil {
		return nil, database.ErrRuleVersionMismatch
	}
	in.Fields.ExpectedVersion = in.ExpectedVersion
	before, err := deps.DB.GetRuleForUpdateTx(ctx, deps.Tx, in.RuleID, userID)
	if err != nil {
		return nil, err
	}
	if before == nil {
		return nil, agent.ErrToolForbidden
	}
	if before.Version != *in.ExpectedVersion {
		return nil, database.ErrRuleVersionMismatch
	}
	// Before the update looks up anything the rule refers to.
	candidate, err := prepareCandidateRule(*before, in.Fields, nil)
	if err != nil {
		return nil, err
	}
	if err := requireRuleAreas(ctx, tool, *before, candidate); err != nil {
		return nil, err
	}
	rule, err := deps.DB.UpdateRuleTx(ctx, deps.Tx, in.RuleID, userID, &in.Fields)
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return nil, agent.ErrToolForbidden
	}
	return map[string]any{"affected_id": rule.ID, "rule_id": rule.ID, "status": "ok"}, nil
}

type rulePreparation func(context.Context, *Deps, string, json.RawMessage) (*PreparedWrite, error)

func ruleSummary(prepare rulePreparation) func(context.Context, *Deps, string, json.RawMessage) (WriteSummary, error) {
	return func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
		prepared, err := prepare(ctx, deps, userID, args)
		if err != nil {
			return WriteSummary{}, err
		}
		return WriteSummary{Text: prepared.Summary, Params: prepared.SummaryParams}, nil
	}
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
	if err := requireRuleAreas(ctx, "create_automation_rule", candidate); err != nil {
		return nil, err
	}
	preview, err := previewRule(ctx, deps, userID, candidate, nil)
	if err != nil {
		return nil, err
	}
	preview.ReachesOlder = automation.ReachesOlderActivities(candidate)
	return &PreparedWrite{
		Summary:       fmt.Sprintf("Create new automation rule '%s' (trigger: %s)", create.Name, create.TriggerEvent),
		SummaryParams: map[string]any{"rule": create.Name, "trigger": create.TriggerEvent},
		Preview:       preview, Args: pinned, RequireManualConfirm: len(preview.SensitiveActions) > 0,
		ExternalScopes: ruleScopes(candidate), ExternalApproval: preview.ReachesOlder,
	}, nil
}

// ruleScopes are the areas an access must be able to read, next to those of its
// tool, before it sees what rules do or lets them act. A rule can carry the name
// of the gear into a title, or tell by a tag which gear was used.
func ruleScopes(list ...model.AutomationRule) []agent.ReadScope {
	if slices.ContainsFunc(list, rules.NeedsGear) {
		return []agent.ReadScope{agent.ScopeGear}
	}
	return nil
}

// requireRuleAreas refuses a call whose access may not read everything the rules
// use. The preparation asks before anybody confirms, and the write asks again:
// the user can close an area while the confirmation is open. Switching a rule off
// takes effects away and needs no other area.
func requireRuleAreas(ctx context.Context, tool string, list ...model.AutomationRule) error {
	if tool == disableRuleTool {
		return nil
	}
	if missing := unreadable(ctx, ruleScopes(list...)...); len(missing) > 0 {
		return &agent.AccessDeniedError{Tool: tool, Reason: agent.ToolUnavailableDisabledByUser, Areas: missing}
	}
	return nil
}

// unreadable returns those of the areas that the running call may not read.
func unreadable(ctx context.Context, areas ...agent.ReadScope) (missing []agent.ReadScope) {
	rights := agent.AccessRightsFrom(ctx)
	for _, area := range areas {
		if !rights.CanRead(area) {
			missing = append(missing, area)
		}
	}
	return missing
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
func prepareRuleEdit(active *bool) rulePreparation {
	return func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
		in, err := decodeUpdateAutomationRuleArgs(args)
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
		tool := ruleEditTool(active)
		if err := requireRuleAreas(ctx, tool, *current, candidate); err != nil {
			return nil, err
		}
		if err := checkRuleEdit(ctx, deps, userID, *current, candidate, in.Fields); err != nil {
			return nil, err
		}
		pinned, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		preview, err := previewRule(ctx, deps, userID, candidate, before)
		if err != nil {
			return nil, err
		}
		out := &PreparedWrite{Args: pinned, SummaryParams: map[string]any{"rule": current.Name}, Preview: preview}
		// Switching a rule off takes effects away and never waits.
		if tool != disableRuleTool {
			out.RequireManualConfirm = len(preview.SensitiveActions) > 0
			// Storing it is then a change of many activities.
			preview.ReachesOlder = automation.ReachesOlderActivities(candidate)
			out.ExternalScopes, out.ExternalApproval = ruleScopes(*current, candidate), preview.ReachesOlder
		}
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

const protectedDeleteRule = agent.ToolInputError("System rules cannot be deleted")

// checkRuleEdit refuses what storing the edit would refuse, before anybody is
// asked to confirm it.
func checkRuleEdit(ctx context.Context, deps *Deps, userID string, current, candidate model.AutomationRule, update model.AutomationRuleUpdate) error {
	return withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		return database.CheckRuleEdit(ctx, tx, userID, current, &update, rules.SportTaxonomyRuleJSON{
			Conditions: candidate.Conditions, ConditionGroups: candidate.ConditionGroups, Actions: candidate.Actions, Branches: candidate.Branches,
		})
	})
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
	if rule.IsSystem {
		return nil, protectedDeleteRule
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

func decodeCreateAutomationRuleArgs(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*model.AutomationRuleCreate, error) {
	create, err := parseRuleCreate(args)
	if err != nil {
		return nil, err
	}
	codes, err := automationRuleTagCodes(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	return create, normalizeAutomationRuleCreate(create, codes)
}

func parseRuleCreate(args json.RawMessage) (*model.AutomationRuleCreate, error) {
	var create model.AutomationRuleCreate
	if err := json.Unmarshal(args, &create); err != nil {
		return nil, err
	}
	if create.TriggerEvent == "" {
		create.TriggerEvent = "on_import"
	}
	create.Name = strings.TrimSpace(create.Name)
	if create.Name == "" {
		return nil, agent.ErrToolArguments
	}
	if err := validateAutomationTriggerEvent(create.TriggerEvent); err != nil {
		return nil, err
	}
	return &create, nil
}

func decodeUpdateAutomationRuleArgs(args json.RawMessage) (updateAutomationRuleArgs, error) {
	var in updateAutomationRuleArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, err
	}
	if strings.TrimSpace(in.RuleID) == "" {
		return in, agent.ErrToolArguments
	}
	if in.Fields.Name != nil {
		name := strings.TrimSpace(*in.Fields.Name)
		if name == "" {
			return in, agent.ErrToolArguments
		}
		in.Fields.Name = &name
	}
	if in.Fields.TriggerEvent != nil {
		if err := validateAutomationTriggerEvent(*in.Fields.TriggerEvent); err != nil {
			return in, err
		}
	}
	return in, nil
}

func decodeAutomationRuleIDArgs(args json.RawMessage) (automationRuleIDArgs, error) {
	var in automationRuleIDArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, err
	}
	if strings.TrimSpace(in.RuleID) == "" {
		return in, agent.ErrToolArguments
	}
	return in, nil
}

func normalizeAutomationRuleCreate(create *model.AutomationRuleCreate, tagCodes map[string]string) error {
	rewritten, _, err := rules.NormalizeAndValidateSportTaxonomyRuleJSON(rules.SportTaxonomyRuleJSON{
		ConditionsLogic: create.ConditionsLogic,
		Conditions:      create.Conditions,
		ConditionGroups: create.ConditionGroups,
		Branches:        create.Branches,
		Actions:         create.Actions,
	})
	if err != nil {
		return rules.MarkSportTaxonomyValidationError(err)
	}
	candidate := model.AutomationRule{Conditions: rewritten.Conditions, ConditionGroups: rewritten.ConditionGroups, ConditionsLogic: create.ConditionsLogic, Actions: rewritten.Actions, Branches: rewritten.Branches, TriggerEvent: create.TriggerEvent}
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
	if !u.RequiresValidation() {
		return current, nil
	}
	if err := rules.RewriteSportTaxonomyUpdate(&u, current.ConditionsLogic); err != nil {
		return current, rules.MarkSportTaxonomyValidationError(err)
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
	if err := rules.ValidateConditionGroupUpdate(&u, current.ConditionGroups, current.Branches); err != nil {
		return current, err
	}
	if u.ConditionGroups != nil {
		current.ConditionGroups = *u.ConditionGroups
	}
	err := rules.NormalizeRule(&current, tagCodes)
	return current, err
}

func validateAutomationTriggerEvent(event string) error {
	if _, ok := automationTriggerEvents[event]; !ok {
		return agent.ToolInputError("trigger_event is unknown")
	}
	return nil
}

func automationRuleTagCodes(ctx context.Context, deps *Deps, userID string) (map[string]string, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, database.ErrNotFound
	}
	var codes map[string]string
	err := withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		var err error
		codes, err = database.RuleTagCodes(ctx, tx, userID)
		return err
	})
	return codes, err
}

func ownedAutomationRule(ctx context.Context, deps *Deps, userID, ruleID string) (*model.AutomationRule, error) {
	rule, err := deps.DB.GetRule(ctx, ruleID, userID)
	if err != nil {
		return nil, err
	}
	if rule == nil {
		return nil, agent.ErrToolForbidden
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
