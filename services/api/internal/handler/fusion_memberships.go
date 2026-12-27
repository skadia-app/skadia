package handler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Ad-hoc merges hide their sources. In group mode the sources remain
// members and the merged recording becomes the primary instead.
func (m *fusionMergeInput) hideFusionSourcesTx(ctx context.Context, tx pgx.Tx, mergedID string) error {
	if m.req.hasGroup() {
		return nil
	}
	sources := make([]string, 0, len(m.req.Sources))
	for _, id := range m.req.Sources {
		if id != mergedID {
			sources = append(sources, id)
		}
	}
	if len(sources) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx,
		`UPDATE activities SET parent_id = $1 WHERE id = ANY($2) AND user_id = $3`,
		mergedID, sources, m.userID,
	)
	return err
}

// recordFusionMembershipsTx reports whether the queued checks need to be started
// after the commit.
func (h *Handler) recordFusionMembershipsTx(ctx context.Context, tx pgx.Tx, input *fusionMergeInput, mergedID string) (startRecompute bool, err error) {
	req := input.req
	if req.hasGroup() {
		// Protect the sources from the cleanup trigger on membership insert.
		if _, err := tx.Exec(ctx, `SET LOCAL skadia.skip_rgm_cleanup = 'true'`); err != nil {
			slog.Error("fusion-merge: set group-mode skip flag failed", "error", err)
			return false, fmt.Errorf("set group-mode flag: %w", err)
		}
	}
	if !req.hasGroup() {
		// Queue peers while the sources still belong to their old groups.
		users, err := database.EnqueueGroupPeersValueRecheckTx(ctx, tx, req.Sources)
		if err != nil {
			slog.Error("fusion-merge: queue re-check of group members failed", "error", err)
			return false, fmt.Errorf("queue group re-check: %w", err)
		}
		startRecompute = len(users) > 0
	}

	memberships := deriveFusionMemberships(mergedID, input.userID, req.FieldMap, req.Sources)
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		slog.Error("fusion-merge: insert memberships failed", "error", err)
		return false, fmt.Errorf("insert memberships: %w", err)
	}
	if !req.hasGroup() {
		return startRecompute, nil
	}

	// Group updates queue their own recheck and must commit with the merge.
	groupID := *req.GroupID
	if err := h.DB.AddRecordingGroupMemberFusedTx(ctx, tx, groupID, mergedID, input.inheritedSport); err != nil {
		slog.Error("fusion-merge: add fused member to group (in tx) failed", "group", groupID, "error", err)
		return false, fmt.Errorf("add fused group member: %w", err)
	}
	if err := h.DB.SetRecordingGroupPrimaryTx(ctx, tx, groupID, mergedID); err != nil {
		slog.Error("fusion-merge: set group primary (in tx) failed", "group", groupID, "error", err)
		return false, fmt.Errorf("set group primary: %w", err)
	}
	return true, nil
}

// Stitched GPS uses every source. Record a sentinel for recordings without
// a selected field so the membership trigger also processes those sources.
func deriveFusionMemberships(mergedID, userID string, fieldMap map[string]string, allSources []string) []database.FusionMembership {
	out := make([]database.FusionMembership, 0, len(fieldMap)+len(allSources))
	add := func(srcID, fieldKey string) {
		out = append(out, database.FusionMembership{
			MergedID: mergedID,
			SourceID: srcID,
			FieldKey: fieldKey,
			UserID:   userID,
		})
	}
	covered := make(map[string]bool, len(allSources))
	for field, source := range fieldMap {
		ids := []string{source}
		if source == "fuse" {
			ids = allSources
		}
		for _, id := range ids {
			add(id, field)
			covered[id] = true
		}
	}
	for _, id := range allSources {
		if !covered[id] {
			add(id, "_")
		}
	}
	return out
}
