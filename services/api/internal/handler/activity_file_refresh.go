package handler

import (
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func (h *Handler) activitySync() *activitysync.Reconciler {
	if h == nil {
		return nil
	}
	if h.ActivitySync != nil {
		return h.ActivitySync
	}
	return h.NewActivityReconciler()
}

// NewActivityReconciler shares the handler dependencies with other activity writers.
func (h *Handler) NewActivityReconciler() *activitysync.Reconciler {
	return &activitysync.Reconciler{
		BackfillAssignedTag: func(ctx context.Context, userID, tagID string, ids []string) {
			h.backfillTagForAccount(ctx, userID, tagID, ids, false, nil)
		},
		DB:          h.DB,
		ShadowFS:    h.ShadowFS,
		BestEfforts: h.BestEfforts,
		RefreshFilePath: func(ctx context.Context, userID, activityID string) error {
			return h.refreshActivityFilePath(ctx, userID, activityID, "")
		},
	}
}

func activityUpdateAffectsFileSchema(update *model.ActivityUpdate) bool {
	if update == nil {
		return false
	}
	if activityUpdateIsEmpty(update) {
		return true
	}
	return update.Title != nil ||
		(update.ClearTitle != nil && *update.ClearTitle) ||
		update.SportType != nil ||
		update.SubType != nil ||
		update.IsElectric != nil ||
		update.IsIndoor != nil ||
		update.IsVirtual != nil ||
		update.Tags != nil
}

func activityUpdateIsEmpty(update *model.ActivityUpdate) bool {
	return update.Title == nil &&
		update.ClearTitle == nil &&
		update.Description == nil &&
		update.ClearDescription == nil &&
		update.SportType == nil &&
		update.SubType == nil &&
		update.IsElectric == nil &&
		update.IsIndoor == nil &&
		update.IsVirtual == nil &&
		update.Tags == nil &&
		update.Visibility == nil &&
		update.HideMap == nil &&
		update.DataVisibility == nil &&
		update.GearID == nil &&
		update.LocationLat == nil &&
		update.LocationLng == nil &&
		update.ExcludeLiftSubtraction == nil &&
		update.WorkoutFeel == nil &&
		update.ClearWorkoutFeel == nil &&
		update.WorkoutRpe == nil &&
		update.ClearWorkoutRpe == nil &&
		update.Counting == nil
}

func (h *Handler) refreshActivityFilePath(ctx context.Context, userID, activityID, fileID string) error {
	if h == nil || h.DB == nil || h.DB.Pool == nil || h.Config == nil {
		return nil
	}
	if h.Config.LibraryBasePath == "" {
		return nil
	}
	refreshed, err := shadowfs.RefreshActivityFilePath(ctx, shadowfs.ActivityFileRefreshRequest{
		Pool:       h.DB.Pool,
		Settings:   h.Settings,
		BasePath:   h.Config.LibraryBasePath,
		UserID:     userID,
		ActivityID: activityID,
		FileID:     fileID,
	})
	if err != nil {
		return err
	}
	if refreshed {
		slog.Info("activity file path refreshed", "activity_id", activityID, "file_id", fileID)
	}
	return nil
}

func (h *Handler) refreshActivityFilePathBestEffort(ctx context.Context, userID, activityID, fileID string) {
	if err := h.refreshActivityFilePath(ctx, userID, activityID, fileID); err != nil {
		slog.Warn("activity file path refresh failed", "activity_id", activityID, "file_id", fileID, "error", err)
	}
}
