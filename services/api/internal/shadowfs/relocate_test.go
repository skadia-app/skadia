package shadowfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestRelocate(t *testing.T) {
	pool := testdb.Open(t)
	type library struct {
		base, userID string
	}
	start := func(t *testing.T) library { return library{t.TempDir(), createPutStreamTestUser(t)} }
	put := func(t *testing.T, l library, content string) FileRecord {
		t.Helper()
		entry := putStreamActivityEntry(l.userID, []byte(content))
		entry.FileType = "health"
		rec, err := onceTestStore(t, "local", l.base, NewLocalBackend(l.base), 0).Put(t.Context(), entry, strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	relocate := func(t *testing.T, l library, rec FileRecord, wanted string) (string, error) {
		file := LocalFile{BasePath: l.base, ID: rec.ID, UserID: l.userID, Path: rec.StoragePath}
		return file.Relocate(t.Context(), pool, wanted, "")
	}
	check := func(t *testing.T, l library, rec FileRecord, want string) string {
		t.Helper()
		var path string
		if err := pool.QueryRow(t.Context(), `SELECT storage_path FROM user_files WHERE id = $1`, rec.ID).Scan(&path); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(l.base, path)); err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v, want %q", path, got, err, want)
		}
		return path
	}

	t.Run("files wanting the same name", func(t *testing.T) {
		l := start(t)
		if err := os.WriteFile(filepath.Join(l.base, "new.fit"), []byte("not registered"), 0o600); err != nil {
			t.Fatal(err)
		}
		var group errgroup.Group
		recs := make([]FileRecord, 8)
		for i := range recs {
			recs[i] = put(t, l, "file "+strconv.Itoa(i))
		}
		for _, rec := range recs {
			group.Go(func() error {
				_, err := relocate(t, l, rec, "new.fit")
				return err
			})
		}
		if err := group.Wait(); err != nil {
			t.Fatal(err)
		}
		for i, rec := range recs {
			check(t, l, rec, "file "+strconv.Itoa(i))
		}
		if got, err := os.ReadFile(filepath.Join(l.base, "new.fit")); err != nil || string(got) != "not registered" {
			t.Errorf("the other file holds %q, %v", got, err)
		}
		if files := countFiles(t, l.base); files != len(recs)+1 {
			t.Errorf("%d files, want %d", files, len(recs)+1)
		}
	})
	t.Run("sidecar and numbered name", func(t *testing.T) {
		l := start(t)
		rec := put(t, l, "moved")
		old := filepath.Join(l.base, rec.StoragePath)
		before, err := os.Stat(old)
		if err != nil {
			t.Fatal(err)
		}
		for path, content := range map[string]string{old + ".meta": "{}", filepath.Join(l.base, "new.fit"): "a", filepath.Join(l.base, "new_1.fit"): "b"} {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 { // The second time it has a name of the series already.
			if rec.StoragePath, err = relocate(t, l, rec, "new.fit"); err != nil || rec.StoragePath != "new_2.fit" {
				t.Fatalf("moved to %s, %v", rec.StoragePath, err)
			}
		}
		check(t, l, rec, "moved")
		if after, err := os.Stat(filepath.Join(l.base, "new_2.fit")); err != nil || !os.SameFile(before, after) {
			t.Errorf("the file was copied, %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(l.base, "new_2.fit.meta")); err != nil || string(got) != "{}" {
			t.Errorf("sidecar %q, %v", got, err)
		}
		if _, err := os.Stat(filepath.Dir(old)); !os.IsNotExist(err) {
			t.Errorf("old directory: %v", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		l := start(t)
		rec := put(t, l, "moved")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		file := LocalFile{BasePath: l.base, ID: rec.ID, UserID: l.userID, Path: rec.StoragePath}
		if _, err := file.Relocate(ctx, pool, "dir/new.fit", ""); !errors.Is(err, context.Canceled) {
			t.Errorf("error %v", err)
		}
		check(t, l, rec, "moved")
		if files := countFiles(t, l.base); files != 1 {
			t.Errorf("%d files, want 1", files)
		}
	})
	t.Run("without second names", func(t *testing.T) { // file systems that cannot link
		l := start(t)
		root, err := os.OpenRoot(l.base)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		for name, content := range map[string]string{"tmp": "new", "taken.fit": "other"} {
			if err := root.WriteFile(name, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := replaceReserved(root, "tmp", "taken.fit"); !errors.Is(err, os.ErrExist) {
			t.Errorf("taken name: %v", err)
		}
		if err := replaceReserved(root, "tmp", "free.fit"); err != nil {
			t.Error(err)
		}
		for name, want := range map[string]string{"free.fit": "new", "taken.fit": "other"} {
			if got, err := root.ReadFile(name); err != nil || string(got) != want {
				t.Errorf("%s holds %q, %v", name, got, err)
			}
		}
	})
	t.Run("interrupted rename", func(t *testing.T) {
		l := start(t)
		rec := put(t, l, "moved")
		if _, err := pool.Exec(t.Context(), `UPDATE user_files SET is_renaming = true, storage_path = 'old.fit' WHERE id = $1`, rec.ID); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Rename(filepath.Join(l.base, rec.StoragePath), filepath.Join(l.base, "old.fit")),
			os.WriteFile(filepath.Join(l.base, "old.fit.meta"), []byte("{}"), 0o600)); err != nil {
			t.Fatal(err)
		}
		worker, _ := strict.Open(t)
		job := NewReconcileJob(worker, NewLocalBackend(l.base), nil, l.base, nil, NewSchemaRenderer(), nil)
		if err := job.checkRenameCleanup(t.Context(), &ReconcileResult{}); err != nil {
			t.Fatal(err)
		}
		path := check(t, l, rec, "moved")
		if _, err := os.Stat(filepath.Join(l.base, path+".meta")); err != nil || path == "old.fit" {
			t.Errorf("moved to %s, sidecar: %v", path, err)
		}
	})
	t.Run("a record without file has the name", func(t *testing.T) {
		l := start(t)
		other, rec := put(t, l, "missing"), put(t, l, "moved")
		if err := os.Remove(filepath.Join(l.base, other.StoragePath)); err != nil {
			t.Fatal(err)
		}
		if _, err := relocate(t, l, rec, other.StoragePath); err != nil {
			t.Fatal(err)
		}
		if path := check(t, l, rec, "moved"); path == other.StoragePath {
			t.Errorf("moved to %s of another record", path)
		}
	})
	t.Run("the record has changed", func(t *testing.T) {
		l := start(t)
		rec := put(t, l, "moved")
		stale := rec
		if err := os.Link(filepath.Join(l.base, rec.StoragePath), filepath.Join(l.base, "stale.fit")); err != nil {
			t.Fatal(err)
		}
		stale.StoragePath = "stale.fit"
		if _, err := relocate(t, l, stale, filepath.Join("dir", "new.fit")); err == nil {
			t.Error("moved a file whose record has changed")
		}
		check(t, l, rec, "moved")
		if files := countFiles(t, l.base); files != 2 {
			t.Errorf("%d files, want 2", files)
		}
	})
	t.Run("symbolic link", func(t *testing.T) { // cannot get a second name
		l := start(t)
		rec := put(t, l, "moved")
		path := filepath.Join(l.base, rec.StoragePath)
		if err := os.Rename(path, path+".target"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(path)+".target", path); err != nil {
			t.Fatal(err)
		}
		if _, err := relocate(t, l, rec, filepath.Join("dir", "new.fit")); err != nil {
			t.Fatal(err)
		}
		check(t, l, rec, "moved")
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("old name: %v", err)
		}
	})
	t.Run("archive", func(t *testing.T) {
		l := start(t)
		store := onceTestStore(t, "local", l.base, NewLocalBackend(l.base), 0)
		first, second := put(t, l, "first"), put(t, l, "second")
		stem := strings.TrimSuffix(filepath.Base(first.StoragePath), ".fit")
		taken := filepath.Join(filepath.Dir(first.StoragePath), "_archive", stem+"_v1.fit")
		if _, err := pool.Exec(t.Context(), `UPDATE user_files SET storage_path = $1 WHERE id = $2`, taken, second.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.Archive(t.Context(), l.userID, first.ID, second.ID); err != nil {
			t.Fatal(err)
		}
		if path := check(t, l, first, "first"); path == taken || filepath.Base(filepath.Dir(path)) != "_archive" {
			t.Errorf("archived as %s", path)
		}
	})
}
