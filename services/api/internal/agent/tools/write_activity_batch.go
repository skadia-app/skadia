package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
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
		SummaryParams:        []string{"action", "count", "tag"},
		ExecuteWrite:         executeBulkTagActivities,
	}
}

func prepareBulkTagActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	in, err := decodeBulkTagActivitiesArgs(raw)
	if err != nil {
		return nil, err
	}
	normalized, err := normalizeExplicitActivitySelection(in.Selection, maxBulkTagActivityIDs)
	if err != nil {
		return nil, err
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	if deps == nil || deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	tag, err := deps.DB.FindTagByNameForAgent(ctx, userID, in.TagName)
	if err != nil {
		return nil, err
	}
	if tag == nil {
		return nil, fmt.Errorf("TAG_NOT_FOUND")
	}
	selection, err := resolveNormalizedActivitySelectionIDs(ctx, pool, userID, normalized, time.Now().UTC(), maxBulkTagActivityIDs)
	if err != nil {
		return nil, err
	}
	prepared := bulkTagActivitiesArgs{
		TagName:             in.TagName,
		Mode:                in.Mode,
		Selection:           in.Selection,
		Prepared:            true,
		PreparedTagID:       tag.ID,
		PreparedActivityIDs: selection.IDs,
		PreparedCount:       selection.Count,
		PreparedCriteria:    selection.Criteria,
	}
	// Pending actions compare their original arguments exactly, including
	// all_history even when explicit bounds supersede it in the preview.
	if in.Selection.AllHistory {
		prepared.PreparedCriteria = maps.Clone(selection.Criteria)
		prepared.PreparedCriteria["all_history"] = true
	}
	preparedRaw, err := json.Marshal(prepared)
	if err != nil {
		return nil, err
	}
	preview := map[string]any{
		"tag_name": in.TagName,
		"mode":     in.Mode,
		"count":    selection.Count,
		"criteria": selection.Criteria,
		"cap": map[string]any{
			"activity_id_limit": maxBulkTagActivityIDs,
		},
		"truncated": false,
	}
	return &PreparedWrite{
		Summary:       bulkTagSummary(in.Mode, in.TagName, selection.Count).Text,
		SummaryParams: bulkTagSummary(in.Mode, in.TagName, selection.Count).Params,
		Preview:       preview,
		Args:          preparedRaw,
	}, nil
}

func executeBulkTagActivities(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	in, err := decodeBulkTagActivitiesArgs(raw)
	if err != nil {
		return nil, err
	}
	if !in.Prepared {
		return nil, fmt.Errorf("bulk_tag_activities requires prepared activity_ids")
	}
	if len(in.PreparedActivityIDs) == 0 {
		return nil, agent.ToolInputError("selection matched no activities")
	}
	if len(in.PreparedActivityIDs) > maxBulkTagActivityIDs {
		return nil, fmt.Errorf("prepared activity_ids exceed limit %d", maxBulkTagActivityIDs)
	}
	if deps == nil || deps.DB == nil || deps.Tx == nil {
		return nil, fmt.Errorf("database transaction is not configured")
	}
	// Level 1: acquire per-user tag/automation lifecycle lock FIRST before any
	// activity or tag row locks.
	if err := database.LockUserTagAutomationLifecycleTx(ctx, deps.Tx, userID); err != nil {
		return nil, err
	}
	sortedActivityIDs := slices.Clone(in.PreparedActivityIDs)
	slices.Sort(sortedActivityIDs)
	// Level 2: prelock ALL owned activity IDs in deterministic PK order BEFORE
	// the per-activity loop acquires any tag locks, preventing tag -> activity
	// lock inversion on iteration 2+ against concurrent single-activity writers.
	tag, err := deps.Tx.Exec(ctx,
		`SELECT 1 FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR NO KEY UPDATE`,
		userID, sortedActivityIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("lock batch activities: %w", err)
	}
	if tag.RowsAffected() != int64(len(sortedActivityIDs)) {
		return nil, database.ErrActivityNotFound
	}
	affected := make([]string, 0, len(sortedActivityIDs))
	recheck := false
	for _, activityID := range sortedActivityIDs {
		users, err := deps.DB.AssignActivityToTagTx(ctx, deps.Tx, in.PreparedTagID, userID, activityID, in.Mode)
		if err != nil {
			return nil, err
		}
		recheck = recheck || len(users) > 0
		affected = append(affected, activityID)
	}
	var currentTagName string
	if err := deps.Tx.QueryRow(ctx,
		`SELECT name FROM tags WHERE id = $1 AND user_id = $2`,
		in.PreparedTagID, userID,
	).Scan(&currentTagName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, database.ErrNotFound
		}
		return nil, fmt.Errorf("resolve prepared tag: %w", err)
	}
	if recheck {
		// A tag with a modifier name changed a check input and queued a
		// re-check of the totals in the transaction; start the job once it
		// commits.
		db := deps.DB
		if err := appendAfterCommit(deps, func(jobCtx context.Context) {
			db.StartQueuedRecompute(jobCtx, userID)
		}); err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"status":       "ok",
		"tag_id":       in.PreparedTagID,
		"tag_name":     currentTagName,
		"mode":         in.Mode,
		"affected":     len(affected),
		"affected_ids": affected,
	}, nil
}

func summarizeBulkTagActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (WriteSummary, error) {
	in, err := decodeBulkTagActivitiesArgs(raw)
	if err != nil {
		return WriteSummary{}, err
	}
	if in.Prepared {
		return bulkTagSummary(in.Mode, in.TagName, len(in.PreparedActivityIDs)), nil
	}
	prepared, err := prepareBulkTagActivities(ctx, deps, userID, raw)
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
		if in.PreparedTagID == "" {
			return in, fmt.Errorf("prepared_tag_id is required")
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

func bulkTagSummary(mode, tagName string, count int) WriteSummary {
	verb := "add to"
	if mode == "remove" {
		verb = "remove from"
	}
	return WriteSummary{
		Text:   fmt.Sprintf("Tag '%s': %s %d activities", tagName, verb, count),
		Params: map[string]any{"tag": tagName, "action": mode, "count": count},
	}
}
