package shadowfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func testUnifiedStore(t *testing.T, pool *pgxpool.Pool) (*UnifiedShadowFS, string) {
	t.Helper()
	dir := t.TempDir()
	localBE := NewLocalBackend(dir)
	fs := NewUnifiedShadowFS(pool, localBE, nil, "local", dir, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	return fs, dir
}

func createShadowFSTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "shadowfs_"+userID[:8], "shadowfs_"+userID+"@example.com",
	); err != nil {
		t.Fatalf("insert shadowfs test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func testQuotaEntry(userID, fileType, name, hash string, size int64) FileEntry {
	return FileEntry{
		UserID:      userID,
		FileType:    fileType,
		ContentType: "application/octet-stream",
		FileName:    name,
		SizeBytes:   size,
		FileHash:    hash,
		Tags: map[string]string{
			"year": "2026", "month": "05", "day": "12", "time": "1200", "sport": "cycling",
		},
	}
}

func setShadowFSSetting(t *testing.T, store *settings.SettingsStore, key, value string) {
	t.Helper()
	if _, err := store.Put(context.Background(), map[string]*string{key: &value}, ""); err != nil {
		t.Fatalf("set %s=%s: %v", key, value, err)
	}
}

func TestUnifiedShadowFS_PutGetDelete(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)

	fs, dir := testUnifiedStore(t, pool)
	userID := createShadowFSTestUser(t, pool)

	entry := FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/octet-stream",
		FileName:    "test.fit",
		SizeBytes:   5,
		FileHash:    "abc123",
		Tags:        map[string]string{"year": "2024", "month": "03", "day": "15", "time": "1000", "sport": "cycling"},
	}
	data := bytes.NewReader([]byte("hello"))

	rec, err := fs.Put(ctx, entry, data)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if rec.ID == "" {
		t.Fatal("Put returned empty ID")
	}
	if rec.StorageBackend != "local" {
		t.Errorf("backend = %q, want local", rec.StorageBackend)
	}

	fullPath := filepath.Join(dir, rec.StoragePath)
	if _, err := os.Stat(fullPath); err != nil {
		t.Errorf("file not on disk: %v", err)
	}

	rc, err := fs.Get(ctx, userID, rec.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "hello" {
		t.Errorf("Get data = %q, want %q", got, "hello")
	}

	if err := fs.Delete(ctx, userID, rec.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(fullPath); !os.IsNotExist(err) {
		t.Error("file still on disk after Delete")
	}
}

func TestUnifiedShadowFSLiveQuotaUsesSettingsStore(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := createShadowFSTestUser(t, pool)
	dir := t.TempDir()
	localBE := NewLocalBackend(dir)
	store := settings.NewSettingsStore(&database.DB{Pool: pool}, nil, "local")
	t.Cleanup(func() {
		_, _ = store.Put(context.Background(), map[string]*string{"limits.max_user_storage_bytes": nil}, "")
	})

	setShadowFSSetting(t, store, "limits.max_user_storage_bytes", "0")
	fs := NewUnifiedShadowFS(pool, localBE, nil, "local", dir, NewSchemaRenderer(), store, 1, 1, "", "", "")
	if _, err := fs.Put(ctx, testQuotaEntry(userID, "activity", "unlimited.fit", "quota-live-1", 5), bytes.NewReader([]byte("hello"))); err != nil {
		t.Fatalf("Put with live 0 quota should succeed: %v", err)
	}

	setShadowFSSetting(t, store, "limits.max_user_storage_bytes", "1")
	_, err := fs.Put(ctx, testQuotaEntry(userID, "activity", "limited.fit", "quota-live-2", 5), bytes.NewReader([]byte("hello")))
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("Put with live tight quota err=%v, want ErrQuotaExceeded", err)
	}
}

func TestUnifiedShadowFSQuotaErrorIsTyped(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := createShadowFSTestUser(t, pool)
	dir := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(dir), nil, "local", dir, NewSchemaRenderer(), nil, 1, 1, "", "", "")

	_, err := fs.Put(ctx, testQuotaEntry(userID, "activity", "too-big.fit", "quota-typed-1", 5), bytes.NewReader([]byte("hello")))
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("Put err=%v, want ErrQuotaExceeded", err)
	}
}

func TestUnifiedShadowFSThumbPreviewStillBypassQuota(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := createShadowFSTestUser(t, pool)
	dir := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(dir), nil, "local", dir, NewSchemaRenderer(), nil, 1, 1, "", "", "")

	if _, err := fs.Put(ctx, testQuotaEntry(userID, "thumb", "thumb.jpg", "quota-thumb-1", 5), bytes.NewReader([]byte("thumb"))); err != nil {
		t.Fatalf("thumb Put should bypass quota: %v", err)
	}
	if _, err := fs.Put(ctx, testQuotaEntry(userID, "preview", "preview.jpg", "quota-preview-1", 7), bytes.NewReader([]byte("preview"))); err != nil {
		t.Fatalf("preview Put should bypass quota: %v", err)
	}
}

type deleteOutcomeBackend struct {
	*LocalBackend
	failPrimary, failCompanion bool
}

func (b *deleteOutcomeBackend) Delete(ctx context.Context, path string, opts *BackendOpts) error {
	if (strings.HasSuffix(path, ".meta") && b.failCompanion) || (!strings.HasSuffix(path, ".meta") && b.failPrimary) {
		return errors.New("synthetic physical delete failure")
	}
	return b.LocalBackend.Delete(ctx, path, opts)
}

func TestUnifiedShadowFSDeleteCleanupOutcome(t *testing.T) {
	for _, reportCleanup := range []bool{false, true} {
		mode := "legacy"
		if reportCleanup {
			mode = "report cleanup"
		}
		t.Run(mode, func(t *testing.T) {
			for _, tc := range []struct {
				name                            string
				primary, companion, unavailable bool
			}{
				{name: "complete"},
				{name: "primary failure", primary: true},
				{name: "companion failure", companion: true},
				{name: "both failures", primary: true, companion: true},
				{name: "backend unavailable", unavailable: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					ctx := context.Background()
					pool := testdb.Open(t)
					fs, dir := testUnifiedStore(t, pool)
					user := createShadowFSTestUser(t, pool)
					rec, err := fs.Put(ctx, testQuotaEntry(user, "activity", "synthetic.fit", "", 5), bytes.NewBufferString("hello"))
					if err != nil {
						t.Fatal(err)
					}
					if err := fs.PutCompanion(ctx, user, rec.ID, ".meta", []byte("{}")); err != nil {
						t.Fatal(err)
					}
					backend := &deleteOutcomeBackend{NewLocalBackend(dir), tc.primary, tc.companion}
					fs.local = backend
					if tc.unavailable {
						fs.local = nil
					}
					deleteFile := func(userID, fileID string) (bool, error) { return false, fs.Delete(ctx, userID, fileID) }
					if reportCleanup {
						withCleanup, ok := any(fs).(interface {
							DeleteWithCleanup(context.Context, string, string) (bool, error)
						})
						if !ok {
							t.Fatal("UnifiedShadowFS cannot report physical cleanup outcome")
						}
						deleteFile = func(userID, fileID string) (bool, error) { return withCleanup.DeleteWithCleanup(ctx, userID, fileID) }
					}
					if pending, err := deleteFile(uuid.NewString(), rec.ID); err == nil || pending {
						t.Fatalf("unmatched owner pending=%v err=%v", pending, err)
					}
					pending, err := deleteFile(user, rec.ID)
					wantPending := reportCleanup && (tc.primary || tc.companion || tc.unavailable)
					if err != nil || pending != wantPending {
						t.Fatalf("pending=%v err=%v wantPending=%v", pending, err, wantPending)
					}
					var exists bool
					if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, rec.ID).Scan(&exists); err != nil || exists {
						t.Fatalf("record remains=%v err=%v", exists, err)
					}
					for _, check := range []struct {
						path    string
						remains bool
					}{
						{rec.StoragePath, tc.primary || tc.unavailable}, {rec.StoragePath + ".meta", tc.companion || tc.unavailable},
					} {
						if exists, err := backend.Exists(ctx, check.path, nil); err != nil || exists != check.remains {
							t.Errorf("path=%s exists=%v err=%v, want=%v", check.path, exists, err, check.remains)
						}
					}
					if pending, err := deleteFile(user, rec.ID); err == nil || pending {
						t.Errorf("missing record changed semantics: pending=%v err=%v", pending, err)
					}
				})
			}
		})
	}
}
