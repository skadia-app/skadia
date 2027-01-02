package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

var createTagInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "minLength": 1},
    "color": {"type": "string"},
    "text_color": {"type": "string"},
    "description": {"type": "string"},
    "conditions": {"type": ["array", "null"]},
    "condition_groups": {"type": "array"},
    "conditions_logic": {"type": "string", "enum": ["and", "or"]},
    "lat": {"type": "number"},
    "lng": {"type": "number"}
  },
  "required": ["name"],
  "additionalProperties": false
}`)

var updateTagInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "tag_id": {"type": "string", "minLength": 1},
    "prepared_assignments": {"type": "integer", "description": "Set by the server. Omit this field."},
    "fields": {
      "type": "object",
      "properties": {
        "name": {"type": "string", "minLength": 1},
        "color": {"type": "string"},
        "text_color": {"type": "string"},
        "description": {"type": "string"},
        "conditions": {"type": ["array", "null"]},
        "condition_groups": {"type": ["array", "null"]},
        "conditions_logic": {"type": "string", "enum": ["and", "or"]},
        "lat": {"type": ["number", "null"]},
        "lng": {"type": ["number", "null"]}
      },
      "additionalProperties": false,
      "minProperties": 1
    }
  },
  "required": ["tag_id", "fields"],
  "additionalProperties": false
}`)

var deleteTagInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "tag_id": {"type": "string", "format": "uuid"}
  },
  "required": ["tag_id"],
  "additionalProperties": false
}`)

func WriteTagTools() []*Tool {
	return []*Tool{
		CreateTagTool(),
		UpdateTagTool(),
		DeleteTagTool(),
	}
}

func RegisterTagTools(reg *Registry) {
	for _, tool := range WriteTagTools() {
		reg.Register(tool)
	}
}

func CreateTagTool() *Tool {
	return &Tool{
		Name:                 "create_tag",
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Create a manual tag after user confirmation. Conditions may be null and do not enable automatic tagging.",
		ExternalDescription:  "Create a tag. It takes effect at once. Conditions may be null and do not assign the tag automatically, an automation rule does that.",
		InputSchema:          createTagInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeCreateTag,
		SummaryParams:        []string{"kind", "tag"},
		ExecuteWrite:         executeCreateTag,
	}
}

func UpdateTagTool() *Tool {
	return &Tool{
		Name:                 "update_tag",
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Update a user-owned tag after user confirmation.",
		ExternalDescription:  "Change one of the user's tags. The change takes effect at once, except for a new location of a tag that activities have: the user has to approve that in Skadia first.",
		InputSchema:          updateTagInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true, ServerFields: []string{"prepared_assignments"}},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		PrepareWrite:         prepareUpdateTag,
		SummaryForUser:       summarizeUpdateTag,
		SummaryParams:        []string{"fields", "tag"},
		ExecuteWrite:         executeUpdateTag,
	}
}

func DeleteTagTool() *Tool {
	return &Tool{
		Name:                 "delete_tag",
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeTags),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Delete a user-owned tag after user confirmation.",
		ExternalDescription:  "Ask the user to let one of their tags be deleted. Nothing changes until the user approves it in Skadia. Activities and routes then lose the tag.",
		InputSchema:          deleteTagInputSchema,
		Permission:           PermissionWriteDestructive,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalApproval},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepareDeleteTag),
		PrepareWrite:         prepareDeleteTag,
		SummaryParams:        []string{"direct_assignments", "removals", "routes", "rules", "tag", "zone"},
		ExecuteWrite:         executeDeleteTag,
	}
}

type createTagArgs struct {
	Name            string          `json:"name"`
	Color           string          `json:"color"`
	TextColor       string          `json:"text_color"`
	Description     *string         `json:"description"`
	Conditions      json.RawMessage `json:"conditions,omitempty"`
	ConditionGroups json.RawMessage `json:"condition_groups,omitempty"`
	ConditionsLogic string          `json:"conditions_logic,omitempty"`
	Lat             *float64        `json:"lat"`
	Lng             *float64        `json:"lng"`
}

type updateTagArgs struct {
	PreparedAssignments json.RawMessage `json:"prepared_assignments"`
	TagID               string          `json:"tag_id"`
	Fields              struct {
		Name            *string         `json:"name"`
		Color           *string         `json:"color"`
		TextColor       *string         `json:"text_color"`
		Description     *string         `json:"description"`
		Conditions      json.RawMessage `json:"conditions,omitempty"`
		ConditionGroups json.RawMessage `json:"condition_groups,omitempty"`
		ConditionsLogic *string         `json:"conditions_logic"`
		Lat             json.RawMessage `json:"lat"`
		Lng             json.RawMessage `json:"lng"`
	} `json:"fields"`
}

type deleteTagArgs struct {
	TagID string `json:"tag_id"`
}

func executeCreateTag(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, err := decodeCreateTagArgs(args)
	if err != nil {
		return nil, err
	}
	tag, err := deps.DB.CreateTagTx(ctx, deps.Tx, userID, strings.TrimSpace(in.Name), defaultTagColor(in.Color), defaultTagTextColor(in.TextColor), false, rawBytes(in.Conditions), rawBytes(in.ConditionGroups), in.ConditionsLogic, in.Description, in.Lat, in.Lng)
	if err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": tag.ID, "tag_id": tag.ID, "status": "ok"}, nil
}

// tagUpdateError gives the assistant the same fixed reasons during preparation
// and execution.
func tagUpdateError(err error) error {
	switch {
	case errors.Is(err, database.ErrNotFound):
		return agent.ErrToolForbidden
	case errors.Is(err, database.ErrSystemTagFieldImmutable):
		return agent.ToolInputError(database.ErrSystemTagFieldImmutable.Error())
	default:
		return err
	}
}

func checkTagLocationChange(ctx context.Context, deps *WriteExecutionDeps, userID string, in updateTagArgs) (int, error) {
	var prepared *int
	if json.Unmarshal(in.PreparedAssignments, &prepared) != nil || prepared == nil || *prepared < 0 {
		return 0, agent.ToolInputError("Location change needs a new request.")
	}
	// Acquire the same transaction lock as UpdateTagTx before counting.
	if err := database.LockUserTagAutomationLifecycleTx(ctx, deps.Tx, userID); err != nil {
		return 0, err
	}
	_, current, err := database.TagUpdateTarget(ctx, deps.Tx, in.TagID, userID, true)
	if err != nil {
		return 0, tagUpdateError(err)
	}
	if *prepared == 0 && current > 0 {
		return 0, agent.ToolInputError("Tag now has linked activities. Ask for a new request.")
	}
	return current, nil
}

func executeUpdateTag(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, err := decodeUpdateTagArgs(args)
	if err != nil {
		return nil, err
	}
	lat, lng, locationPresent, err := updateTagLocation(in)
	if err != nil {
		return nil, err
	}
	var assignments int
	if locationPresent {
		assignments, err = checkTagLocationChange(ctx, deps, userID, in)
		if err != nil {
			return nil, err
		}
	}
	conditions, conditionGroups := rawPointerBytes(in.Fields.Conditions), rawPointerBytes(in.Fields.ConditionGroups)
	var isAuto *bool
	if conditions != nil && bytes.Equal(bytes.TrimSpace(*conditions), []byte("null")) {
		v := false
		isAuto = &v
	}
	tag, err := deps.DB.UpdateTagTx(ctx, deps.Tx, in.TagID, userID, trimmedStringValue(in.Fields.Name), tagColorValue(in.Fields.Color), tagColorValue(in.Fields.TextColor), isAuto, conditions, conditionGroups, in.Fields.ConditionsLogic, in.Fields.Description, lat, lng, locationPresent)
	if err != nil {
		return nil, tagUpdateError(err)
	}
	if tag == nil {
		return nil, agent.ErrToolForbidden
	}
	if lat != nil && assignments > 0 {
		start := deps.StartTagLocationBackfill
		if start == nil {
			return nil, errors.New("tag location refresh is not configured")
		}
		tagID := tag.ID
		if err := appendAfterCommit(deps, func(work context.Context) { start(work, userID, tagID) }); err != nil {
			return nil, err
		}
	}
	return map[string]any{"affected_id": tag.ID, "tag_id": tag.ID, "status": "ok"}, nil
}

const protectedDeleteTag = agent.ToolInputError("System tags cannot be deleted")

func canonicalTagID(field, id string) (string, error) {
	if !model.IsCanonicalUUID(id) {
		return "", agent.ToolInputError(field + " must be a UUID")
	}
	return strings.ToLower(id), nil
}

func decodeDeleteTagArgs(raw json.RawMessage) (deleteTagArgs, error) {
	var in deleteTagArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, agent.ToolInputError("tag_id must be a UUID")
	}
	var err error
	in.TagID, err = canonicalTagID("tag_id", in.TagID)
	return in, err
}

func executeDeleteTag(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	in, err := decodeDeleteTagArgs(args)
	if err != nil {
		return nil, err
	}
	users, err := deps.DB.DeleteTagTx(ctx, deps.Tx, in.TagID, userID)
	if err != nil {
		if errors.Is(err, database.ErrSystemTagProtected) {
			return nil, protectedDeleteTag
		}
		return nil, err
	}
	if err := startTagRechecksAfterCommit(deps, users); err != nil {
		return nil, err
	}
	return map[string]any{"affected_id": in.TagID, "tag_id": in.TagID, "status": "ok"}, nil
}

func startTagRechecksAfterCommit(deps *WriteExecutionDeps, users []string) error {
	if len(users) == 0 {
		return nil
	}
	db := deps.DB
	targets := slices.Clone(users)
	return appendAfterCommit(deps, func(ctx context.Context) { db.StartQueuedRecompute(ctx, targets...) })
}

func summarizeCreateTag(_ context.Context, _ *Deps, _ string, args json.RawMessage) (WriteSummary, error) {
	in, err := decodeCreateTagArgs(args)
	if err != nil {
		return WriteSummary{}, err
	}
	name := strings.TrimSpace(in.Name)
	return WriteSummary{
		Text:   fmt.Sprintf("Create new tag '%s'", name),
		Params: map[string]any{"tag": name, "kind": "plain"},
	}, nil
}

func summarizeUpdateTag(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	prepared, err := prepareUpdateTag(ctx, deps, userID, args)
	if err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{Text: prepared.Summary, Params: prepared.SummaryParams}, nil
}

func prepareUpdateTag(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
	in, err := decodeUpdateTagArgs(args)
	if err != nil {
		return nil, err
	}
	location := len(in.Fields.Lat) > 0
	name, count, err := database.TagUpdateTarget(ctx, deps.DB.Pool, in.TagID, userID, location)
	if err != nil {
		return nil, tagUpdateError(err)
	}
	// Bind the exact proposed fields, including explicit nulls, before
	// normalization for storage. Never carry a caller-supplied count forward.
	var raw struct {
		Fields json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(args, &raw); err != nil {
		return nil, err
	}
	proposal := map[string]any{"tag_id": in.TagID, "fields": raw.Fields}
	if location {
		proposal["prepared_assignments"] = count
	}
	pinned, err := json.Marshal(proposal)
	if err != nil {
		return nil, err
	}
	fields := strings.Join(updateTagFieldNames(in), ", ")
	return &PreparedWrite{
		Args:                 pinned,
		RequireManualConfirm: count > 0,
		Summary:              fmt.Sprintf("Update tag '%s': %s", name, fields),
		SummaryParams:        map[string]any{"tag": name, "fields": fields},
	}, nil
}

func prepareDeleteTag(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
	in, err := decodeDeleteTagArgs(args)
	if err != nil {
		return nil, err
	}
	tag, err := deps.DB.GetTagByID(ctx, in.TagID, userID)
	if err != nil {
		return nil, err
	}
	if tag == nil {
		return nil, agent.ErrToolForbidden
	}
	if tag.IsSystem {
		return nil, protectedDeleteTag
	}
	impact, err := deps.DB.GetTagDeleteImpact(ctx, userID, in.TagID)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			return nil, agent.ErrToolForbidden
		}
		return nil, err
	}
	zone := "none"
	zoneText := "no zone"
	if impact.HasZone {
		zone = "one"
		zoneText = "one zone"
	}
	pinned, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		Args: pinned,
		Summary: fmt.Sprintf("Delete tag '%s'. Direct activity links (%d) · %s · Route links (%d) · Removal records (%d) · Affected rules (%d).",
			tag.Name, impact.ActivityAssignments, zoneText, impact.RouteLinks, impact.RemovalHistory, impact.AutomationRuleRefs),
		SummaryParams: map[string]any{
			"tag":                tag.Name,
			"direct_assignments": impact.ActivityAssignments,
			"zone":               zone,
			"routes":             impact.RouteLinks,
			"removals":           impact.RemovalHistory,
			"rules":              impact.AutomationRuleRefs,
		},
	}, nil
}

func decodeCreateTagArgs(args json.RawMessage) (createTagArgs, error) {
	var in createTagArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return in, agent.ErrToolArguments
	}
	var err error
	if in.Color, err = normalizeTagColor("color", defaultTagColor(in.Color)); err != nil {
		return in, err
	}
	if in.TextColor, err = normalizeTagColor("text_color", defaultTagTextColor(in.TextColor)); err != nil {
		return in, err
	}
	if (in.Lat == nil) != (in.Lng == nil) {
		return in, agent.ToolInputError("lat and lng must be provided together")
	}
	if err := rules.ValidateGearConditionJSON(in.Conditions, in.ConditionGroups, nil); err != nil {
		return in, err
	}
	return in, nil
}

func decodeUpdateTagArgs(args json.RawMessage) (updateTagArgs, error) {
	var in updateTagArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return in, err
	}
	if !model.IsCanonicalUUID(in.TagID) {
		return in, agent.ToolInputError("tag_id must be a UUID")
	}
	in.TagID = strings.ToLower(in.TagID)
	if in.Fields.Name != nil && strings.TrimSpace(*in.Fields.Name) == "" {
		return in, agent.ErrToolArguments
	}
	var err error
	if in.Fields.Color, err = optionalTagColor("color", in.Fields.Color); err != nil {
		return in, err
	}
	if in.Fields.TextColor, err = optionalTagColor("text_color", in.Fields.TextColor); err != nil {
		return in, err
	}
	if err := rules.ValidateGearConditionJSON(in.Fields.Conditions, in.Fields.ConditionGroups, nil); err != nil {
		return in, err
	}
	if _, _, _, err := updateTagLocation(in); err != nil {
		return in, err
	}
	return in, nil
}

func updateTagLocation(in updateTagArgs) (*float64, *float64, bool, error) {
	hasLat := len(in.Fields.Lat) > 0
	hasLng := len(in.Fields.Lng) > 0
	if !hasLat && !hasLng {
		return nil, nil, false, nil
	}
	if !hasLat || !hasLng {
		return nil, nil, false, agent.ToolInputError("lat and lng must be provided together")
	}
	latNull := bytes.Equal(bytes.TrimSpace(in.Fields.Lat), []byte("null"))
	lngNull := bytes.Equal(bytes.TrimSpace(in.Fields.Lng), []byte("null"))
	if latNull && lngNull {
		return nil, nil, true, nil
	}
	if latNull || lngNull {
		return nil, nil, false, agent.ToolInputError("lat and lng must be both numbers or both null")
	}
	var lat, lng float64
	if err := json.Unmarshal(in.Fields.Lat, &lat); err != nil {
		return nil, nil, false, agent.ToolInputError("lat must be a number")
	}
	if err := json.Unmarshal(in.Fields.Lng, &lng); err != nil {
		return nil, nil, false, agent.ToolInputError("lng must be a number")
	}
	return &lat, &lng, true, nil
}

func updateTagFieldNames(in updateTagArgs) []string {
	var fields []string
	if in.Fields.Name != nil {
		fields = append(fields, "name")
	}
	if in.Fields.Color != nil {
		fields = append(fields, "color")
	}
	if in.Fields.TextColor != nil {
		fields = append(fields, "text_color")
	}
	if in.Fields.Description != nil {
		fields = append(fields, "description")
	}
	if len(in.Fields.Conditions) > 0 {
		fields = append(fields, "conditions")
	}
	if len(in.Fields.ConditionGroups) > 0 {
		fields = append(fields, "condition_groups")
	}
	if in.Fields.ConditionsLogic != nil {
		fields = append(fields, "conditions_logic")
	}
	if len(in.Fields.Lat) > 0 || len(in.Fields.Lng) > 0 {
		fields = append(fields, "location")
	}
	return fields
}

func rawBytes(raw json.RawMessage) []byte {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	return []byte(raw)
}

func rawPointerBytes(raw json.RawMessage) *[]byte {
	if len(raw) == 0 {
		return nil
	}
	b := []byte(raw)
	return &b
}

func defaultTagColor(v string) string {
	if strings.TrimSpace(v) == "" {
		return model.DefaultTagColor
	}
	return strings.TrimSpace(v)
}

func defaultTagTextColor(v string) string {
	if strings.TrimSpace(v) == "" {
		return model.DefaultTagTextColor
	}
	return strings.TrimSpace(v)
}

// normalizeTagColor applies the color check of the tag API (see
// model.NormalizeHexColor) and returns the color in its stored form.
func normalizeTagColor(field, v string) (string, error) {
	color, ok := model.NormalizeHexColor(v)
	if !ok {
		return "", agent.ToolInputError(field + " must be " + model.HexColorRule)
	}
	return color, nil
}

// optionalTagColor is normalizeTagColor for an update field: like the tag
// API, an empty value leaves the stored color unchanged (nil is returned).
func optionalTagColor(field string, v *string) (*string, error) {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, nil
	}
	color, err := normalizeTagColor(field, *v)
	if err != nil {
		return nil, err
	}
	return &color, nil
}

func trimmedStringValue(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}

func tagColorValue(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}
