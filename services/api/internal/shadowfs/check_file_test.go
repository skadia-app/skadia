package shadowfs

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestLocalSizeTellsAMissingFileFromAMissingLibrary(t *testing.T) {
	base := filepath.Join(t.TempDir(), "library")
	be := NewLocalBackend(base)
	size := func(path string) (int64, error) { return be.Size(t.Context(), path, nil) }
	if _, err := size("a/one.jpg"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("library gone: %v, want an error of the storage", err)
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := size("a/one.jpg"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("library not mounted: %v, want an error of the storage", err)
	}
	if err := os.MkdirAll(filepath.Join(base, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := size("a/one.jpg"); !errors.Is(err, ErrNotFound) {
		t.Errorf("file gone: %v, want %v", err, ErrNotFound)
	}
	if err := os.WriteFile(filepath.Join(base, "a", "one.jpg"), []byte("123"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := size("a/one.jpg"); err != nil || got != 3 {
		t.Errorf("size = %d, %v, want 3", got, err)
	}
	if _, err := size("a"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("folder: %v, want an error", err)
	}
}

func TestS3SizeTellsAMissingObjectFromAMissingBucket(t *testing.T) {
	be := storageObjects(t, func(_ *http.Request, bucket, key string) int {
		switch {
		case bucket == "gone" || key == "missing":
			return http.StatusNotFound
		case key == "denied":
			return http.StatusForbidden
		}
		return http.StatusOK
	})
	for _, tc := range []struct {
		bucket, key       string
		missing, wantsErr bool
	}{
		{"files", "there", false, false},
		{"files", "missing", true, true},
		{"gone", "missing", false, true},
		{"files", "denied", false, true},
	} {
		_, err := be.Size(t.Context(), tc.key, &BackendOpts{Bucket: tc.bucket})
		if (err != nil) != tc.wantsErr || errors.Is(err, ErrNotFound) != tc.missing {
			t.Errorf("%s/%s: %v, want missing %t", tc.bucket, tc.key, err, tc.missing)
		}
	}
}

func TestCheckFile(t *testing.T) {
	pool, _ := strict.Open(t)
	base := t.TempDir()
	store := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 0, "", "", "")
	owner, other := createPutStreamTestUser(t), createPutStreamTestUser(t)
	ctx := dbaccount.As(t.Context(), owner)
	data := []byte("synthetic photo")
	rec, err := store.Put(ctx, FileEntry{UserID: owner, FileType: "media", FileName: "one.jpg", SizeBytes: int64(len(data))}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	check := func(step string, size int64, want FileState) {
		t.Helper()
		if got, err := store.CheckFile(ctx, owner, rec.ID, size); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %v", step, got, err, want)
		}
	}
	size := int64(len(data))
	check("stored", size, FileIntact)
	check("unknown size", 0, FileIntact)
	check("other size", size+1, FileChanged)
	if got, err := store.CheckFile(ctx, owner, "", size); err != nil || got != FileMissing {
		t.Errorf("no file: %v, %v", got, err)
	}
	if got, err := store.CheckFile(dbaccount.As(t.Context(), other), other, rec.ID, size); err != nil || got != FileMissing {
		t.Errorf("file of another account: %v, %v", got, err)
	}

	moved := base + "-moved"
	if err := os.Rename(base, moved); err != nil {
		t.Fatal(err)
	}
	if got, err := store.CheckFile(ctx, owner, rec.ID, size); err == nil {
		t.Errorf("library gone: %v, want an error", got)
	}
	if err := os.Rename(moved, base); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(base, rec.StoragePath), 0); err != nil {
		t.Fatal(err)
	}
	check("emptied", size, FileMissing)
	check("emptied, unknown size", 0, FileMissing)
	if err := os.Remove(filepath.Join(base, rec.StoragePath)); err != nil {
		t.Fatal(err)
	}
	check("removed", size, FileMissing)
	if err := store.Delete(ctx, owner, rec.ID); err != nil {
		t.Fatal(err)
	}
	check("not registered", size, FileMissing)
}
