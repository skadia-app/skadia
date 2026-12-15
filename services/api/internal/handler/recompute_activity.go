package handler

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
)

func (h *Handler) recomputeTitleOnly(ctx context.Context, activityID, userID string) error {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return err
	}
	if info == nil || info.UserID != userID {
		return pgx.ErrNoRows
	}
	if info.ImportPending {
		return errReprocessPending
	}
	if err := h.refreshRecomputeTitle(ctx, userID, activityID); err != nil {
		return fmt.Errorf("auto title recompute: %w", err)
	}
	return nil
}

func (h *Handler) refreshRecomputeTitle(ctx context.Context, userID, activityID string) error {
	if err := enrichment.RunAutoTitle(ctx, h.DB, userID, activityID); err != nil {
		return err
	}
	h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
	return nil
}
