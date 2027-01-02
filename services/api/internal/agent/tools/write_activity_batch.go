package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

var bulkTagActivitiesInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "selection_ref": {"type": "string"},
    "tag_name": {"type": "string", "minLength": 1},
    "mode": {"type": "string", "enum": ["add", "remove"]}
  },
  "required": ["selection_ref", "tag_name", "mode"],
  "additionalProperties": false
}`)

const boundActivityIDsSchema = `{"type": "array", "items": {"type": "string", "format": "uuid"}, "minItems": 1, "maxItems": 5000, "uniqueItems": true}`

var preparedBulkTagSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "tag_id": {"type": "string", "format": "uuid"},
    "tag_name": {"type": "string", "minLength": 1},
    "mode": {"type": "string", "enum": ["add", "remove"]},
    "activity_ids": ` + boundActivityIDsSchema + `
  },
  "required": ["tag_id", "tag_name", "mode", "activity_ids"],
  "additionalProperties": false
}`)

type bulkTagActivitiesArgs struct {
	SelectionRef string `json:"selection_ref"`
	TagName      string `json:"tag_name"`
	Mode         string `json:"mode"`
}

type preparedBulkTag struct {
	TagID       string   `json:"tag_id"`
	TagName     string   `json:"tag_name"`
	Mode        string   `json:"mode"`
	ActivityIDs []string `json:"activity_ids"`
}

func BulkTagActivitiesTool() *Tool {
	return &Tool{
		Name:        "bulk_tag_activities",
		Group:       GroupAutomationTags,
		Rights:      rightsIn(agent.ScopeActivities),
		ForeignText: ForeignTextNone,
		Impact:      Impact{Objects: ObjectsDynamic, CountObjects: countBoundActivities},
		// Acts on a previewed selection.
		Requires:             []string{"preview_activity_selection"},
		Input:                explained,
		Description:          "Add or remove a tag on a previewed selection.",
		InputSchema:          bulkTagActivitiesInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Unavailable: "requires a short-lived chat reference"},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeBulkTagActivities,
		SummaryParams:        []string{"action", "count", "tag", "affected", "unchanged"},
		ExecuteWrite:         executeBulkTagActivities,
		Bound: &BoundWrite{
			Request: bulkTagRequest, Prepare: prepareBulkTagActivities, PreparedSchema: preparedBulkTagSchema,
			Earlier: &earlierInput{Schema: earlierBulkTagSchema, Request: earlierBulkTagRequest},
		},
	}
}

func bulkTagRequest(raw json.RawMessage) (json.RawMessage, error) {
	in, err := decodeBulkTagActivitiesArgs(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(in)
}

func decodeBulkTagActivitiesArgs(raw json.RawMessage) (bulkTagActivitiesArgs, error) {
	var in bulkTagActivitiesArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, err
	}
	in.TagName = strings.TrimSpace(in.TagName)
	if in.TagName == "" {
		return in, agent.ToolInputError("tag_name is required")
	}
	return in, nil
}

func prepareBulkTagActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage, selection *selectionReference) (*PreparedWrite, error) {
	in, err := decodeBulkTagActivitiesArgs(raw)
	if err != nil {
		return nil, err
	}
	plan, err := planAssignment(ctx, deps, userID, in.TagName, in.Mode, selection.read)
	if err != nil {
		return nil, err
	}
	params := plan.summaryParams()
	args, err := json.Marshal(preparedBulkTag{TagID: plan.tagID, TagName: in.TagName, Mode: in.Mode, ActivityIDs: plan.ids})
	if err != nil {
		return nil, err
	}
	prepared := &PreparedWrite{
		Args: args, SummaryParams: params, Summary: plan.summary(),
		Preview: selection.describe(map[string]any{
			"tag_name": in.TagName, "mode": in.Mode, "count": len(plan.ids), "activity_count": plan.affected, "unchanged": params["unchanged"],
		}, plan.ids),
	}
	if plan.affected == 0 {
		prepared.ImmediateResult = assignmentResult(plan.tagID, plan.ids, []string{}, in.Mode, false)
	}
	return prepared, nil
}

// assignmentPlan is a tag change resolved in one snapshot.
type assignmentPlan struct {
	tagID, tagName, mode string
	ids                  []string
	affected             int
}

type readActivityIDs func(ctx context.Context, tx pgx.Tx, userID string, cal database.OutingCalendar) ([]string, error)

// errTagNotFound says that the tag of an assignment does not exist yet. The
// chat then asks whether to create it.
const errTagNotFound = agent.ToolInputError("the tag does not exist yet")

func planAssignment(ctx context.Context, deps *Deps, userID, tagName, mode string, read readActivityIDs) (assignmentPlan, error) {
	plan := assignmentPlan{tagName: tagName, mode: mode}
	if tagName == "" {
		return plan, agent.ToolInputError("tag_name is required")
	}
	if mode != "add" && mode != "remove" {
		return plan, agent.ToolInputError("mode must be add or remove")
	}
	err := withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		tag, err := database.FindTagByNameForAgent(ctx, tx, userID, tagName)
		if errors.Is(err, database.ErrAmbiguousTagName) {
			return agent.ToolInputError("ambiguous tag name: use the exact spelling")
		}
		if err != nil {
			return err
		}
		if tag == nil {
			if mode == "add" {
				return errTagNotFound
			}
			return agent.ToolInputError("tag not found; check the tag name")
		}
		if tag.IsSystem {
			return agent.ToolInputError("system tags cannot be assigned or removed here")
		}
		plan.tagID = tag.ID
		if plan.ids, err = read(ctx, tx, userID, cal); err != nil {
			return err
		}
		changes, err := database.TagAssignmentChanges(ctx, tx, plan.tagID, plan.ids, mode == "add")
		plan.affected = len(changes)
		return err
	})
	return plan, err
}

func (p assignmentPlan) summaryParams() map[string]any {
	return map[string]any{"action": p.mode, "tag": p.tagName, "count": len(p.ids), "affected": p.affected, "unchanged": len(p.ids) - p.affected}
}

func (p assignmentPlan) summary() string {
	return fmt.Sprintf("Tag '%s' (%s). Selected %d, planned changes %d, unchanged %d.", p.tagName, p.mode, len(p.ids), p.affected, len(p.ids)-p.affected)
}

func prepareTagActivity(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	var in tagActivityArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	in.TagName = strings.TrimSpace(in.TagName)
	selection, err := prepareActivitySelection(activitySelectionCriteria{ActivityIDs: []string{in.ActivityID}}, nil)
	if err != nil {
		return nil, err
	}
	plan, err := planAssignment(ctx, deps, userID, in.TagName, in.Mode, func(ctx context.Context, tx pgx.Tx, userID string, cal database.OutingCalendar) ([]string, error) {
		found, err := selection.read(ctx, tx, userID, cal)
		return found.IDs, err
	})
	if err != nil {
		return nil, err
	}
	id, params := plan.ids[0], plan.summaryParams()
	args, err := json.Marshal(tagActivityArgs{ActivityID: id, TagName: in.TagName, Mode: in.Mode, PreparedTagID: plan.tagID, PreparedUnchanged: 1 - plan.affected})
	if err != nil {
		return nil, err
	}
	prepared := &PreparedWrite{
		Args: args, SummaryParams: params,
		// The shared confirmation preview labels activity_count as affected.
		Preview: map[string]any{
			"tag_name": in.TagName, "mode": in.Mode, "activity_id": id,
			"count": len(plan.ids), "activity_count": plan.affected, "unchanged": params["unchanged"],
		},
	}
	if plan.affected == 0 {
		prepared.ImmediateResult = assignmentResult(plan.tagID, plan.ids, []string{}, in.Mode, true)
	}
	// Only the card names the recording. Arguments and result keep its ID.
	name, err := ownedActivityName(ctx, deps, id, userID, params)
	if err != nil {
		return nil, err
	}
	prepared.Summary = fmt.Sprintf("Tags of activity '%s': %s %s", name, in.Mode, in.TagName)
	return prepared, nil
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

func executeBulkTagActivities(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	var in preparedBulkTag
	if err := decodePrepared("bulk_tag_activities", preparedBulkTagSchema, raw, &in); err != nil {
		return nil, err
	}
	return executeAssignment(ctx, deps, userID, in.TagID, in.ActivityIDs, in.Mode, false)
}

// decodePrepared reads arguments that only the preparation may have made.
func decodePrepared(tool string, schema, raw json.RawMessage, into any) error {
	if err := validateArgs(tool, explained, schema, raw); err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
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
	if err := startTagRechecksAfterCommit(deps, users); err != nil {
		return err
	}
	sync := deps.ActivitySync
	if sync == nil {
		return nil
	}
	if mode == "add" && sync.BackfillAssignedTag != nil {
		assigned := slices.Clone(changed)
		if err := appendAfterCommit(deps, func(work context.Context) { sync.BackfillAssignedTag(work, userID, tagID, assigned) }); err != nil {
			return err
		}
	}
	if sync.RefreshFilePath == nil {
		return nil
	}
	paths := slices.Clone(changed)
	return appendAfterCommit(deps, func(ctx context.Context) {
		for _, id := range paths {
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

func summarizeBulkTagActivities(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	var in preparedBulkTag
	if err := decodePrepared("bulk_tag_activities", preparedBulkTagSchema, raw, &in); err != nil {
		return WriteSummary{}, err
	}
	plan := assignmentPlan{tagName: in.TagName, mode: in.Mode, ids: in.ActivityIDs, affected: len(in.ActivityIDs)}
	return WriteSummary{Text: plan.summary(), Params: plan.summaryParams()}, nil
}

func assignmentSummary(prepared *PreparedWrite, err error) (WriteSummary, error) {
	if err != nil {
		return WriteSummary{}, err
	}
	return WriteSummary{Text: prepared.Summary, Params: prepared.SummaryParams}, nil
}
