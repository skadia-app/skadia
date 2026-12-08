package handler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// CleanupOrphanDevices is the body of the scheduled job
// maintenance.device_orphan_cleanup: it removes hardware devices that are no
// longer referenced by any activity or activity sensor. Devices only become
// orphaned when activities are deleted, so a weekly run suffices.
func (h *Handler) CleanupOrphanDevices(ctx context.Context) error {
	deleted, err := cleanupOrphanDevices(ctx, h.DB)
	if err != nil {
		return err
	}
	if deleted > 0 {
		slog.Info("orphan device cleanup", "deleted", deleted)
	}
	return nil
}

// cleanupOrphanDevices removes hardware devices that are no longer linked to
// any activity (via recording_device_id) or any activity_sensor (via device_id).
// The devices table uses ON DELETE SET NULL on both FKs, so deletion is safe.
func cleanupOrphanDevices(ctx context.Context, db *database.DB) (int64, error) {
	result, err := db.Pool.Exec(ctx, `
		DELETE FROM devices d
		WHERE NOT EXISTS (
			SELECT 1 FROM activities a WHERE a.recording_device_id = d.id
		)
		AND NOT EXISTS (
			SELECT 1 FROM activity_sensors s WHERE s.device_id = d.id
		)`)
	if err != nil {
		return 0, fmt.Errorf("cleanup orphan devices: %w", err)
	}
	return result.RowsAffected(), nil
}
