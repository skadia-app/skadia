package handler

import (
	"context"
	"log/slog"
	"time"
)

func (h *Handler) cleanupUnreferencedFiles(ctx context.Context, userID string, fileIDs []string) bool {
	if len(fileIDs) == 0 {
		return false
	}
	storage, ok := h.ShadowFS.(interface {
		DeleteUnreferencedWithCleanup(context.Context, string, string) (bool, error)
	})
	if !ok {
		slog.Warn("reference-aware file cleanup requires unified storage", "file_ids", fileIDs)
		return true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	pending := false
	for _, fileID := range fileIDs {
		incomplete, err := storage.DeleteUnreferencedWithCleanup(ctx, userID, fileID)
		if err != nil {
			slog.Warn("file cleanup failed", "file_id", fileID, "error", err)
		}
		pending = pending || incomplete || err != nil
	}
	return pending
}
