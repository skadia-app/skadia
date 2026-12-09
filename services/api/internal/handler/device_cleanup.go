package handler

import (
	"context"
	"log/slog"
	"time"
)

// StartDeviceOrphanCleanupScheduler launches a background goroutine that runs
// a one-time cleanup of devices that are no longer referenced by any activity
// or activity sensor. The cleanup runs once, 1 hour after startup.
// Devices only become orphaned when activities are deleted, which is rare, so
// a periodic ticker is not needed.
// Call once from main after the handler is initialised.
func (h *Handler) StartDeviceOrphanCleanupScheduler(ctx context.Context) {
	go func() {
		// Wait 1 hour after startup before running so the server is fully
		// warmed up and the initial burst of requests has settled.
		select {
		case <-ctx.Done():
			return
		case <-time.After(1 * time.Hour):
		}
		h.runDeviceOrphanCleanup(ctx)
	}()
}

func (h *Handler) runDeviceOrphanCleanup(ctx context.Context) {
	deleted, err := h.DB.DeleteOrphanDevices(ctx)
	if err != nil {
		slog.Error("device_orphan_cleanup: failed", "error", err)
		return
	}
	if deleted > 0 {
		slog.Info("orphan device cleanup", "deleted", deleted)
	}
}
