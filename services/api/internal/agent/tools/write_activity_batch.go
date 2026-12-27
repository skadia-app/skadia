package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

var bulkTagActivitiesInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "tag_name": {"type": "string", "minLength": 1},
    "mode": {"type": "string", "enum": ["add", "remove"]},
    "selection": {
      "type": "object",
      "properties": {
        "activity_ids": {"type": "array", "items": {"type": "string", "format": "uuid"}, "maxItems": 5000},
        "sport_query": {"type": "string"},
        "sport_type": {"type": "string"},
        "sub_type": {"type": "string"},
        "days": {"type": "integer", "minimum": 1},
        "date_from": {"type": "string", "format": "date"},
        "date_to": {"type": "string", "format": "date"},
        "min_distance_km": {"type": "number", "minimum": 0},
        "max_distance_km": {"type": "number", "minimum": 0},
        "title_search": {"type": "string"},
        "gear_id": {"type": "string", "format": "uuid"},
        "tag_name": {"type": "string"},
        "is_electric": {"type": "boolean"},
        "is_indoor": {"type": "boolean"},
        "is_virtual": {"type": "boolean"},
        "is_commute": {"type": "boolean"},
        "all_history": {"type": "boolean"}
      },
      "additionalProperties": false
    },
    "prepared": {"type": "boolean"},
    "prepared_tag_id": {"type": "string", "format": "uuid"},
    "prepared_activity_ids": {"type": "array", "items": {"type": "string", "format": "uuid"}, "maxItems": 5000},
    "prepared_unchanged": {"type": "integer", "minimum": 0},
    "prepared_count": {"type": "integer", "minimum": 0},
    "prepared_criteria": {"type": "object"}
  },
  "required": ["tag_name", "mode"],
  "additionalProperties": false
}`)

type bulkTagActivitiesArgs struct {
	TagName             string                    `json:"tag_name"`
	Mode                string                    `json:"mode"`
	Selection           activitySelectionCriteria `json:"selection"`
	Prepared            bool                      `json:"prepared,omitempty"`
	PreparedTagID       string                    `json:"prepared_tag_id,omitempty"`
	PreparedActivityIDs []string                  `json:"prepared_activity_ids,omitempty"`
	PreparedUnchanged   int                       `json:"prepared_unchanged,omitempty"`
	PreparedCount       int                       `json:"prepared_count,omitempty"`
	PreparedCriteria    map[string]any            `json:"prepared_criteria,omitempty"`
}

func BulkTagActivitiesTool() *Tool {
	return &Tool{
		Name:                 "bulk_tag_activities",
		Description:          "Add or remove an existing tag on a prepared activity selection after user confirmation.",
		InputSchema:          bulkTagActivitiesInputSchema,
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		PrepareWrite:         prepareBulkTagActivities,
		SummaryForUser:       summarizeBulkTagActivities,
		SummaryParams:        []string{"action", "count", "tag", "affected", "unchanged"},
		ExecuteWrite:         executeBulkTagActivities,
	}
}

func prepareBulkTagActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	var in bulkTagActivitiesArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	in.TagName = strings.TrimSpace(in.TagName)
	return prepareAssignment(ctx, deps, userID, in, false)
}

func prepareAssignment(ctx context.Context, deps *Deps, userID string, in bulkTagActivitiesArgs, single bool) (*PreparedWrite, error) {
	if in.TagName == "" {
		return nil, agent.ToolInputError("tag_name is required")
	}
	if in.Mode != "add" && in.Mode != "remove" {
		return nil, agent.ToolInputError("mode must be add or remove")
	}
	normalized, err := normalizeExplicitActivitySelection(in.Selection, maxBulkTagActivityIDs)
	if err != nil {
		return nil, err
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	var selection *activitySelectionResult
	var tagID string
	var changes []string
	err = withReadonlyPoolUserRepeatableReadTx(ctx, pool, userID, func(tx pgx.Tx) error {
		tag, err := database.FindTagByNameForAgent(ctx, tx, userID, in.TagName)
		if errors.Is(err, database.ErrAmbiguousTagName) {
			return agent.ToolInputError("ambiguous tag name: use the exact spelling")
		}
		if err != nil {
			return err
		}
		if tag == nil {
			if in.Mode == "add" {
				return fmt.Errorf("TAG_NOT_FOUND")
			}
			return agent.ToolInputError("tag not found; check the tag name")
		}
		if tag.IsSystem {
			return agent.ToolInputError("system tags cannot be assigned or removed here")
		}
		tagID = tag.ID
		selection, err = resolveActivitySelectionIDsTx(ctx, tx, userID, normalized, time.Now().UTC(), maxBulkTagActivityIDs)
		if err != nil {
			return err
		}
		changes, err = database.TagAssignmentChanges(ctx, tx, tagID, selection.IDs, in.Mode == "add")
		return err
	})
	if err != nil {
		return nil, err
	}
	in.Selection.ActivityIDs = normalized.ActivityIDs
	in.Selection.GearID = normalized.GearID
	prepared, err := assignmentPreview(in, tagID, selection, len(changes), single)
	if err != nil || !single {
		return prepared, err
	}
	// Only the card names the recording. Arguments and result keep its ID.
	name, err := ownedActivityName(ctx, deps, selection.IDs[0], userID)
	if err != nil {
		return nil, err
	}
	prepared.Summary = fmt.Sprintf("Tags of activity '%s': %s %s", name, in.Mode, in.TagName)
	prepared.SummaryParams["activity"] = name
	return prepared, nil
}

func isTagAssignment(tool string) bool {
	return tool == "tag_activity" || tool == "bulk_tag_activities"
}

// sameFinishedAssignment compares a repeated call with a finished one. The
// number of unchanged recordings is left out, because the assignment itself
// changes it. Older single calls were stored without the ID of the tag.
func sameFinishedAssignment(stored, repeated json.RawMessage) bool {
	var a, b map[string]any
	if json.Unmarshal(stored, &a) != nil || json.Unmarshal(repeated, &b) != nil {
		return false
	}
	delete(a, "prepared_unchanged")
	delete(b, "prepared_unchanged")
	if _, bound := a["prepared_tag_id"]; !bound {
		delete(b, "prepared_tag_id")
	}
	return reflect.DeepEqual(a, b)
}

func assignmentPreview(in bulkTagActivitiesArgs, tagID string, selection *activitySelectionResult, affected int, single bool) (*PreparedWrite, error) {
	unchanged := selection.Count - affected
	params := map[string]any{"action": in.Mode, "tag": in.TagName, "count": selection.Count, "affected": affected, "unchanged": unchanged}
	// The shared confirmation preview labels activity_count as affected.
	preview := map[string]any{
		"tag_name": in.TagName, "mode": in.Mode,
		"count": selection.Count, "activity_count": affected, "unchanged": unchanged,
	}
	var bound any
	if single {
		id := selection.IDs[0]
		preview["activity_id"] = id
		bound = tagActivityArgs{ActivityID: id, TagName: in.TagName, Mode: in.Mode, PreparedTagID: tagID, PreparedUnchanged: unchanged}
	} else {
		// Retain original criteria for exact pending-call comparison, including
		// all_history when explicit bounds supersede it in the preview.
		criteria := selection.Criteria
		if in.Selection.AllHistory {
			criteria = maps.Clone(criteria)
			criteria["all_history"] = true
		}
		bound = bulkTagActivitiesArgs{
			TagName: in.TagName, Mode: in.Mode, Selection: in.Selection,
			Prepared: true, PreparedTagID: tagID, PreparedActivityIDs: selection.IDs,
			PreparedCount: selection.Count, PreparedCriteria: criteria, PreparedUnchanged: unchanged,
		}
		preview["criteria"] = selection.Criteria
		preview["cap"] = map[string]any{"activity_id_limit": maxBulkTagActivityIDs}
		preview["truncated"] = false
	}
	raw, err := json.Marshal(bound)
	if err != nil {
		return nil, err
	}
	prepared := &PreparedWrite{Args: raw, Preview: preview, SummaryParams: params,
		Summary: fmt.Sprintf("Tag '%s' (%s). Selected %d, planned changes %d, unchanged %d.", in.TagName, in.Mode, selection.Count, affected, unchanged)}
	if affected == 0 {
		prepared.ImmediateResult = assignmentResult(tagID, selection.IDs, []string{}, in.Mode, single)
	}
	return prepared, nil
}

func executeBulkTagActivities(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	in, err := decodeBulkTagActivitiesArgs(raw)
	if err != nil {
		return nil, err
	}
	if !in.Prepared {
		return nil, agent.ToolInputError("bulk_tag_activities requires prepared activity_ids")
	}
	return executeAssignment(ctx, deps, userID, in.PreparedTagID, in.PreparedActivityIDs, in.Mode, false)
}

func executeAssignment(ctx context.Context, deps *WriteExecutionDeps, userID, tagID string, ids []string, mode string, single bool) (any, error) {
	_, tagID, ok := parseStrictUUID(tagID)
	if !ok {
		return nil, agent.ToolInputError("request a new assignment with a valid tag ID")
	}
	ids, err := normalizeStrictActivityIDs(ids, maxBulkTagActivityIDs)
	if err != nil {
		return nil, err
	}
	if deps == nil || deps.DB == nil || deps.Tx == nil {
		return nil, fmt.Errorf("database transaction is not configured")
	}
	changed, users, err := deps.DB.AssignAgentTagTx(ctx, deps.Tx, tagID, userID, ids, mode)
	if err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		if err := afterTagAssignment(deps, userID, tagID, mode, changed, users); err != nil {
			return nil, err
		}
	}
	return assignmentResult(tagID, ids, changed, mode, single), nil
}

func afterTagAssignment(deps *WriteExecutionDeps, userID, tagID, mode string, changed, users []string) error {
	if len(users) > 0 {
		db := deps.DB
		if err := appendAfterCommit(deps, func(ctx context.Context) { db.StartQueuedRecompute(ctx, users...) }); err != nil {
			return err
		}
	}
	sync := deps.ActivitySync
	if sync == nil {
		return nil
	}
	if mode == "add" && sync.BackfillAssignedTag != nil {
		if err := appendAfterCommit(deps, func(context.Context) { sync.BackfillAssignedTag(userID, tagID, changed) }); err != nil {
			return err
		}
	}
	if sync.RefreshFilePath == nil {
		return nil
	}
	return appendAfterCommit(deps, func(ctx context.Context) {
		for _, id := range changed {
			if err := sync.RefreshFilePath(ctx, userID, id); err != nil {
				slog.Warn("tag assignment: refresh file path failed", "activity_id", id, "reason", importdiag.LogReason(err))
			}
		}
	})
}

func assignmentResult(tagID string, ids, changed []string, mode string, single bool) map[string]any {
	result := map[string]any{"status": "ok", "tag_id": tagID, "mode": mode, "affected": len(changed), "affected_ids": changed, "unchanged": len(ids) - len(changed)}
	if len(changed) == 0 {
		result["status"] = "recording_already_set"
		result["affected_ids"] = []string{}
		if mode == "add" {
			result["message"] = "The tag is already directly assigned to each selected recording."
		} else {
			result["message"] = "None of the selected recordings has this tag directly assigned."
		}
		if single {
			if mode == "add" {
				result["message"] = "The tag is already directly assigned to this recording."
			} else {
				result["message"] = "The tag was not directly assigned to this recording."
			}
		}
	}
	if single {
		result["activity_id"] = ids[0]
		if len(changed) > 0 {
			result["affected_id"] = ids[0]
		}
	}
	return result
}

func summarizeBulkTagActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (WriteSummary, error) {
	return assignmentSummary(prepareBulkTagActivities(ctx, deps, userID, raw))
}

func assignmentSummary(prepared *PreparedWrite, err error) (WriteSummary, error) {
	if err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{Text: prepared.Summary, Params: prepared.SummaryParams}, nil
}

func decodeBulkTagActivitiesArgs(raw json.RawMessage) (bulkTagActivitiesArgs, error) {
	var in bulkTagActivitiesArgs
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, err
	}
	in.TagName = strings.TrimSpace(in.TagName)
	in.Mode = strings.TrimSpace(in.Mode)
	in.PreparedTagID = strings.TrimSpace(in.PreparedTagID)
	if in.TagName == "" {
		return in, agent.ToolInputError("tag_name is required")
	}
	switch in.Mode {
	case "add", "remove":
	default:
		return in, agent.ToolInputError("mode must be add or remove")
	}
	if in.Prepared {
		normalizedIDs, err := normalizePreparedActivityIDs(in.PreparedActivityIDs)
		if err != nil {
			return in, err
		}
		in.PreparedActivityIDs = normalizedIDs
		if _, _, ok := parseStrictUUID(in.PreparedTagID); !ok {
			return in, agent.ToolInputError("prepared_tag_id must be a UUID")
		}
	}
	return in, nil
}

func normalizePreparedActivityIDs(activityIDs []string) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	return normalizeStrictActivityIDs(activityIDs, maxBulkTagActivityIDs)
}
