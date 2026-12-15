package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

type ruleActionMap map[string]any

var (
	// ErrInvalidActionParams marks a rule action whose params are malformed.
	ErrInvalidActionParams = errors.New("invalid action params")
	// ErrActionConflictsTag marks a modifier action that contradicts a tag action
	// targeting the same modifier's system tag in the same action list.
	ErrActionConflictsTag = errors.New("action conflicts with tag")
	// ErrWebhookLimitExceeded marks a rule or user exceeding the webhook caps.
	ErrWebhookLimitExceeded = errors.New("webhook limit exceeded")
)

const (
	// MaxWebhookActionsPerRule caps webhook actions across a rule's flat
	// actions and all branch actions combined.
	MaxWebhookActionsPerRule = 3
	// MaxActiveWebhookRulesPerUser caps active rules containing a webhook action.
	MaxActiveWebhookRulesPerUser = 10
)

// paramsError keeps the original message text while matching ErrInvalidActionParams.
type paramsError struct{ msg string }

func (e *paramsError) Error() string        { return e.msg }
func (e *paramsError) Is(target error) bool { return target == ErrInvalidActionParams }

func invalidParams(format string, args ...any) error {
	return &paramsError{msg: fmt.Sprintf(format, args...)}
}

type systemModifier struct {
	Action        string
	Field         string
	Param         string
	TagName       string
	HumanName     string
	OnlySportType string
}

func systemModifiers() []systemModifier {
	out := make([]systemModifier, 0)
	for _, key := range RulesApplicableModifierKeys {
		def, ok := sport.SportModifierByKey(key)
		if !ok {
			continue
		}
		modifier := systemModifier{
			Action:    def.ActionName,
			Field:     def.JSONKey,
			Param:     def.ActionParam,
			HumanName: def.LabelDE,
		}
		if s, ok := tags.SystemTagSyncByModifierKey(key); ok {
			modifier.TagName = s.SystemTag
			modifier.OnlySportType = s.OnlySportType
		}
		out = append(out, modifier)
	}
	return out
}

// NormalizeRuleActions validates and normalizes an automation-rule action array.
// tagCodeByID maps user-owned system tag IDs to their non-empty system_code
// (e.g. "is_indoor", "is_electric"); unknown or uncoded tag IDs are preserved
// without name-based modifier matching.
func NormalizeRuleActions(raw json.RawMessage, tagCodeByID map[string]string) (json.RawMessage, error) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, nil
	}
	var actions []ruleActionMap
	if err := json.Unmarshal(raw, &actions); err != nil {
		return nil, fmt.Errorf("decode actions: %w", err)
	}
	normalized, err := normalizeActionMaps(actions, tagCodeByID)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("encode actions: %w", err)
	}
	return out, nil
}

// NormalizeRuleBranches applies NormalizeRuleActions to every branch action list.
func NormalizeRuleBranches(raw json.RawMessage, tagCodeByID map[string]string) (json.RawMessage, error) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, nil
	}
	var branches []map[string]any
	if err := json.Unmarshal(raw, &branches); err != nil {
		return nil, fmt.Errorf("decode branches: %w", err)
	}
	for i, branch := range branches {
		rawActions, ok := branch["actions"]
		if !ok {
			continue
		}
		actionBytes, err := json.Marshal(rawActions)
		if err != nil {
			return nil, fmt.Errorf("branches[%d].actions: encode: %w", i, err)
		}
		normalized, err := NormalizeRuleActions(actionBytes, tagCodeByID)
		if err != nil {
			return nil, fmt.Errorf("branches[%d].actions: %w", i, err)
		}
		var decoded []ruleActionMap
		if err := json.Unmarshal(normalized, &decoded); err != nil {
			return nil, fmt.Errorf("branches[%d].actions: decode normalized: %w", i, err)
		}
		branch["actions"] = decoded
	}
	out, err := json.Marshal(branches)
	if err != nil {
		return nil, fmt.Errorf("encode branches: %w", err)
	}
	return out, nil
}

func normalizeActionMaps(actions []ruleActionMap, tagNameByID map[string]string) ([]ruleActionMap, error) {
	type modifierState struct {
		seen  bool
		value bool
	}
	states := map[string]modifierState{}
	out := make([]ruleActionMap, 0, len(actions))
	cyclingActionContext := ruleActionsSetCycling(actions)
	nonCyclingActionContext := ruleActionsSetNonCycling(actions)

	for i, action := range actions {
		if err := validateRuleActionParams(action, fmt.Sprintf("actions[%d]", i)); err != nil {
			return nil, err
		}
		lowercaseReferenceID(action)
		actionName, _ := action["action"].(string)
		if modifier, stateKey, value, ok := modifierWriteFromAction(action); ok {
			if state := states[stateKey]; state.seen && state.value != value {
				return nil, fmt.Errorf("conflicting writes to %s", stateKey)
			}
			if err := validateModifierAgainstExistingTags(modifier, value, out, tagNameByID, nonCyclingActionContext); err != nil {
				return nil, err
			}
			states[stateKey] = modifierState{seen: true, value: value}
			if value && modifier.TagName != "" && systemTagAppliesToModifier(modifier, modifier.Field, cyclingActionContext) {
				out = removeSystemTagActions(out, modifier, tagNameByID, "add_tag")
			}
			out = append(out, action)
			continue
		}

		if actionName == "add_tag" || actionName == "remove_tag" {
			tagKey := tagNameForAction(action, tagNameByID)
			if tagKey != "" {
				for _, modifier := range systemModifiers() {
					if !modifierMatchesTagKey(modifier, tagKey) {
						continue
					}
					state := states[modifier.Field]
					if actionName == "add_tag" && state.seen && state.value && systemTagAppliesToModifier(modifier, tagKey, cyclingActionContext) {
						goto skipAction
					}
					if !systemTagConflictsWithModifier(modifier, tagKey, nonCyclingActionContext) {
						continue
					}
					if actionName == "add_tag" && state.seen && !state.value {
						return nil, fmt.Errorf("%w: %s=false conflicts with add_tag(%s)", ErrActionConflictsTag, modifier.HumanName, modifier.TagName)
					}
					if actionName == "remove_tag" && state.seen && state.value {
						return nil, fmt.Errorf("%w: %s=true conflicts with remove_tag(%s)", ErrActionConflictsTag, modifier.HumanName, modifier.TagName)
					}
				}
			}
		}

		out = append(out, action)
	skipAction:
	}

	return out, nil
}

func validateRuleActionParams(action ruleActionMap, surface string) error {
	actionName, _ := action["action"].(string)
	params, _ := action["params"].(map[string]any)
	def, ok := actionIndex[actionName]
	if !ok {
		return invalidParams("%s: unsupported action", surface)
	}
	for key := range params {
		if !slices.Contains(def.Params, key) {
			if actionName == "webhook" && key == "allowlist" {
				return invalidParams("%s: webhook params.allowlist is not permitted; allowlists are server-configured", surface)
			}
			return invalidParams("%s: unsupported parameter", surface)
		}
	}
	if modifier, ok := modifierForAction(actionName); ok {
		value, valid := modifierBool(params, modifier.Param)
		if !valid {
			return invalidParams("%s: %s requires an unambiguous boolean", surface, actionName)
		}
		params[modifier.Param] = value
		delete(params, "value")
	}
	switch actionName {
	case "set_gear":
		if !nonEmptyStringParam(params, "gear_id") {
			return invalidParams("%s: set_gear requires params.gear_id", surface)
		}
	case "add_tag", "remove_tag":
		if !nonEmptyStringParam(params, "tag_id") {
			return invalidParams("%s: %s requires params.tag_id", surface, actionName)
		}
	case "set_visibility":
		if !nonEmptyStringParam(params, "visibility") {
			return invalidParams("%s: set_visibility requires params.visibility", surface)
		}
	case "set_sport_type":
		if !nonEmptyStringParam(params, "sport_type") {
			return invalidParams("%s: set_sport_type requires params.sport_type", surface)
		}
	case "prepend_title", "append_title", "set_description":
		limit, option := 200, "overwrite_manual"
		tmpl, _ := params["template"].(string)
		if actionName == "set_description" {
			limit, option = 2000, "only_if_empty"
		} else {
			for _, token := range templateToken.FindAllString(tmpl, -1) {
				key, _, _ := strings.Cut(token[1:len(token)-1], "|")
				if strings.TrimSpace(key) == "title" {
					return invalidParams("%s: title fragments cannot include {title}", surface)
				}
			}
		}
		if strings.TrimSpace(tmpl) == "" || utf8.RuneCountInString(tmpl) > limit {
			return invalidParams("%s: %s requires a template of 1 to %d characters", surface, actionName, limit)
		}
		if value, ok := params[option]; ok {
			if _, valid := value.(bool); !valid {
				return invalidParams("%s: %s must be boolean", surface, option)
			}
		}
	case "set_name":
		if !nonEmptyStringParam(params, "template") {
			return invalidParams("%s: set_name requires params.template", surface)
		}
	case "set_intensity":
		if !nonEmptyStringParam(params, "intensity") {
			return invalidParams("%s: set_intensity requires params.intensity", surface)
		}
	case "set_field":
		if !nonEmptyStringParam(params, "field") {
			return invalidParams("%s: set_field requires params.field", surface)
		}
		field, _ := params["field"].(string)
		if _, allowed := AllowedSetFieldBoolColumns[field]; !allowed {
			return invalidParams("%s: set_field params.field %q is not a supported column", surface, field)
		}
		rawValue, hasValue := params["value"]
		if !hasValue {
			return invalidParams("%s: set_field requires params.value", surface)
		}
		if _, isBool := rawValue.(bool); !isBool {
			return invalidParams("%s: set_field params.value must be a boolean", surface)
		}
	case "run_task":
		scheduleID, _ := params["schedule_id"].(string)
		if !isCanonicalUUID(scheduleID) {
			return &ValidationError{Path: surface + ".params.schedule_id", Code: "invalid_params"}
		}
	case "notify", "webhook":
		if !nonEmptyStringParam(params, "template") && actionName == "notify" {
			return invalidParams("%s: notify requires params.template", surface)
		}
		if actionName == "webhook" {
			if !nonEmptyStringParam(params, "url") {
				return invalidParams("%s: webhook requires params.url", surface)
			}
			rawURL, _ := params["url"].(string)
			if err := validateWebhookURLSyntax(rawURL); err != nil {
				return invalidParams("%s: webhook params.url: %v", surface, err)
			}
		}
	}
	return nil
}

func validateWebhookURLSyntax(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("is not a valid URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return errors.New("must use http or https")
	}
	if parsed.Hostname() == "" {
		return errors.New("must contain a host")
	}
	if parsed.User != nil {
		return errors.New("must not contain credentials")
	}
	return nil
}

// referenceParams names the id parameter of each action that references a
// row of the user.
var referenceParams = func() map[string]string {
	refs := map[string]string{}
	for _, a := range Actions {
		if a.Reference != "" {
			refs[a.Action] = a.Params[0]
		}
	}
	return refs
}()

// lowercaseReferenceID stores a canonical UUID reference in lower case, the
// form the database returns, so that comparisons with stored ids and the
// text search for tag ids match whatever case the client sent.
func lowercaseReferenceID(action ruleActionMap) {
	name, _ := action["action"].(string)
	key, ok := referenceParams[name]
	if !ok {
		return
	}
	params, _ := action["params"].(map[string]any)
	if id, ok := params[key].(string); ok && isCanonicalUUID(id) {
		params[key] = strings.ToLower(id)
	}
}

// isCanonicalUUID accepts only the hyphenated 36-character form (either
// case); uuid.Parse also takes braced, urn:uuid: and bare 32-hex forms.
func isCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}

func nonEmptyStringParam(params map[string]any, key string) bool {
	if params == nil {
		return false
	}
	value, _ := params[key].(string)
	return strings.TrimSpace(value) != ""
}

func ruleActionsSetCycling(actions []ruleActionMap) bool {
	for _, action := range actions {
		actionName, _ := action["action"].(string)
		if actionName != "set_sport_type" {
			continue
		}
		params, _ := action["params"].(map[string]any)
		if params == nil {
			continue
		}
		if sportType, _ := params["sport_type"].(string); sportType == "cycling" {
			return true
		}
	}
	return false
}

func ruleActionsSetNonCycling(actions []ruleActionMap) bool {
	for _, action := range actions {
		actionName, _ := action["action"].(string)
		if actionName != "set_sport_type" {
			continue
		}
		params, _ := action["params"].(map[string]any)
		if params == nil {
			continue
		}
		if sportType, _ := params["sport_type"].(string); sportType != "" && sportType != "cycling" {
			return true
		}
	}
	return false
}

func modifierMatchesTagKey(modifier systemModifier, tagKey string) bool {
	return tagKey != "" && modifier.TagName != "" && tagKey == modifier.Field
}

func systemTagAppliesToModifier(modifier systemModifier, tagKey string, cyclingActionContext bool) bool {
	if !modifierMatchesTagKey(modifier, tagKey) {
		return false
	}
	if modifier.OnlySportType == "cycling" {
		return cyclingActionContext
	}
	return true
}

func systemTagConflictsWithModifier(modifier systemModifier, tagKey string, nonCyclingActionContext bool) bool {
	if !modifierMatchesTagKey(modifier, tagKey) {
		return false
	}
	if modifier.OnlySportType == "cycling" {
		return !nonCyclingActionContext
	}
	return true
}

func modifierForAction(action string) (systemModifier, bool) {
	for _, modifier := range systemModifiers() {
		if modifier.Action == action {
			return modifier, true
		}
	}
	return systemModifier{}, false
}

func modifierForField(field string) (systemModifier, bool) {
	for _, modifier := range systemModifiers() {
		if modifier.Field == field {
			return modifier, true
		}
	}
	return systemModifier{}, false
}

func modifierWriteFromAction(action ruleActionMap) (systemModifier, string, bool, bool) {
	actionName, _ := action["action"].(string)
	if modifier, ok := modifierForAction(actionName); ok {
		params, _ := action["params"].(map[string]any)
		value, valid := modifierBool(params, modifier.Param)
		return modifier, modifier.Field, value, valid
	}
	if actionName != "set_field" {
		return systemModifier{}, "", false, false
	}
	params, _ := action["params"].(map[string]any)
	if params == nil {
		return systemModifier{}, "", false, false
	}
	field, _ := params["field"].(string)
	modifier, ok := modifierForField(field)
	if !ok {
		return systemModifier{}, "", false, false
	}
	value, ok := params["value"].(bool)
	return modifier, field, value, ok
}

// A legacy value is accepted only when every supplied spelling is a bool
// and both spellings agree. Missing parameters never imply a write.
func modifierBool(params map[string]any, param string) (bool, bool) {
	raw, named := params[param]
	fallback, legacy := params["value"]
	v, valid := raw.(bool)
	alt, altValid := fallback.(bool)
	if !named {
		return alt, altValid
	}
	return v, valid && (!legacy || (altValid && alt == v))
}

func tagNameForAction(action ruleActionMap, tagNameByID map[string]string) string {
	params, _ := action["params"].(map[string]any)
	if params == nil {
		return ""
	}
	tagID, _ := params["tag_id"].(string)
	if tagID == "" {
		return ""
	}
	if v, ok := tagNameByID[tagID]; ok {
		return v
	}
	return tagNameByID[strings.ToLower(tagID)]
}

func validateModifierAgainstExistingTags(modifier systemModifier, value bool, actions []ruleActionMap, tagNameByID map[string]string, nonCyclingActionContext bool) error {
	for _, action := range actions {
		actionName, _ := action["action"].(string)
		tagKey := tagNameForAction(action, tagNameByID)
		if !systemTagConflictsWithModifier(modifier, tagKey, nonCyclingActionContext) {
			continue
		}
		if actionName == "add_tag" && !value {
			return fmt.Errorf("%w: %s=false conflicts with add_tag(%s)", ErrActionConflictsTag, modifier.HumanName, modifier.TagName)
		}
		if actionName == "remove_tag" && value {
			return fmt.Errorf("%w: %s=true conflicts with remove_tag(%s)", ErrActionConflictsTag, modifier.HumanName, modifier.TagName)
		}
	}
	return nil
}

func removeSystemTagActions(actions []ruleActionMap, modifier systemModifier, tagNameByID map[string]string, actionName string) []ruleActionMap {
	out := make([]ruleActionMap, 0, len(actions))
	for _, action := range actions {
		name, _ := action["action"].(string)
		tagKey := tagNameForAction(action, tagNameByID)
		if name == actionName && modifierMatchesTagKey(modifier, tagKey) {
			continue
		}
		out = append(out, action)
	}
	return out
}

// decodeActionLists decodes the flat actions and every branches[].actions list.
// Absent or null inputs yield no lists.
func decodeActionLists(actions, branches json.RawMessage) (flat []ruleActionMap, perBranch [][]ruleActionMap, err error) {
	if trimmed := bytes.TrimSpace(actions); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &flat); err != nil {
			return nil, nil, fmt.Errorf("%w: decode actions: %v", ErrInvalidActionParams, err)
		}
	}
	if trimmed := bytes.TrimSpace(branches); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var decoded []struct {
			Actions []ruleActionMap `json:"actions"`
		}
		if err := json.Unmarshal(trimmed, &decoded); err != nil {
			return nil, nil, fmt.Errorf("%w: decode branches: %v", ErrInvalidActionParams, err)
		}
		for _, b := range decoded {
			perBranch = append(perBranch, b.Actions)
		}
	}
	return flat, perBranch, nil
}

// ExtractReferencedActionIDs collects the distinct tag IDs (add_tag, remove_tag),
// gear IDs (set_gear) and schedule IDs (run_task) referenced by the actions
// and every branch's actions. IDs are returned as canonical lowercase UUIDs; a
// malformed or non-canonical UUID (braced, urn:uuid:, unhyphenated) yields
// ErrInvalidActionParams. Missing or empty IDs are skipped here because
// validateRuleActionParams already rejects them (set_gear has no "clear gear"
// form: gear_id is required and non-empty).
func ExtractReferencedActionIDs(actions, branches json.RawMessage) (tagIDs, gearIDs, scheduleIDs []string, err error) {
	flat, perBranch, err := decodeActionLists(actions, branches)
	if err != nil {
		return nil, nil, nil, err
	}
	seen := map[string]map[string]struct{}{"tag_id": {}, "gear_id": {}, "schedule_id": {}}
	collect := func(list []ruleActionMap) error {
		for _, action := range list {
			name, _ := action["action"].(string)
			params, _ := action["params"].(map[string]any)
			key, ok := referenceParams[name]
			if !ok {
				continue
			}
			raw, _ := params[key].(string)
			if raw == "" {
				continue
			}
			// Only the hyphenated 36-character form (either case) is accepted.
			// uuid.Parse also takes braced, urn:uuid: and bare 32-hex forms,
			// which would be validated here but stored raw in the rule.
			if len(raw) != 36 {
				return fmt.Errorf("%w: %s %q is not a canonical UUID", ErrInvalidActionParams, key, raw)
			}
			parsed, perr := uuid.Parse(raw)
			if perr != nil {
				return fmt.Errorf("%w: %s %q is not a valid UUID", ErrInvalidActionParams, key, raw)
			}
			canonical := parsed.String()
			if _, dup := seen[key][canonical]; dup {
				continue
			}
			seen[key][canonical] = struct{}{}
			switch key {
			case "tag_id":
				tagIDs = append(tagIDs, canonical)
			case "gear_id":
				gearIDs = append(gearIDs, canonical)
			default:
				scheduleIDs = append(scheduleIDs, canonical)
			}
		}
		return nil
	}
	if err := collect(flat); err != nil {
		return nil, nil, nil, err
	}
	for _, list := range perBranch {
		if err := collect(list); err != nil {
			return nil, nil, nil, err
		}
	}
	return tagIDs, gearIDs, scheduleIDs, nil
}

// CountWebhookActions counts webhook actions over the flat actions and all
// branch actions. Undecodable input counts as zero.
func CountWebhookActions(actions, branches json.RawMessage) int {
	flat, perBranch, err := decodeActionLists(actions, branches)
	if err != nil {
		return 0
	}
	count := countWebhooks(flat)
	for _, list := range perBranch {
		count += countWebhooks(list)
	}
	return count
}

func countWebhooks(list []ruleActionMap) int {
	n := 0
	for _, action := range list {
		if name, _ := action["action"].(string); name == "webhook" {
			n++
		}
	}
	return n
}

// ValidateWebhookActionCount rejects rules with more than MaxWebhookActionsPerRule
// webhook actions across actions and branches combined.
func ValidateWebhookActionCount(actions, branches json.RawMessage) error {
	if CountWebhookActions(actions, branches) > MaxWebhookActionsPerRule {
		return fmt.Errorf("%w: max %d webhook actions per rule", ErrWebhookLimitExceeded, MaxWebhookActionsPerRule)
	}
	return nil
}

// ValidateRuleActionParamsJSON is the stateless save-time check: per-action
// params validation over actions and branches plus the webhook count cap.
func ValidateRuleActionParamsJSON(actions, branches json.RawMessage) error {
	flat, perBranch, err := decodeActionLists(actions, branches)
	if err != nil {
		return err
	}
	for i, action := range flat {
		if err := validateRuleActionParams(action, fmt.Sprintf("actions[%d]", i)); err != nil {
			return err
		}
	}
	for bi, list := range perBranch {
		for i, action := range list {
			if err := validateRuleActionParams(action, fmt.Sprintf("branches[%d].actions[%d]", bi, i)); err != nil {
				return err
			}
		}
	}
	return ValidateWebhookActionCount(actions, branches)
}
