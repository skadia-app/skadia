package dataimport

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
)

const maxUserStorageSettingKey = "limits.max_user_storage_bytes"

func (e *Engine) effectiveMaxStorageBytes(ctx context.Context) int64 {
	if e.SettingsStore != nil {
		cs := e.SettingsStore.Get(maxUserStorageSettingKey)
		if cs.Value != "" {
			n, err := strconv.ParseInt(cs.Value, 10, 64)
			if err == nil && n >= 0 {
				return n
			}
			slog.WarnContext(ctx, "dataimport: ignoring invalid live storage quota",
				"value", cs.Value, "source", cs.Source, "error", err)
		}
	}
	return e.Config.MaxStorageBytes
}

func (e *Engine) cleanupImportedFiles(ctx context.Context, userID string, result *ImportResult) {
	if e.ShadowFS == nil || result == nil {
		return
	}
	for _, fileID := range slices.Backward(result.importedFileIDs) {

		if fileID == "" {
			continue
		}
		if err := e.ShadowFS.Delete(context.WithoutCancel(ctx), userID, fileID); err != nil {
			slog.Warn("dataimport: cleanup imported file after quota failure failed", "file_id", fileID, "error", err)
		}
	}
	result.importedFileIDs = nil
}
