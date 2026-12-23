package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Grouped recordings may have either a shared original or independent
// originals per leg. Keep each file's physical windows with its identity.
type fusionOriginal struct {
	source  *model.Activity
	windows []activitytime.Window
}

// fusionFinalizeParams carries the selected sources through finalization
// and the post-commit refresh. The group snapshot is taken immediately
// before inserting memberships.
type fusionFinalizeParams struct {
	userID           string
	merged           *model.Activity
	allSourceIDs     []string
	activities       map[string]*model.Activity
	fieldMap         map[string]string
	metadataSourceID string
	titleSource      *string
	tagsSource       *string
	gearSource       *string
	tagsMerge        bool
	auditData        []byte
	fitLevel         bool
	originals        []fusionOriginal
	groupFlagsBefore database.RecordingGroupFlagSnapshot
	// Group members that got the chosen sport, as they were before.
	sportChanged map[string]*model.Activity
}

func (m *fusionMergeInput) finalizeParams(merged *model.Activity) fusionFinalizeParams {
	req := m.req
	auditData, _ := json.Marshal(map[string]any{
		"type":      "fusion_merge",
		"sources":   req.Sources,
		"field_map": req.FieldMap,
		"group_id":  req.GroupID,
		"sport":     req.Sport,
	})
	// Overrides only apply to columns createMergedActivity already copied from
	// the metadata source (title and the cached tags array). Gear lives in
	// activity_gear_assignments and is copied by applyFusionGear.
	override := func(id *string) *string {
		if id != nil && *id == m.metadataSource.ID {
			return nil
		}
		return id
	}
	return fusionFinalizeParams{
		userID:           m.userID,
		merged:           merged,
		allSourceIDs:     req.Sources,
		activities:       m.activities,
		fieldMap:         req.FieldMap,
		metadataSourceID: m.metadataSource.ID,
		titleSource:      override(req.TitleSource),
		tagsSource:       override(req.TagsSource),
		gearSource:       req.GearSource,
		tagsMerge:        req.TagsMerge,
		auditData:        auditData,
		fitLevel:         req.FitLevel,
	}
}

// applyFusionTxExtras returns warnings in response order and the totals
// to store once the time window and memberships are final. Any error
// requires rolling back the transaction, including all related rows.
func (h *Handler) applyFusionTxExtras(ctx context.Context, tx database.Querier, p fusionFinalizeParams) ([]fusionWarning, *database.FileTotals, error) {
	warnings, err := h.applyFusionSelections(ctx, tx, p)
	if err != nil {
		return nil, nil, err
	}
	totals, warning, err := h.computeFusionTotals(ctx, tx, p)
	if err != nil {
		return nil, nil, err
	}
	if warning != nil {
		warnings = append(warnings, *warning)
	}

	if err := copyRelatedTablesUnion(ctx, tx, p.merged.ID, p.allSourceIDs, p.metadataSourceID, p.userID); err != nil {
		return nil, nil, fmt.Errorf("related-tables union-copy: %w", err)
	}

	warning, err = copyFusionLiftRejections(ctx, tx, p)
	if err != nil {
		return nil, nil, err
	}
	if warning != nil {
		warnings = append(warnings, *warning)
	}

	// The audit entry is also the source of the post-commit sidecar.
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		 VALUES ($1, $2, 'fusion_merge', $3)`,
		p.merged.ID, p.userID, p.auditData,
	); err != nil {
		return nil, nil, fmt.Errorf("audit record insert: %w", err)
	}

	return warnings, totals, nil
}

// Carry rejected lifts to the same timestamps on the unified timeline so
// enrichment can suppress them. Segment efforts are rebuilt for the new
// recording. Isolate the insert with a savepoint so a failed copy can
// still be followed by the required audit entry.
func copyFusionLiftRejections(ctx context.Context, tx database.Querier, p fusionFinalizeParams) (*fusionWarning, error) {
	warning := &fusionWarning{
		Code:    "lifts_may_return",
		Message: "soft-rejected lift candidates could not be copied — previously rejected lifts may reappear after merge",
	}

	// Two sources can have the same start time but different end times.
	// Count eligible rows to detect conflicts that drop a rejection.
	var sourceCount int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM activity_lift_candidates alc
		JOIN activities a ON a.id = alc.activity_id
		WHERE alc.activity_id = ANY($1)
		  AND alc.rejected_by_user = true
		  AND a.user_id = $2
	`, p.allSourceIDs, p.userID).Scan(&sourceCount); err != nil {
		slog.Warn("fusion-merge: could not count source soft-rejected lift candidates",
			"action", "fusion_merge_lift_soft_reject_count_nonfatal",
			"merged_id", p.merged.ID, "error", err)
		// Non-fatal — proceed without the count check.
		sourceCount = -1
	}

	if _, err := tx.Exec(ctx, "SAVEPOINT lift_reject_copy"); err != nil {
		slog.Warn("fusion-merge: SAVEPOINT lift_reject_copy failed, skipping soft-rejected candidate copy",
			"action", "fusion_merge_lift_soft_reject_savepoint_failed",
			"merged_id", p.merged.ID, "error", err)
		return warning, nil
	}
	tag, insertErr := tx.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m,
			 distance_m, confidence, confirmed, source, rejected_by_user, segment_effort_id)
		SELECT
			$1,
			alc.started_at,
			alc.ended_at,
			alc.duration_s,
			alc.ascent_m,
			alc.descent_m,
			alc.distance_m,
			alc.confidence,
			false,
			alc.source,
			true,
			NULL
		FROM activity_lift_candidates alc
		JOIN activities a ON a.id = alc.activity_id
		WHERE alc.activity_id = ANY($2)
		  AND alc.rejected_by_user = true
		  AND a.user_id = $3
		ON CONFLICT (activity_id, started_at) DO NOTHING
	`, p.merged.ID, p.allSourceIDs, p.userID)
	if insertErr != nil {
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT lift_reject_copy"); err != nil {
			return nil, fmt.Errorf("ROLLBACK TO SAVEPOINT lift_reject_copy after copy failure: %w (original: %v)", err, insertErr)
		}
		slog.Warn("fusion-merge: copy source soft-rejected lift candidates failed, rolled back to savepoint",
			"action", "fusion_merge_lift_soft_reject_copy_nonfatal",
			"merged_id", p.merged.ID, "error", insertErr)
		return warning, nil
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT lift_reject_copy"); err != nil {
		slog.Warn("fusion-merge: RELEASE SAVEPOINT lift_reject_copy failed",
			"action", "fusion_merge_lift_soft_reject_release_nonfatal",
			"merged_id", p.merged.ID, "error", err)
	}
	if inserted := tag.RowsAffected(); sourceCount >= 0 && inserted < sourceCount {
		slog.Warn("fusion-merge: soft-rejected lift candidate copy: ON CONFLICT dropped rows",
			"action", "fusion_merge_lift_soft_reject_copy_conflict_drop",
			"merged_id", p.merged.ID,
			"source_count", sourceCount,
			"inserted", inserted,
			"dropped", sourceCount-inserted)
	}
	return nil, nil
}
