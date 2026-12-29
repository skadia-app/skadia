package shadowfs

import (
	"context"
	"errors"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// RemoveHotfolder runs under the exclusive purge lock, before the library
// is swept. Disabled watchers may still have files from earlier imports.
func RemoveHotfolder(ctx context.Context, base, user string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if base == "" {
		slog.Info("hotfolder cleanup: no storage directory configured")
		return nil
	}
	err := storagecleanup.RemoveAccount(base, user)
	if errors.Is(err, storagecleanup.ErrMissingBase) {
		slog.Info("hotfolder cleanup: storage directory missing")
		return nil
	}
	if err != nil {
		return database.PurgeStorageError{Location: "hotfolder", Kind: storagecleanup.Reason(err), Count: 1}
	}
	return ctx.Err()
}
