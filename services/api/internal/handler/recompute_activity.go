package handler

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// activityRecompute binds the selected work to one activity and its owner.
// Each worker has its own copy, even when the scope map is shared.
type activityRecompute struct {
	h          *Handler
	activityID string
	userID     string
	scope      recomputeScopeFlags
	bulk       bool
}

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

func (r *activityRecompute) checkOriginal(ctx context.Context, original database.ReprocessOriginal) error {
	current, err := r.h.DB.GetActivityReprocessInfo(ctx, r.activityID)
	if err != nil {
		return fmt.Errorf("recheck original: %w", err)
	}
	if current == nil || current.UserID != r.userID || current.ReprocessOriginal != original {
		return errReprocessChanged
	}
	if current.ImportPending {
		return errReprocessPending
	}
	return nil
}

func (r *activityRecompute) markSourcesReady(ctx context.Context, sources ...string) error {
	return r.h.DB.SetRuleSourcesUnavailable(ctx, r.userID, r.activityID, false, sources...)
}

func (r *activityRecompute) reload(ctx context.Context) (*model.Activity, error) {
	activity, err := r.h.DB.GetActivity(ctx, r.activityID)
	if err != nil {
		return nil, err
	}
	if activity == nil || activity.UserID != r.userID {
		return nil, pgx.ErrNoRows
	}
	return activity, nil
}
