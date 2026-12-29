package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestHotfolderDuringAccountCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := &database.DB{Pool: testdb.Open(t)}
	peer := &database.DB{Pool: testdb.OpenOwn(t)}
	base := t.TempDir()
	id, other := uuid.NewString(), uuid.NewString()
	for _, account := range []string{id, other} {
		if err := os.Mkdir(filepath.Join(base, account), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, account, "sample.fit"), []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, other), filepath.Join(base, id, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id,username,registration_source,deleted_at,is_active)
 VALUES ($1,$2,'test',now()-interval '31 days',false)`, id, "watch_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
	})
	store, err := gdprartifacts.NewLocalStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := &handler.Handler{DB: db, Config: &handler.HandlerConfig{LibraryBasePath: base}, ShadowFS: purgeLibrary{cleanup: func(user string) error {
		if user != id {
			return nil
		}
		calls++
		unlock, acquired, err := peer.TryAcquireHotfolderFileLock(ctx, id, "sample.fit")
		if acquired {
			unlock()
		}
		if err != nil || acquired {
			t.Errorf("file claim during purge: %v %v", acquired, err)
		}
		if _, err := os.Lstat(filepath.Join(base, id)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("expected hotfolder removed first")
		}
		if calls == 1 {
			return errors.New("interrupted")
		}
		return nil
	}}}
	if err := peer.StartHotfolderIfEligible(ctx, id, func() { t.Error("started ineligible watcher") }); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []*config.Config{{HotfolderPath: base, LibraryBasePath: base}, {HotfolderPath: link}} {
		blocked := newMaintenanceDeps(cfg, h, &auth.Handler{DB: db, ArtifactStore: store}, nil, nil).purgeDeletedUsers
		if err := blocked(ctx); err == nil || calls != 0 {
			t.Fatalf("expected directory check before library: %d %v", calls, err)
		}
		if _, err := os.Stat(filepath.Join(base, id, "sample.fit")); err != nil {
			t.Fatal(err)
		}
	}
	run := newMaintenanceDeps(&config.Config{HotfolderPath: base}, h, &auth.Handler{DB: db, ArtifactStore: store}, nil, nil).purgeDeletedUsers
	importFile := shadowfs.GuardHotfolderImports(ctx, peer, func(context.Context, string, string) error {
		if err := run(ctx); err != nil || calls != 0 {
			t.Errorf("during import: calls=%d err=%v", calls, err)
		}
		return nil
	})
	if err := importFile(id, filepath.Join(base, id, "sample.fit")); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx); err == nil || calls != 1 {
		t.Fatalf("after import: calls=%d err=%v", calls, err)
	}
	if err := run(ctx); err != nil || calls != 2 {
		t.Fatalf("retry: calls=%d err=%v", calls, err)
	}
	if data, err := os.ReadFile(filepath.Join(base, other, "sample.fit")); err != nil || string(data) != "sample" {
		t.Fatal("other account changed")
	}
}

func TestHotfolderCleanupBoundaries(t *testing.T) {
	base := t.TempDir()
	user := uuid.NewString()
	missing := filepath.Join(base, "missing")
	if err := shadowfs.RemoveHotfolder(t.Context(), missing, user); err != nil {
		t.Fatal(err)
	}
	if err := shadowfs.RemoveHotfolder(t.Context(), base, user); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	if err := shadowfs.RemoveHotfolder(t.Context(), link, user); err == nil {
		t.Fatal("expected base link rejection")
	}
	if err := shadowfs.RemoveHotfolder(t.Context(), base, ".."); err == nil {
		t.Fatal("expected invalid account error")
	}
}
