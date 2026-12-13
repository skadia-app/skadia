package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type SportTaxonomyRewriteWarning struct {
	Surface string
	Reason  string
}

type SportTaxonomyRuleJSON struct {
	ConditionsLogic string
	Conditions      json.RawMessage
	ConditionGroups json.RawMessage
	Branches        json.RawMessage
	Actions         json.RawMessage
}

var ErrMixedSportConditions = errors.New("mixed sport_type in and sport_tuple in conditions are not supported")

type SportTaxonomyValidationError struct {
	Err error
}

func (e *SportTaxonomyValidationError) Error() string {
	if e == nil || e.Err == nil {
		return "sport taxonomy validation failed"
	}
	return e.Err.Error()
}

func (e *SportTaxonomyValidationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func MarkSportTaxonomyValidationError(err error) error {
	if err == nil {
		return nil
	}
	var validationErr *SportTaxonomyValidationError
	if errors.As(err, &validationErr) {
		return err
	}
	return &SportTaxonomyValidationError{Err: err}
}

func IsSportTaxonomyValidationError(err error) bool {
	var validationErr *SportTaxonomyValidationError
	return errors.As(err, &validationErr)
}

func RewriteSportTaxonomyRuleJSON(input SportTaxonomyRuleJSON) (SportTaxonomyRuleJSON, []SportTaxonomyRewriteWarning, error) {
	out := input
	var warnings []SportTaxonomyRewriteWarning
	var err error

	out.Conditions, err = rewriteConditionArrayRaw(input.Conditions, "conditions", normalizedLogic(input.ConditionsLogic) == "or")
	if err != nil {
		return SportTaxonomyRuleJSON{}, warnings, err
	}
	out.ConditionGroups, err = rewriteConditionGroupsRaw(input.ConditionGroups, "condition_groups")
	if err != nil {
		return SportTaxonomyRuleJSON{}, warnings, err
	}
	out.Actions, err = rewriteActionsRaw(input.Actions, "actions")
	if err != nil {
		return SportTaxonomyRuleJSON{}, warnings, err
	}
	out.Branches, err = rewriteBranchesRaw(input.Branches)
	if err != nil {
		return SportTaxonomyRuleJSON{}, warnings, err
	}
	return out, warnings, nil
}

func NormalizeAndValidateSportTaxonomyRuleJSON(input SportTaxonomyRuleJSON) (SportTaxonomyRuleJSON, []SportTaxonomyRewriteWarning, error) {
	rewritten, warnings, err := RewriteSportTaxonomyRuleJSON(input)
	if err != nil {
		return SportTaxonomyRuleJSON{}, warnings, err
	}
	if err := ValidateSportTaxonomyRuleJSON(rewritten); err != nil {
		return SportTaxonomyRuleJSON{}, warnings, err
	}
	return rewritten, warnings, nil
}

// RewriteSportTaxonomyUpdate rewrites only submitted fields. Flat sport
// predicates can expand into a conjunction, so writes must use the logic
// from the locked row unless the patch explicitly replaces it.
func RewriteSportTaxonomyUpdate(update *model.AutomationRuleUpdate, storedLogic string) error {
	input := SportTaxonomyRuleJSON{ConditionsLogic: storedLogic, Branches: update.Branches}
	if update.ConditionsLogic != nil {
		input.ConditionsLogic = *update.ConditionsLogic
	}
	if update.Conditions != nil {
		input.Conditions = *update.Conditions
	}
	if update.ConditionGroups != nil {
		input.ConditionGroups = *update.ConditionGroups
	}
	if update.Actions != nil {
		input.Actions = *update.Actions
	}
	rewritten, _, err := NormalizeAndValidateSportTaxonomyRuleJSON(input)
	if err != nil {
		return err
	}
	if update.Conditions != nil {
		update.Conditions = &rewritten.Conditions
	}
	if update.ConditionGroups != nil {
		update.ConditionGroups = &rewritten.ConditionGroups
	}
	if update.Actions != nil {
		update.Actions = &rewritten.Actions
	}
	update.Branches = rewritten.Branches

	return nil
}

func ValidateSportTaxonomyRuleJSON(input SportTaxonomyRuleJSON) error {
	state := sportTaxonomyRuleValidationState{}
	if err := validateRuleConditionArrayRaw(input.Conditions, "conditions", &state); err != nil {
		return err
	}
	if err := validateRuleConditionGroupsRaw(input.ConditionGroups, "condition_groups", &state); err != nil {
		return err
	}
	if err := validateRuleBranchesRaw(input.Branches, &state); err != nil {
		return err
	}
	if state.hasSportTupleIn && state.hasLegacySportTypeList {
		return ErrMixedSportConditions
	}
	return nil
}

type sportTaxonomyRuleValidationState struct {
	hasSportTupleIn        bool
	hasLegacySportTypeList bool
}

func validateRuleConditionArrayRaw(raw json.RawMessage, surface string, state *sportTaxonomyRuleValidationState) error {
	if isEmptyJSON(raw) {
		return nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return fmt.Errorf("%s must be a JSON array", surface)
	}
	var conditions []Condition
	if err := json.Unmarshal(raw, &conditions); err != nil {
		return fmt.Errorf("%s: decode conditions: %w", surface, err)
	}
	return validateRuleConditions(conditions, surface, state)
}

func validateRuleConditionGroupsRaw(raw json.RawMessage, surface string, state *sportTaxonomyRuleValidationState) error {
	if isEmptyJSON(raw) {
		return nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return fmt.Errorf("%s must be a JSON array", surface)
	}
	var groups []ConditionGroup
	if err := json.Unmarshal(raw, &groups); err != nil {
		return fmt.Errorf("%s: decode condition groups: %w", surface, err)
	}
	for i, group := range groups {
		if err := validateRuleConditions(group.Conditions, fmt.Sprintf("%s[%d].conditions", surface, i), state); err != nil {
			return err
		}
	}
	return nil
}

func validateRuleBranchesRaw(raw json.RawMessage, state *sportTaxonomyRuleValidationState) error {
	if isEmptyJSON(raw) {
		return nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return fmt.Errorf("branches must be a JSON array")
	}
	var branches []ParsedBranch
	if err := json.Unmarshal(raw, &branches); err != nil {
		return fmt.Errorf("branches: decode: %w", err)
	}
	for i, branch := range branches {
		for j, group := range branch.ConditionGroups {
			if err := validateRuleConditions(group.Conditions, fmt.Sprintf("branches[%d].condition_groups[%d].conditions", i, j), state); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRuleConditions(conditions []Condition, surface string, state *sportTaxonomyRuleValidationState) error {
	for i, condition := range conditions {
		op := strings.ToLower(strings.TrimSpace(condition.Op))
		switch condition.Field {
		case "sport_tuple":
			if err := ValidateSportTupleCondition(condition, fmt.Sprintf("%s[%d]", surface, i)); err != nil {
				return err
			}
			state.hasSportTupleIn = true
		case "sport_environment", "sport_equipment_family", "sport_movement_family":
			if err := ValidateSportTraitCondition(condition, fmt.Sprintf("%s[%d]", surface, i)); err != nil {
				return err
			}
		case "sport_type":
			if op == "in" || op == "not_in" {
				state.hasLegacySportTypeList = true
			}
		}
	}
	return nil
}

func rewriteConditionArrayRaw(raw json.RawMessage, surface string, rejectLegacyInOR bool) (json.RawMessage, error) {
	if isEmptyJSON(raw) {
		return raw, nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return raw, nil
	}
	var conditions []Condition
	if err := json.Unmarshal(raw, &conditions); err != nil {
		return nil, fmt.Errorf("%s: decode conditions: %w", surface, err)
	}
	rewritten, err := rewriteConditions(conditions, surface, rejectLegacyInOR)
	if err != nil {
		return nil, err
	}
	return marshalRaw(rewritten, surface)
}

func rewriteConditionGroupsRaw(raw json.RawMessage, surface string) (json.RawMessage, error) {
	if isEmptyJSON(raw) {
		return raw, nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return raw, nil
	}
	var groups []ConditionGroup
	if err := json.Unmarshal(raw, &groups); err != nil {
		return nil, fmt.Errorf("%s: decode condition groups: %w", surface, err)
	}
	for i := range groups {
		logic := strings.ToLower(strings.TrimSpace(groups[i].Logic))
		rejectLegacyInOR := logic == "or"
		rewritten, err := rewriteConditions(groups[i].Conditions, fmt.Sprintf("%s[%d]", surface, i), rejectLegacyInOR)
		if err != nil {
			return nil, err
		}
		groups[i].Conditions = rewritten
	}
	return marshalRaw(groups, surface)
}

func rewriteConditions(conditions []Condition, surface string, rejectLegacyInOR bool) ([]Condition, error) {
	rewritten := make([]Condition, 0, len(conditions))
	for _, condition := range conditions {
		if condition.Field != "sport_type" {
			rewritten = append(rewritten, condition)
			continue
		}
		op := strings.ToLower(strings.TrimSpace(condition.Op))
		if op != "eq" {
			if err := validateCanonicalSportCondition(condition, surface, op); err != nil {
				return nil, err
			}
			rewritten = append(rewritten, condition)
			continue
		}
		value, ok := condition.Value.(string)
		if !ok {
			return nil, fmt.Errorf("%s: sport_type condition value must be a string", surface)
		}
		tuple, patch, err := sport.NormalizeSportTuple(value, "")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", surface, err)
		}
		if rejectLegacyInOR && sportConditionNeedsTupleRewrite(value, tuple, patch) {
			return nil, fmt.Errorf("%s: or group contains legacy sport predicate %q", surface, value)
		}
		rewritten = append(rewritten, Condition{Field: "sport_type", Op: "eq", Value: tuple.SportType})
		if tuple.SubType != "" {
			rewritten = append(rewritten, Condition{Field: "sub_type", Op: "eq", Value: tuple.SubType})
		}
		rewritten = append(rewritten, modifierPatchConditions(patch)...)
	}
	return rewritten, nil
}

func validateCanonicalSportCondition(condition Condition, surface string, op string) error {
	switch op {
	case "neq":
		value, ok := condition.Value.(string)
		if !ok {
			return fmt.Errorf("%s: sport_type condition value must be a string", surface)
		}
		if err := validateCanonicalSportValue(value, surface, op); err != nil {
			return err
		}
		return nil
	case "in", "not_in":
		values, err := sportConditionListValues(condition.Value)
		if err != nil {
			return fmt.Errorf("%s: sport_type %s condition value must be a string array", surface, op)
		}
		for _, value := range values {
			if err := validateCanonicalSportValue(value, surface, op); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("%s: unsupported sport_type operator %q for sport taxonomy rewrite", surface, condition.Op)
	}
}

func validateCanonicalSportValue(value string, surface string, op string) error {
	tuple, patch, err := sport.NormalizeSportTuple(value, "")
	if err != nil {
		return fmt.Errorf("%s: %w", surface, err)
	}
	if sportConditionNeedsTupleRewrite(value, tuple, patch) {
		return fmt.Errorf("%s: unsupported sport_type operator %q for legacy or subtype sport predicate %q", surface, op, value)
	}
	return nil
}

func sportConditionListValues(value any) ([]string, error) {
	switch values := value.(type) {
	case []string:
		return values, nil
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			value, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("non-string item")
			}
			out = append(out, value)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("not a list")
	}
}

func sportConditionNeedsTupleRewrite(value string, tuple sport.Tuple, patch sport.ModifierPatch) bool {
	return value != tuple.SportType || tuple.SubType != "" || !sport.ModifierPatchIsEmpty(&patch)
}

func rewriteActionsRaw(raw json.RawMessage, surface string) (json.RawMessage, error) {
	if isEmptyJSON(raw) {
		return raw, nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return raw, nil
	}
	var actions []map[string]any
	if err := json.Unmarshal(raw, &actions); err != nil {
		return nil, fmt.Errorf("%s: decode actions: %w", surface, err)
	}
	rewritten, err := rewriteActionMaps(actions, surface)
	if err != nil {
		return nil, err
	}
	return marshalRaw(rewritten, surface)
}

func rewriteActionMaps(actions []map[string]any, surface string) ([]map[string]any, error) {
	rewritten := make([]map[string]any, 0, len(actions))
	modifierWrites := map[string]modifierWriteState{}
	for i, action := range actions {
		name := actionName(action)
		if converted, ok, err := rewriteSetFieldSportType(action, surface, i); ok || err != nil {
			if err != nil {
				return nil, err
			}
			action = converted
			name = actionName(action)
		}
		if name != "set_sport_type" {
			if field, value, ok := modifierWrite(action); ok {
				if previous, exists := modifierWrites[field]; exists {
					if previous.value != value {
						return nil, fmt.Errorf("%s[%d]: conflicting writes to %s (previous action index %d)", surface, i, field, previous.index)
					}
				} else {
					modifierWrites[field] = modifierWriteState{index: i, value: value}
				}
			}
			rewritten = append(rewritten, action)
			continue
		}
		params, _ := action["params"].(map[string]any)
		if params == nil {
			rewritten = append(rewritten, action)
			continue
		}
		rawSport, _ := params["sport_type"].(string)
		if rawSport == "" {
			rewritten = append(rewritten, action)
			continue
		}
		rawSubType, valid := params["sub_type"].(string)
		if _, present := params["sub_type"]; present && !valid {
			return nil, &ValidationError{Path: fmt.Sprintf("%s[%d].params.sub_type", surface, i), Code: "invalid_params"}
		}
		tuple, patch, err := sport.NormalizeSelectableSportTuple(rawSport, rawSubType)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", surface, i, err)
		}
		newParams := cloneMap(params)
		newParams["sport_type"] = tuple.SportType
		if tuple.SubType != "" {
			newParams["sub_type"] = tuple.SubType
		} else {
			delete(newParams, "sub_type")
		}
		newAction := cloneMap(action)
		newAction["action"] = "set_sport_type"
		delete(newAction, "type")
		newAction["params"] = newParams
		rewritten = append(rewritten, newAction)
		patchActions, err := modifierPatchActions(patch, modifierWrites, surface, i)
		if err != nil {
			return nil, err
		}
		rewritten = append(rewritten, patchActions...)
	}
	return rewritten, nil
}

type modifierWriteState struct {
	index int
	value bool
}

func rewriteSetFieldSportType(action map[string]any, surface string, index int) (map[string]any, bool, error) {
	if actionName(action) != "set_field" {
		return nil, false, nil
	}
	params, _ := action["params"].(map[string]any)
	if params == nil {
		return nil, false, nil
	}
	field, _ := params["field"].(string)
	if field != "sport_type" {
		return nil, false, nil
	}
	rawSport, _ := params["value"].(string)
	if rawSport == "" {
		return nil, false, fmt.Errorf("%s[%d]: set_field sport_type value must be a string", surface, index)
	}
	newAction := cloneMap(action)
	newAction["action"] = "set_sport_type"
	delete(newAction, "type")
	newAction["params"] = map[string]any{"sport_type": rawSport}
	return newAction, true, nil
}

func modifierWrite(action map[string]any) (string, bool, bool) {
	name := actionName(action)
	for _, key := range RulesApplicableModifierKeys {
		def, ok := sport.SportModifierByKey(key)
		if !ok {
			continue
		}
		if name == def.ActionName {
			params, _ := action["params"].(map[string]any)
			value, valid := modifierBool(params, def.ActionParam)
			return def.JSONKey, value, valid
		}
	}
	if name == "set_field" {
		params, _ := action["params"].(map[string]any)
		field, _ := params["field"].(string)
		if IsApplicableModifier(field) {
			value, ok := params["value"].(bool)
			return field, value, ok
		}
	}
	return "", false, false
}

func modifierPatchConditions(patch sport.ModifierPatch) []Condition {
	conditions := []Condition{}
	for _, key := range RulesApplicableModifierKeys {
		value := sport.ModifierPatchValue(patch, key)
		if value == nil {
			continue
		}
		conditions = append(conditions, Condition{Field: key, Op: "eq", Value: *value})
	}
	return conditions
}

func modifierPatchActions(patch sport.ModifierPatch, modifierWrites map[string]modifierWriteState, surface string, index int) ([]map[string]any, error) {
	actions := []map[string]any{}
	for _, key := range RulesApplicableModifierKeys {
		value := sport.ModifierPatchValue(patch, key)
		if value == nil {
			continue
		}
		if previous, exists := modifierWrites[key]; exists {
			if previous.value != *value {
				return nil, fmt.Errorf("%s[%d]: conflicting writes to %s (previous action index %d)", surface, index, key, previous.index)
			}
			continue
		}
		def, ok := sport.SportModifierByKey(key)
		if !ok {
			continue
		}
		modifierWrites[key] = modifierWriteState{index: index, value: *value}
		actions = append(actions, map[string]any{
			"action": def.ActionName,
			"params": map[string]any{def.ActionParam: *value},
		})
	}
	return actions, nil
}

func rewriteBranchesRaw(raw json.RawMessage) (json.RawMessage, error) {
	if isEmptyJSON(raw) {
		return raw, nil
	}
	if !startsWithJSONDelim(raw, '[') {
		return raw, nil
	}
	var branches []map[string]any
	if err := json.Unmarshal(raw, &branches); err != nil {
		return nil, fmt.Errorf("branches: decode: %w", err)
	}
	for i, branch := range branches {
		if rawGroups, ok, err := rawMessageFromValue(branch["condition_groups"]); err != nil {
			return nil, fmt.Errorf("branches[%d].condition_groups: %w", i, err)
		} else if ok {
			rewritten, err := rewriteConditionGroupsRaw(rawGroups, fmt.Sprintf("branches[%d].condition_groups", i))
			if err != nil {
				return nil, err
			}
			var decoded any
			if err := json.Unmarshal(rewritten, &decoded); err != nil {
				return nil, fmt.Errorf("branches[%d].condition_groups: decode rewritten: %w", i, err)
			}
			branch["condition_groups"] = decoded
		}
		if rawActions, ok, err := rawMessageFromValue(branch["actions"]); err != nil {
			return nil, fmt.Errorf("branches[%d].actions: %w", i, err)
		} else if ok {
			rewritten, err := rewriteActionsRaw(rawActions, fmt.Sprintf("branches[%d].actions", i))
			if err != nil {
				return nil, err
			}
			var decoded any
			if err := json.Unmarshal(rewritten, &decoded); err != nil {
				return nil, fmt.Errorf("branches[%d].actions: decode rewritten: %w", i, err)
			}
			branch["actions"] = decoded
		}
	}
	return marshalRaw(branches, "branches")
}

func actionName(action map[string]any) string {
	if name, _ := action["action"].(string); name != "" {
		return name
	}
	name, _ := action["type"].(string)
	return name
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func rawMessageFromValue(value any) (json.RawMessage, bool, error) {
	if value == nil {
		return nil, false, nil
	}
	switch v := value.(type) {
	case json.RawMessage:
		return v, true, nil
	case []byte:
		return json.RawMessage(v), true, nil
	case string:
		return json.RawMessage(v), true, nil
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, false, err
		}
		return raw, true, nil
	}
}

func isEmptyJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func startsWithJSONDelim(raw json.RawMessage, delim byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed[0] == delim
}

func marshalRaw(value any, surface string) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%s: encode: %w", surface, err)
	}
	return raw, nil
}
