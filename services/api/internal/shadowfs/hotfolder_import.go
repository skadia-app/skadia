package shadowfs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// GuardHotfolderImports coordinates startup scans and file events across API
// instances. The importer owns both source removal and the decision to retain
// a file for a later retry. Hold the claim until it has finished both.
func GuardHotfolderImports(ctx context.Context, db *database.DB, importFile func(context.Context, string, string) error) func(string, string) error {
	// Each claim pins a connection in addition to nested import locks and
	// queries. Queue locally without holding connections when uploads burst.
	slots := make(chan struct{}, 4)
	return func(userID, path string) error {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
			return ctx.Err()
		}

		unlock, acquired, err := db.TryAcquireHotfolderFileLock(ctx, userID, filepath.Base(path))
		if err != nil {
			return fmt.Errorf("claim hotfolder file: %w", err)
		}
		if !acquired {
			return nil
		}
		defer unlock()

		// An event queued before the winning importer removed the file can
		// arrive after it released the claim. Avoid starting a second import.
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		return importFile(ctx, userID, path)
	}
}
