package handler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// recordFusionMembershipsTx records which recordings the result is made of and
// makes it the primary of the group. The sources stay members of the group. The
// queued checks need to be started after the commit.
func (h *Handler) recordFusionMembershipsTx(ctx context.Context, tx pgx.Tx, input *fusionMergeInput, mergedID string) error {
	req := input.req
	// Protect the sources from the cleanup trigger on membership insert.
	if _, err := tx.Exec(ctx, `SET LOCAL skadia.skip_rgm_cleanup = 'true'`); err != nil {
		slog.Error("fusion-merge: keeping the sources in their group failed", "error", err)
		return fmt.Errorf("keep sources in group: %w", err)
	}

	memberships := deriveFusionMemberships(mergedID, input.userID, req.FieldMap, req.Sources)
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		slog.Error("fusion-merge: insert memberships failed", "error", err)
		return fmt.Errorf("insert memberships: %w", err)
	}

	// Group updates queue their own recheck and must commit with the merge.
	groupID := req.GroupID
	if err := h.DB.AddRecordingGroupMemberFusedTx(ctx, tx, groupID, mergedID, input.inheritedSport); err != nil {
		slog.Error("fusion-merge: add fused member to group (in tx) failed", "group", groupID, "error", err)
		return fmt.Errorf("add fused group member: %w", err)
	}
	if err := h.DB.SetRecordingGroupPrimaryTx(ctx, tx, groupID, mergedID); err != nil {
		slog.Error("fusion-merge: set group primary (in tx) failed", "group", groupID, "error", err)
		return fmt.Errorf("set group primary: %w", err)
	}
	return nil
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
