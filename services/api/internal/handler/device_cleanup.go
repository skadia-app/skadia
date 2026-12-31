package handler

import (
	"context"
	"log/slog"
)

// CleanupOrphanDevices is the body of the scheduled job
// maintenance.device_orphan_cleanup: it removes hardware devices that no
// activity uses any more, neither as recorder, sensor nor app. Devices only become
// orphaned when activities are deleted, so a weekly run suffices.
func (h *Handler) CleanupOrphanDevices(ctx context.Context) error {
	deleted, err := h.DB.DeleteOrphanDevices(ctx)
	if err != nil {
		return err
	}
	if deleted > 0 {
		slog.Info("orphan device cleanup", "deleted", deleted)
	}
	return nil
}
