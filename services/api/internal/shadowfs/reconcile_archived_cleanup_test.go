package shadowfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestReconcileArchivedVersionCleanupSkipsActivityOriginals(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "reconcile-arch-"+userID[:8], userID+"@example.invalid"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	actID := uuid.NewString()
	start := time.Date(2026, 6, 12, 8, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at)
		VALUES ($1, $2, 'cycling', $3, $4)`,
		actID, userID, start, start.Add(time.Hour)); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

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

	job := NewReconcileJob(pool, NewLocalBackend(baseDir), nil, baseDir, nil, nil, nil, 1)
	var res ReconcileResult
	if err := job.checkArchivedVersionCleanup(ctx, &res); err != nil {
		t.Fatalf("checkArchivedVersionCleanup: %v", err)
	}

	// None of the 3 archived activity originals may be deleted.
	for i, orig := range actOrigs {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, orig.id).Scan(&exists); err != nil || !exists {
			t.Errorf("archived activity original #%d DB row exists=%v err=%v, want true", i+1, exists, err)
		}
		if _, err := os.Stat(filepath.Join(baseDir, orig.path)); err != nil {
			t.Errorf("archived activity original #%d file missing on disk: %v", i+1, err)
		}
	}

	// Archived media files keep existing keepVersions=1 behavior: oldest 2 removed, newest 1 kept.
	if res.ArchivedCleaned != 2 {
		t.Errorf("ArchivedCleaned = %d, want 2 (only media files)", res.ArchivedCleaned)
	}
	for i, media := range mediaFiles {
		wantExists := i == 2
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, media.id).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != wantExists {
			t.Errorf("archived media #%d DB row exists=%v, want %v", i+1, exists, wantExists)
		}
		_, statErr := os.Stat(filepath.Join(baseDir, media.path))
		if (statErr == nil) != wantExists {
			t.Errorf("archived media #%d disk exists=%v (err=%v), want %v", i+1, statErr == nil, statErr, wantExists)
		}
	}
}
