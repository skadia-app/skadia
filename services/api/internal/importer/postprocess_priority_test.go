package importer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// A drop with more files than post-processing slots must leave slots for an
// upload from the browser, and every file of the drop must still be imported.
func TestHotfolderBacklogLeavesPostProcessSlotsForUploads(t *testing.T) {
	const reserved = maxConcurrentPostProcess - shadowfs.MaxConcurrentHotfolderImports
	if reserved < 1 {
		t.Fatal("hot folder imports can occupy every post-processing slot")
	}
	e := newIVEnv(t)
	// Every running hot folder import holds two connections, its file claim and
	// the activity lock, and every upload one. The default pool follows the CPU
	// count and can be smaller than that.
	e.db = &database.DB{Pool: testdb.SmallPool(t, 2*shadowfs.MaxConcurrentHotfolderImports+reserved, "")}
	e.svc.DB = e.db
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	const files = 2 * maxConcurrentPostProcess
	entered := make(chan struct{}, files)
	release := make(chan struct{})
	guarded := shadowfs.GuardHotfolderImports(ctx, e.db, func(ctx context.Context, _, _ string) error {
		unlock, err := e.svc.acquirePostProcessLocks(ctx, uuid.NewString())
		if err != nil {
			return err
		}
		defer unlock()
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})

	dir := t.TempDir()
	done := make(chan error, files)
	for i := range files {
		path := filepath.Join(dir, fmt.Sprintf("backlog-%02d.fit", i))
		if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
		go func() { done <- guarded(e.user, path) }()
	}
	for range shadowfs.MaxConcurrentHotfolderImports {
		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("hot folder import ended early: %v", err)
		case <-ctx.Done():
			t.Fatal("hot folder imports did not start")
		}
	}

	// The remaining slots belong to uploads while the backlog is running.
	for range reserved {
		uploadCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		unlock, err := e.svc.acquirePostProcessLocks(uploadCtx, uuid.NewString())
		stop()
		if err != nil {
			t.Fatalf("upload waited behind the hot folder: %v", err)
		}
		defer unlock()
	}
	if got := len(entered); got != 0 {
		t.Fatalf("%d hot folder imports exceed the limit", got)
	}

	close(release)
	for range files {
		if err := <-done; err != nil {
			t.Fatalf("hot folder import was not completed: %v", err)
		}
	}
}
