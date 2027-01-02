package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ValidationError contains only structural paths and stable codes. In
// particular, errors returned to clients never contain operands or URLs.
type ValidationError struct {
	Path string `json:"path"`
	Code string `json:"code"`
}

func (e *ValidationError) Error() string { return e.Path + ": " + e.Code }

func (e *ValidationError) Unwrap() error {
	switch e.Code {
	case "webhook_limit":
		return ErrWebhookLimitExceeded
	case "invalid_action", "invalid_params", "missing_actions", "action_trigger", "action_conflicts_tag":
		return ErrInvalidActionParams
	}
	return ErrInvalidConditionValue
}

// Reference contains a condition target that must be resolved by the caller
// in the rule owner's scope before saving or evaluating a rule.
type Reference struct{ Kind, ID, Path string }

type ruleBranch struct {
	Type    string           `json:"type"`
	Groups  []ConditionGroup `json:"condition_groups"`
	Actions []Action         `json:"actions"`
}

type parsedRule struct {
	trigger  string
	flat     []Condition
	logic    string
	groups   []ConditionGroup
	actions  []Action
	branches []ruleBranch
	refs     []Reference

	acceptLegacyTimes bool // read on past times of day that no longer exist
}

// ValidateConditionGroupUpdate prevents clearing the last group from
// silently exposing stale flat conditions. Branches take precedence.
func ValidateConditionGroupUpdate(u *model.AutomationRuleUpdate, previousGroups, effectiveBranches json.RawMessage) error {
	if u.ConditionGroups != nil && u.Conditions == nil && !model.HasNonEmptyBranches(*u.ConditionGroups) &&
		model.HasNonEmptyBranches(previousGroups) && !model.HasNonEmptyBranches(effectiveBranches) {
		return &ValidationError{Path: "condition_groups", Code: "missing_conditions"}
	}
	return nil
}

// NormalizeRule only modifies r on success. A semantic write must use a
// supported trigger, including for mirrored lists that will not execute.
func NormalizeRule(r *model.AutomationRule, tagNameByID map[string]string) error {
	p, err := parseRule(*r, tagNameByID, false)
	if err != nil {
		return err
	}
	out := *r
	out.ConditionsLogic = p.logic
	if p.flat == nil {
		p.flat = []Condition{}
	}
	if p.actions == nil {
		p.actions = []Action{}
	}
	if out.Conditions, err = json.Marshal(p.flat); err != nil {
		return err
	}
	if out.Actions, err = json.Marshal(p.actions); err != nil {
		return err
	}
	if out.ConditionGroups, err = json.Marshal(p.groups); err != nil {
		return err
	}
	if out.Branches, err = json.Marshal(p.branches); err != nil {
		return err
	}
	*r = out
	return nil
}

// ValidateRule validates stored rules. Existing external actions on a manual
// rule remain visible to the simulator but cannot execute.
func ValidateRule(r model.AutomationRule) error {
	_, err := parseRule(r, nil, true)
	return err
}

// OnlyLegacyTimes reports whether times of day that no longer exist are the
// only thing wrong with a stored rule. ValidateRule stops at the first problem,
// so its error alone does not tell.
func OnlyLegacyTimes(r model.AutomationRule) bool {
	_, err := parsedRule{acceptLegacyTimes: true}.parse(r, nil, true)
	return err == nil && ValidateRule(r) != nil
}

func ConditionReferences(r model.AutomationRule) ([]Reference, error) {
	p, err := parseRule(r, nil, true)
	if err != nil {
		return nil, err
	}
	return p.refs, nil
}

// ConditionReferencesForCheck determines whether every source can be checked
// before looking up any target. For invalid stored rules the parser may stop
// before reaching a later condition. Inspect just the field names in that
// case, without ever using unvalidated operands for a lookup.
func ConditionReferencesForCheck(r model.AutomationRule, supports func(string) bool) ([]Reference, bool, error) {
	refs, err := ConditionReferences(r)
	if err != nil {
		return nil, storedSourcesSupported(r, supports), err
	}
	for _, ref := range refs {
		if !supports(ref.Kind) {
			return nil, false, nil
		}
	}
	return refs, true, nil
}

func storedSourcesSupported(r model.AutomationRule, supports func(string) bool) bool {
	var flat []Condition
	var groups []ConditionGroup
	var branches []ParsedBranch
	// Decode each surface independently. Keep the fields that can be read
	// even if a sibling has the wrong type. The original error is retained.
	_ = json.Unmarshal(r.Conditions, &flat)
	_ = json.Unmarshal(r.ConditionGroups, &groups)
	_ = json.Unmarshal(r.Branches, &branches)
	groups = append(groups, ConditionGroup{Conditions: flat})
	for _, branch := range branches {
		groups = append(groups, branch.ConditionGroups...)
	}
	for _, group := range groups {
		for _, c := range group.Conditions {
			if kind := fieldIndex[c.Field].Reference; kind != "" && !supports(kind) {
				return false
			}
		}
	}
	return true
}

func (p parsedRule) executable() []ruleBranch {
	if len(p.branches) > 0 {
		return p.branches
	}
	groups := p.groups
	if len(groups) == 0 {
		groups = []ConditionGroup{{Logic: p.logic, Conditions: p.flat}}
	}
	return []ruleBranch{{Type: "if", Groups: groups, Actions: p.actions}}
}

// ActiveConditions returns only executable conditions, including all
// branches, regardless of activation (an inactive rule can be simulated).
func ActiveConditions(r model.AutomationRule) []Condition {
	p, err := parseRule(r, nil, true)
	if err != nil {
		return nil
	}
	var list []Condition
	for _, b := range p.executable() {
		for _, g := range b.Groups {
			list = append(list, g.Conditions...)
		}
	}
	return list
}

func decodeRuleList(raw json.RawMessage, dst any, path string) error {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !json.Valid(raw) || dec.Decode(dst) != nil {
		return &ValidationError{path, "invalid_array"}
	}
	return nil
}

func normalizedLogic(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "and":
		return "and"
	case "or":
		return "or"
	default:
		return ""
	}
}

func (p *parsedRule) decode(r model.AutomationRule) error {
	for _, part := range []struct {
		raw  json.RawMessage
		dst  any
		path string
	}{
		{r.Branches, &p.branches, "branches"}, {r.ConditionGroups, &p.groups, "condition_groups"}, {r.Conditions, &p.flat, "conditions"}, {r.Actions, &p.actions, "actions"},
	} {
		if err := decodeRuleList(part.raw, part.dst, part.path); err != nil {
			return err
		}
	}
	return nil
}

// NeedsGear checks every surface before resolving identifiers. In particular,
// a null test has no reference and a template can read the assigned name.
func NeedsGear(r model.AutomationRule) bool {
	var p parsedRule
	if p.decode(r) != nil || r.TriggerEvent == gearTrigger {
		return true
	}
	p.groups = append(p.groups, ConditionGroup{Conditions: p.flat})
	for _, b := range append(p.branches, ruleBranch{Groups: p.groups, Actions: p.actions}) {
		for _, g := range b.Groups {
			for _, c := range g.Conditions {
				if f, ok := fieldIndex[c.Field]; !ok || f.Source == "gear" || f.Reference == "gear" {
					return true
				}
			}
		}
		if slices.ContainsFunc(b.Actions, actionNeedsGear) {
			return true
		}
	}
	return false
}

// HiddenWebhookURL stands for the address of a webhook, which often holds a
// secret.
const HiddenWebhookURL = "[hidden]"

// VisibleDefinition returns what a rule does in the form it is written in, but
// without the addresses of its webhooks. ok is false if a stored rule holds
// something this version does not know: nobody can say what that reveals.
func VisibleDefinition(r model.AutomationRule) (definition map[string]any, ok bool) {
	var p parsedRule
	if p.decode(r) != nil || !slices.Contains(Triggers, r.TriggerEvent) || !knownFields(ConditionGroup{Conditions: p.flat}) || !knownFields(p.groups...) || !hideWebhookURLs(p.actions) {
		return nil, false
	}
	for _, b := range p.branches {
		if !knownFields(b.Groups...) || !hideWebhookURLs(b.Actions) {
			return nil, false
		}
	}
	out := map[string]any{"stop_on_match": r.StopOnMatch, "apply_retroactively": r.ApplyRetroactive}
	if len(p.flat) > 0 {
		out["conditions"], out["conditions_logic"] = p.flat, r.ConditionsLogic
	}
	if len(p.groups) > 0 {
		out["condition_groups"] = p.groups
	}
	if len(p.actions) > 0 {
		out["actions"] = p.actions
	}
	if len(p.branches) > 0 {
		out["branches"] = p.branches
	}
	return out, true
}

func knownFields(groups ...ConditionGroup) bool {
	for _, g := range groups {
		for _, c := range g.Conditions {
			if _, ok := fieldIndex[c.Field]; !ok {
				return false
			}
		}
	}
	return true
}

// hideWebhookURLs replaces the addresses in place and keeps only the
// parameters an action has.
func hideWebhookURLs(actions []Action) bool {
	for i, a := range actions {
		def, known := actionIndex[a.Action]
		var params map[string]json.RawMessage
		if !known || len(a.Params) > 0 && json.Unmarshal(a.Params, &params) != nil {
			return false
		}
		maps.DeleteFunc(params, func(name string, _ json.RawMessage) bool { return !slices.Contains(def.Params, name) })
		if a.Action == "webhook" {
			params = map[string]json.RawMessage{"url": json.RawMessage(strconv.Quote(HiddenWebhookURL))}
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return false
		}
		actions[i].Params = raw
	}
	return true
}

func actionNeedsGear(a Action) bool {
	if def, ok := actionIndex[a.Action]; !ok || def.Reference == "gear" {
		return true
	}
	var params struct {
		Template string `json:"template"`
	}
	if json.Unmarshal(a.Params, &params) != nil {
		return true
	}
	for _, token := range templateToken.FindAllString(params.Template, -1) {
		key, _, _ := strings.Cut(token[1:len(token)-1], "|")
		if strings.TrimSpace(key) == "gear_name" {
			return true
		}
	}
	return false
}

func parseRule(r model.AutomationRule, tagNameByID map[string]string, stored bool) (parsedRule, error) {
	return parsedRule{}.parse(r, tagNameByID, stored)
}

func (p parsedRule) parse(r model.AutomationRule, tagNameByID map[string]string, stored bool) (parsedRule, error) {
	p.trigger, p.logic = r.TriggerEvent, normalizedLogic(r.ConditionsLogic)
	if !slices.Contains(Triggers, p.trigger) {
		return p, &ValidationError{"trigger_event", "invalid_trigger"}
	}
	if p.logic == "" {
		return p, &ValidationError{"conditions_logic", "invalid_logic"}
	}
	if err := p.decode(r); err != nil {
		return p, err
	}
	if err := p.conditions(p.flat, "conditions"); err != nil {
		return p, err
	}
	if err := p.checkGroups(p.groups, "condition_groups"); err != nil {
		return p, err
	}
	if len(p.branches) == 0 && len(p.groups) == 0 && len(p.flat) == 0 {
		if r.IsSystem && r.SystemType != nil && slices.Contains([]string{"indoor_sync", "electric_sync", "virtual_sync"}, *r.SystemType) && len(p.actions) == 0 {
			return p, nil
		}
		return p, &ValidationError{"conditions", "missing_conditions"}
	}
	if len(p.branches) == 0 && len(p.actions) == 0 {
		return p, &ValidationError{"actions", "missing_actions"}
	}
	if err := p.checkActions(&p.actions, "actions", tagNameByID, stored); err != nil {
		return p, err
	}
	for i := range p.branches {
		b := &p.branches[i]
		path := fmt.Sprintf("branches[%d]", i)
		if (i == 0 && b.Type != "if") || (i > 0 && b.Type != "else_if" && (i != len(p.branches)-1 || b.Type != "else")) {
			return p, &ValidationError{path + ".type", "invalid_branch"}
		}
		if b.Type == "else" {
			if len(b.Groups) != 0 {
				return p, &ValidationError{path + ".condition_groups", "unexpected_groups"}
			}
			b.Groups = []ConditionGroup{}
		} else if len(b.Groups) == 0 {
			return p, &ValidationError{path + ".condition_groups", "missing_groups"}
		}
		if err := p.checkGroups(b.Groups, path+".condition_groups"); err != nil {
			return p, err
		}
		if len(b.Actions) == 0 {
			return p, &ValidationError{path + ".actions", "missing_actions"}
		}
		if err := p.checkActions(&b.Actions, path+".actions", tagNameByID, stored); err != nil {
			return p, err
		}
	}
	if ValidateWebhookActionCount(r.Actions, r.Branches) != nil {
		return p, &ValidationError{"actions", "webhook_limit"}
	}
	return p, nil
}

func (p *parsedRule) checkGroups(groups []ConditionGroup, path string) error {
	for i := range groups {
		g := &groups[i]
		item := fmt.Sprintf("%s[%d]", path, i)
		g.Logic = normalizedLogic(g.Logic)
		if g.Logic == "" {
			return &ValidationError{item + ".logic", "invalid_logic"}
		}
		if len(g.Conditions) == 0 {
			return &ValidationError{item + ".conditions", "missing_conditions"}
		}
		if err := p.conditions(g.Conditions, item+".conditions"); err != nil {
			return err
		}
	}
	return nil
}

func (p *parsedRule) conditions(list []Condition, path string) error {
	for i := range list {
		c := &list[i]
		item := fmt.Sprintf("%s[%d]", path, i)
		f, ok := fieldIndex[c.Field]
		if !ok {
			return &ValidationError{item + ".field", "unknown_field"}
		}
		if !slices.Contains(f.Triggers, p.trigger) {
			return &ValidationError{item + ".field", "field_trigger"}
		}
		if !slices.Contains(f.Operators, c.Op) {
			return &ValidationError{item + ".op", "invalid_operator"}
		}
		if code := normalizeOperand(f, c, p.acceptLegacyTimes); code != "" {
			return &ValidationError{item + ".value", code}
		}
		if zone, ok := c.Value.(map[string]any); c.Field == "geofence" && ok && zone["shape"] == "polygon" {
			raw, _ := zone["polygon"].(string)
			p.refs = append(p.refs, Reference{Kind: "polygon", ID: raw, Path: item + ".value.polygon"})
		}
		if f.Reference == "" || c.Value == nil {
			continue
		}
		ref := func(id, suffix string) {
			p.refs = append(p.refs, Reference{Kind: f.Reference, ID: id, Path: item + ".value" + suffix})
		}
		switch v := c.Value.(type) {
		case string:
			ref(v, "")
		case []string:
			for j, id := range v {
				ref(id, fmt.Sprintf("[%d]", j))
			}
		case map[string]any:
			ref(v["segment_id"].(string), ".segment_id")
		}
	}
	return nil
}

func normalizeOperand(f FieldDefinition, c *Condition, acceptLegacyTimes bool) string {
	const invalid = "invalid_operand"
	shape := f.ValueTypes[c.Op]
	if shape == "none" {
		c.Value = nil
		return ""
	}
	if isSportTraitConditionField(c.Field) {
		if ValidateSportTraitCondition(*c, "") != nil {
			return invalid
		}
		c.Value, _ = parseSportTraitConditionValues(c.Value, "")
		return ""
	}
	validNumber := func(n float64) bool {
		switch c.Field {
		case "local_start_hour":
			return n >= 0 && n <= 23 && math.Trunc(n) == n
		case "moving_ratio":
			return n >= 0 && n <= 100
		default:
			return true
		}
	}
	switch shape {
	case "tupleList":
		if ValidateSportTupleCondition(*c, "") != nil {
			return invalid
		}
	case "number":
		if n, ok := toFloatOK(c.Value); !ok || !validNumber(n) {
			return invalid
		}
	case "range":
		if lo, hi, ok := parseBetweenRange(c.Value); !ok || !validNumber(lo) || !validNumber(hi) {
			return invalid
		}
	case "bool":
		if _, ok := c.Value.(bool); !ok {
			return invalid
		}
	case "geofence":
		if !validGeometry(c.Value) {
			return invalid
		}
	case "rank", "time":
		key := "rank"
		if shape == "time" {
			key = "time_s"
		}
		params, ok := c.Value.(map[string]any)
		id, _ := params["segment_id"].(string)
		number, isNumber := params[key].(float64)
		if !ok || len(params) != 2 || !model.IsCanonicalUUID(id) || !isNumber || number <= 0 || number != math.Trunc(number) || number > 1<<53-1 {
			return invalid
		}
		params["segment_id"] = strings.ToLower(id)
	case "list", "string":
		var values []string
		if shape == "string" || (f.Reference != "tag" && (c.Op == "contains" || c.Op == "contains_all" || c.Op == "not_contains")) {
			if v, ok := c.Value.(string); ok {
				values = []string{v}
			}
		}
		if values == nil && shape == "list" {
			values, _ = sportConditionListValues(c.Value)
		}
		if len(values) == 0 {
			return invalid
		}
		seen := map[string]bool{}
		normalized := make([]string, 0, len(values))
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return invalid
			}
			if f.Reference != "" {
				if !model.IsCanonicalUUID(value) {
					return invalid
				}
				value = strings.ToLower(value)
			}
			if f.Field == "source" {
				value = strings.ToLower(value)
			}
			if f.Field == "sport_type" && validateCanonicalSportValue(value, "", c.Op) != nil {
				return invalid
			}
			if len(f.Options) > 0 && f.InputType != "text" && !slices.Contains(f.Options, value) && (f.Field != "intensity" || value != "intensiv") {
				if f.Field != "time_of_day" || !slices.Contains([]string{"frueh", "morgen", "mittag", "nachmittag", "abend"}, value) {
					return invalid
				}
				if !acceptLegacyTimes {
					return "legacy_time_of_day"
				}
			}
			if !seen[value] {
				normalized = append(normalized, value)
				seen[value] = true
			}
		}
		if shape == "list" {
			c.Value = normalized
		} else {
			c.Value = normalized[0]
		}
	default:
		return invalid
	}
	return ""
}

func validGeometry(value any) bool {
	if validateGeofenceValue(value) != nil {
		return false
	}
	params := value.(map[string]any)
	for name, choices := range map[string][]string{"check": {"", "start", "end", "track", "dwell"}, "mode": {"", "inside", "outside"}, "shape": {"", "circle", "polygon"}} {
		if v, present := params[name]; present {
			if s, ok := v.(string); !ok || !slices.Contains(choices, s) {
				return false
			}
		}
	}
	return true
}

var templateToken = regexp.MustCompile(`\{[^}]+\}`)

func (p parsedRule) checkActions(list *[]Action, path string, tags map[string]string, stored bool) error {
	if len(*list) == 0 {
		return nil
	}
	actions := make([]ruleActionMap, 0, len(*list))
	sportWrite := false
	for i, a := range *list {
		item := fmt.Sprintf("%s[%d]", path, i)
		def, ok := actionIndex[a.Action]
		if !ok {
			return &ValidationError{item + ".action", "invalid_action"}
		}
		if !slices.Contains(def.Triggers, p.trigger) && (!stored || p.trigger != manualTrigger || !def.External) {
			return &ValidationError{item + ".action", "action_trigger"}
		}
		var params map[string]any
		if json.Unmarshal(a.Params, &params) != nil || params == nil {
			return &ValidationError{item + ".params", "invalid_params"}
		}
		m := ruleActionMap{"action": a.Action, "params": params}
		if def.Reference != "" && !model.IsCanonicalUUID(toStringValue(params[def.Params[0]])) {
			return &ValidationError{item + ".params." + def.Params[0], "invalid_params"}
		}
		if validateRuleActionParams(m, item) != nil {
			return &ValidationError{item + ".params", "invalid_params"}
		}
		switch a.Action {
		case "set_intensity", "set_visibility":
			key := def.Params[0]
			value := params[key].(string)
			if !slices.Contains(fieldIndex[key].Options, value) && (key != "intensity" || value != "intensiv") {
				return &ValidationError{item + ".params." + key, "invalid_params"}
			}
		case "set_sport_type":
			sub, valid := params["sub_type"].(string)
			if _, present := params["sub_type"]; present && !valid {
				return &ValidationError{item + ".params.sub_type", "invalid_params"}
			}
			if sportWrite || !sport.IsSelectableTuple(params["sport_type"].(string), sub) {
				return &ValidationError{item + ".params.sport_type", "invalid_params"}
			}
			sportWrite = true
		case "notify":
			if p.trigger == gearTrigger && templateToken.MatchString(params["template"].(string)) {
				return &ValidationError{item + ".params.template", "invalid_params"}
			}
		}
		actions = append(actions, m)
	}
	normalized, err := normalizeActionMaps(actions, tags)
	if err != nil {
		if errors.Is(err, ErrActionConflictsTag) {
			return &ValidationError{path, "action_conflicts_tag"}
		}
		return &ValidationError{path, "invalid_params"}
	}
	out := make([]Action, 0, len(normalized))
	for _, m := range normalized {
		raw, err := json.Marshal(m["params"])
		if err != nil {
			return &ValidationError{path, "invalid_params"}
		}
		out = append(out, Action{Action: m["action"].(string), Params: raw})
	}
	*list = out
	return nil
}
