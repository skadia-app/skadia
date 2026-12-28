package shadowfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestReconcilePreservesExistingArchives(t *testing.T) {
	t.Setenv("LIBRARY_KEEP_VERSIONS", "0")
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
	pool := storageTestPool(t)
	ctx := t.Context()
	userID, actID := uuid.NewString(), uuid.NewString()
	baseDir := t.TempDir()
	insertArchivedLocal := func(fileType, relPath string, createdAt time.Time) string {
		full := filepath.Join(baseDir, relPath)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("synthetic-archived-"+relPath), 0o600); err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO user_files (id, user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes, parent_type, parent_id, status, created_at)
			VALUES ($1, $2, $3, 'local', $4, 'application/octet-stream', $5, 24, 'activity', $6, 'archived', $7)`,
			id, userID, fileType, relPath, filepath.Base(relPath), actID, createdAt); err != nil {
			t.Fatalf("insert archived %s: %v", fileType, err)
		}
		return id
	}

	t0 := time.Date(2026, 6, 12, 9, 0, 0, 0, time.UTC)
	actOrigs := []struct{ id, path string }{
		{path: filepath.Join(userID, "activities", "_archive", "ride_v1.fit")},
		{path: filepath.Join(userID, "activities", "_archive", "ride_v2.fit")},
		{path: filepath.Join(userID, "activities", "_archive", "ride_v3.fit")},
	}
	for i := range actOrigs {
		actOrigs[i].id = insertArchivedLocal("activity", actOrigs[i].path, t0.Add(time.Duration(i)*time.Minute))
	}

	mediaFiles := []struct{ id, path string }{
		{path: filepath.Join(userID, "media", "_archive", "photo_v1.jpg")},
		{path: filepath.Join(userID, "media", "_archive", "photo_v2.jpg")},
		{path: filepath.Join(userID, "media", "_archive", "photo_v3.jpg")},
	}
	for i := range mediaFiles {
		mediaFiles[i].id = insertArchivedLocal("media", mediaFiles[i].path, t0.Add(time.Duration(i)*time.Minute))
	}

	job := NewReconcileJob(pool, NewLocalBackend(baseDir), nil, baseDir, nil, nil, resolverTestSettings(t, pool))
	res, err := job.Run(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ArchivedCleaned != 0 {
		t.Errorf("cleaned %d archives, want none", res.ArchivedCleaned)
	}
	for _, orig := range append(actOrigs, mediaFiles...) {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1 AND status = 'archived')`, orig.id).Scan(&exists); err != nil || !exists {
			t.Errorf("archive %s exists=%v err=%v, want true", orig.path, exists, err)
		}
		if _, err := os.Stat(filepath.Join(baseDir, orig.path)); err != nil {
			t.Errorf("archived file missing on disk: %v", err)
		}
	}
}
