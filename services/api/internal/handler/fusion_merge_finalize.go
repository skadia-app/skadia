package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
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
	groupMode        bool
	auditData        []byte
	fitLevel         bool
	originals        []fusionOriginal
	// IDs queued for refresh by the sport choice.
	sportChanged []string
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
		groupMode:        req.hasGroup(),
		auditData:        auditData,
		fitLevel:         req.FitLevel,
	}
}

// applyFusionTxExtras returns warnings in response order and the totals
// to store once the time window and memberships are final. Any error
// requires rolling back the transaction, including all related rows.
func (h *Handler) applyFusionTxExtras(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) ([]fusionWarning, *database.FileTotals, error) {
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

	if err := setFusionTimezoneTx(ctx, tx, p.userID, p.merged.ID); err != nil {
		return nil, nil, err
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

// setFusionTimezoneTx gives the merged activity the time zone where its recording
// starts, or else that of the location set by hand. It belongs to the merge,
// because the day the training load counts for depends on it. Without a usable
// position the zone of the metadata source stays.
func setFusionTimezoneTx(ctx context.Context, tx pgx.Tx, userID, mergedID string) error {
	var data model.ActivityData
	if err := tx.QueryRow(ctx, `
		SELECT a.is_virtual, COALESCE(p.lat, a.location_lat, 0), COALESCE(p.lng, a.location_lng, 0)
		FROM activities a LEFT JOIN LATERAL (
			SELECT s.lat, s.lng FROM activity_streams s
			WHERE s.activity_id = a.id AND s.lat IS NOT NULL AND s.lng IS NOT NULL
			ORDER BY s.time LIMIT 1) p ON true
		WHERE a.id = $1 AND a.user_id = $2`, mergedID, userID).Scan(&data.IsVirtual, &data.StartLat, &data.StartLng); err != nil {
		return fmt.Errorf("first position of the merged activity: %w", err)
	}
	zone, err := enrichment.StartTimezone(ctx, tx, mergedID, &data)
	if err != nil {
		return fmt.Errorf("time zone of the merged activity: %w", err)
	}
	if zone == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET timezone = $3 WHERE id = $1 AND user_id = $2`, mergedID, userID, zone); err != nil {
		return fmt.Errorf("store time zone of the merged activity: %w", err)
	}
	return nil
}

// Carry rejected lifts to the same timestamps on the unified timeline so
// enrichment can suppress them. Segment efforts are rebuilt for the new
// recording.
func copyFusionLiftRejections(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) (*fusionWarning, error) {
	// Two sources can have the same start time but different end times.
	// Count eligible rows to detect conflicts that drop a rejection.
	var sourceCount, inserted int64
	ok, err := optionalFusionStep(ctx, tx, "fusion_merge_lift_soft_reject_copy_nonfatal", func(sp pgx.Tx) error {
		if err := sp.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM activity_lift_candidates alc
			JOIN activities a ON a.id = alc.activity_id
			WHERE alc.activity_id = ANY($1)
			  AND alc.rejected_by_user = true
			  AND a.user_id = $2
		`, p.allSourceIDs, p.userID).Scan(&sourceCount); err != nil {
			return fmt.Errorf("count rejected lifts: %w", err)
		}
		tag, err := sp.Exec(ctx, `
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
		inserted = tag.RowsAffected()
		return err
	}, "merged_id", p.merged.ID)
	if err != nil {
		return nil, fmt.Errorf("copy rejected lifts: %w", err)
	}
	if !ok {
		return &fusionWarning{
			Code:    "lifts_may_return",
			Message: "soft-rejected lift candidates could not be copied — previously rejected lifts may reappear after merge",
		}, nil
	}
	if inserted < sourceCount {
		slog.Warn("fusion-merge: soft-rejected lift candidate copy: ON CONFLICT dropped rows",
			"action", "fusion_merge_lift_soft_reject_copy_conflict_drop",
			"merged_id", p.merged.ID,
			"source_count", sourceCount,
			"inserted", inserted,
			"dropped", sourceCount-inserted)
	}
	return nil, nil
}
