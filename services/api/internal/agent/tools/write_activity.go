package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var updateActivityMetadataInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_id": {"type": "string", "minLength": 1},
    "fields": {
      "type": "object",
      "properties": {
        "title": {"type": "string"},
        "description": {"type": "string"},
        "sport_type": {"type": "string"},
        "sub_type": {"type": "string"}
      },
      "additionalProperties": false,
      "minProperties": 1
    }
  },
  "required": ["activity_id", "fields"],
  "additionalProperties": false
}`)

var renameActivityInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_id": {"type": "string", "minLength": 1},
    "title": {"type": "string", "minLength": 1}
  },
  "required": ["activity_id", "title"],
  "additionalProperties": false
}`)

var tagActivityInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "activity_id": {"type": "string", "minLength": 1},
    "tag_name": {"type": "string", "minLength": 1},
    "mode": {"type": "string", "enum": ["add", "remove"]},
    "prepared_tag_id": {"type": "string", "format": "uuid"},
    "prepared_unchanged": {"type": "integer", "minimum": 0, "maximum": 1}
  },
  "required": ["activity_id", "tag_name", "mode"],
  "additionalProperties": false
}`)

func WriteActivityTools() []*Tool {
	return []*Tool{
		UpdateActivityMetadataTool(),
		RenameActivityTool(),
		TagActivityTool(),
		BulkTagActivitiesTool(),
	}
}

func UpdateActivityMetadataTool() *Tool {
	return &Tool{
		Name:                 "update_activity_metadata",
		Group:                GroupActivities,
		Rights:               rightsIn(agent.ScopeActivities),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Update safe metadata fields on an owned activity after user confirmation.",
		ExternalDescription:  "Change the title, description or sport of one of the user's activities. The change takes effect at once and fields that are not named stay as they are.",
		InputSchema:          updateActivityMetadataInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeUpdateActivityMetadata,
		SummaryParams:        []string{"activity", "fields"},
		ExecuteWrite:         executeUpdateActivityMetadata,
	}
}

func RenameActivityTool() *Tool {
	return &Tool{
		Name:                 "rename_activity",
		Group:                GroupActivities,
		Rights:               rightsIn(agent.ScopeActivities),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Description:          "Rename an owned activity after user confirmation.",
		ExternalDescription:  "Rename one of the user's activities. The change takes effect at once.",
		InputSchema:          renameActivityInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeRenameActivity,
		SummaryParams:        []string{"activity", "title"},
		ExecuteWrite:         executeRenameActivity,
	}
}

func TagActivityTool() *Tool {
	return &Tool{
		Name:                 "tag_activity",
		Group:                GroupAutomationTags,
		Rights:               rightsIn(agent.ScopeActivities),
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Input:                explained,
		Description:          "Add or remove an existing tag on an owned activity after user confirmation.",
		ExternalDescription:  "Add an existing tag to one of the user's activities or remove it. The change takes effect at once. Automation rules do not set a removed tag again.",
		InputSchema:          tagActivityInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, ReadAreas: []agent.ReadScope{agent.ScopeTags}, ServerFields: []string{"prepared_tag_id", "prepared_unchanged"}},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		PrepareWrite:         prepareTagActivity,
		SummaryForUser:       summarizeTagActivity,
		SummaryParams:        []string{"action", "activity", "tag", "count", "affected", "unchanged"},
		ExecuteWrite:         executeTagActivity,
	}
}

type updateActivityMetadataArgs struct {
	ActivityID string `json:"activity_id"`
	Fields     struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
		SportType   *string `json:"sport_type"`
		SubType     *string `json:"sub_type"`
	} `json:"fields"`
}

type renameActivityArgs struct {
	ActivityID string `json:"activity_id"`
	Title      string `json:"title"`
}

type tagActivityArgs struct {
	PreparedTagID     string `json:"prepared_tag_id,omitempty"`
	PreparedUnchanged int    `json:"prepared_unchanged,omitempty"`
	ActivityID        string `json:"activity_id"`
	TagName           string `json:"tag_name"`
	Mode              string `json:"mode"`
}

// A metadata update may omit the title. Neither write can clear it.
func cleanActivityTitle(title *string) error {
	if title == nil {
		return nil
	}
	*title = singleLineName(*title)
	if *title == "" {
		return agent.ToolInputError("title must not be empty")
	}
	return nil
}

func executeUpdateActivityMetadata(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("update_activity_metadata", InputHelp{}, updateActivityMetadataInputSchema, args); err != nil {
		return nil, err
	}
	var in updateActivityMetadataArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	return writeActivityMetadata(ctx, deps, userID, in.ActivityID, &model.ActivityUpdate{
		Title:       in.Fields.Title,
		Description: in.Fields.Description,
		SportType:   trimPtr(in.Fields.SportType),
		SubType:     trimPtr(in.Fields.SubType),
	})
}

func executeRenameActivity(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if err := validateArgs("rename_activity", InputHelp{}, renameActivityInputSchema, args); err != nil {
		return nil, err
	}
	var in renameActivityArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	return writeActivityMetadata(ctx, deps, userID, in.ActivityID, &model.ActivityUpdate{Title: &in.Title})
}

func writeActivityMetadata(ctx context.Context, deps *WriteExecutionDeps, userID, activityID string, update *model.ActivityUpdate) (any, error) {
	if err := cleanActivityTitle(update.Title); err != nil {
		return nil, err
	}
	if err := requireOwnedActivity(ctx, deps, activityID, userID); err != nil {
		return nil, err
	}
	activity, err := deps.DB.UpdateActivityMetadataTx(ctx, deps.Tx, activityID, userID, update)
	if err != nil {
		return nil, err
	}
	if update.SportType != nil || update.SubType != nil {
		// A changed sport tuple queued a re-check of the totals in the
		// transaction; start the job once it commits.
		db := deps.DB
		if err := appendAfterCommit(deps, func(jobCtx context.Context) {
			db.StartQueuedRecompute(jobCtx, userID)
		}); err != nil {
			return nil, err
		}
	}
	return map[string]any{"affected_id": activity.ID, "activity_id": activity.ID, "status": "ok"}, nil
}

func executeTagActivity(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	var in tagActivityArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	return executeAssignment(ctx, deps, userID, in.PreparedTagID, []string{in.ActivityID}, in.Mode, true)
}

func summarizeUpdateActivityMetadata(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in updateActivityMetadataArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	if err := cleanActivityTitle(in.Fields.Title); err != nil {
		return WriteSummary{}, err
	}
	params := map[string]any{}
	name, err := ownedActivityName(ctx, deps, in.ActivityID, userID, params)
	if err != nil {
		return WriteSummary{}, err
	}
	fields := strings.Join(activityFieldNames(in), ", ")
	params["fields"] = fields
	return WriteSummary{
		Text:   fmt.Sprintf("Update activity '%s': %s", name, fields),
		Params: params,
	}, nil
}

func summarizeRenameActivity(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (WriteSummary, error) {
	var in renameActivityArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return WriteSummary{}, err
	}
	if err := cleanActivityTitle(&in.Title); err != nil {
		return WriteSummary{}, err
	}
	params := map[string]any{}
	name, err := ownedActivityName(ctx, deps, in.ActivityID, userID, params)
	if err != nil {
		return WriteSummary{}, err
	}
	params["title"] = in.Title
	return WriteSummary{
		Text:   fmt.Sprintf("Rename activity '%s' to '%s'", name, in.Title),
		Params: params,
	}, nil
}

func summarizeTagActivity(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (WriteSummary, error) {
	return assignmentSummary(prepareTagActivity(ctx, deps, userID, raw))
}

func activityFieldNames(in updateActivityMetadataArgs) []string {
	var fields []string
	if in.Fields.Title != nil {
		fields = append(fields, "title")
	}
	if in.Fields.Description != nil {
		fields = append(fields, "description")
	}
	if in.Fields.SportType != nil {
		fields = append(fields, "sport_type")
	}
	if in.Fields.SubType != nil {
		fields = append(fields, "sub_type")
	}
	return fields
}
