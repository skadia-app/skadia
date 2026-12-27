package activitysync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SnapshotOptions controls how a committed batch handles concurrent deletions,
// file path maintenance and best efforts for a single activity. Batches of
// several activities always compute best efforts inline.
type SnapshotOptions struct {
	SkipDeleted     bool
	SkipFilePath    bool
	SyncBestEfforts bool
}

// ReconcileSnapshots attempts every activity, even if an earlier one failed.
// Reload through the writer's database even if the supplied reconciler only
// has file callbacks configured.
func (r *Reconciler) ReconcileSnapshots(ctx context.Context, db *database.DB, userID string, ids []string, beforeByID map[string]*model.Activity, opts SnapshotOptions) error {
	opts.SyncBestEfforts = opts.SyncBestEfforts || len(ids) > 1
	var failures []error
	for _, id := range ids {
		before := beforeByID[id]
		if before == nil {
			before = beforeByID[strings.ToLower(id)]
		}
		if err := r.reconcileSnapshot(ctx, db, userID, id, before, opts); err != nil {
			slog.Warn("reconcile activities: failed to synchronize activity", "activity_id", id, "error", err)
			failures = append(failures, fmt.Errorf("reconcile activity %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (r *Reconciler) reconcileSnapshot(ctx context.Context, db *database.DB, userID, id string, before *model.Activity, opts SnapshotOptions) error {
	if before == nil {
		return errors.New("missing before-snapshot")
	}
	if before.UserID != userID {
		return database.ErrNotFound
	}
	after, err := db.GetActivity(ctx, id)
	if err != nil {
		return fmt.Errorf("reload activity after the change: %w", err)
	}
	if after == nil && opts.SkipDeleted {
		slog.Info("reconcile activities: activity deleted after the change", "activity_id", id)
		return nil
	}
	if after == nil || after.UserID != userID {
		return database.ErrNotFound
	}
	_, err = r.ReconcileAfterChange(ctx, before, after, ReconcileOptions{SyncBestEfforts: opts.SyncBestEfforts, SkipFilePath: opts.SkipFilePath})
	return err
}
