package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func newQueuedPhoto(t *testing.T, db *DB, queueType string) (userID, queueID string) {
	t.Helper()
	name, fileID := "ignored-photo-"+uuid.NewString(), uuid.NewString()
	if err := db.Pool.QueryRow(t.Context(), `INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.com").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO user_files
		(id, user_id, file_type, content_type, file_name, storage_backend, storage_path, size_bytes, file_hash)
		VALUES ($1, $2, 'media', 'image/jpeg', 'synthetic.jpg', 'local', $3, 1, 'a1')`, fileID, userID, fileID); err != nil {
		t.Fatal(err)
	}
	queueID, err := db.CreateImportQueueItem(t.Context(), ImportQueueItem{
		UserID: userID, QueueType: queueType, OriginalFilename: "synthetic.jpg", Metadata: map[string]any{"file_store_id": fileID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return userID, queueID
}

// Every discarded photo counts, other files do not.
func TestOnlyDiscardedImportPhotosAreIgnored(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for queueType, want := range map[string]int{
		"image_no_match": 1, "image_no_exif": 1, "image_ambiguous": 1, "pdf_untyped": 0, "duplicate": 0,
	} {
		userID, queueID := newQueuedPhoto(t, db, queueType)
		if _, err := db.DeleteImportQueueItem(t.Context(), queueID, userID); err != nil {
			t.Fatal(err)
		}
		if got, err := db.CountIgnoredImportPhotos(t.Context(), userID); err != nil || got != want {
			t.Errorf("%s: ignored photos = %d, error %v, want %d", queueType, got, err, want)
		}
	}
}

// A discard that arrives while the photo is being assigned waits for the
// assignment, without a deadlock, and then finds nothing left to remember.
func TestDiscardDuringAssignmentIsNotIgnored(t *testing.T) {
	for _, queueType := range PhotoQueueTypes {
		t.Run(queueType, func(t *testing.T) { discardDuringAssignment(t, queueType) })
	}
}

func discardDuringAssignment(t *testing.T, queueType string) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	userID, queueID := newQueuedPhoto(t, db, queueType)
	logID, err := db.InsertImportLog(ctx, model.ImportLogEntry{
		UserID: userID, SourcePlatform: "upload", Filename: "synthetic.jpg", Status: "queued",
		Metadata: []byte(`{"queue_id":"` + queueID + `"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer assignment.Rollback(ctx) //nolint:errcheck
	if _, err := assignment.Exec(ctx, `UPDATE import_queue SET status = 'resolved' WHERE id = $1`, queueID); err != nil {
		t.Fatal(err)
	}
	discarded := make(chan error, 1)
	go func() {
		_, err := db.DeleteImportQueueItem(ctx, queueID, userID)
		discarded <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
			  AND (query LIKE '%import_ignored_photos%' OR query LIKE '%DELETE FROM import_queue%')
			  AND pid <> pg_backend_pid())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the discard does not wait for the assignment")
		}
	}
	if _, err := assignment.Exec(ctx, `UPDATE import_log SET status = 'completed' WHERE id = $1`, logID); err != nil {
		t.Fatal(err)
	}
	if err := assignment.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-discarded; err != nil {
		t.Fatal(err)
	}
	if got, err := db.CountIgnoredImportPhotos(ctx, userID); err != nil || got != 0 {
		t.Fatalf("ignored photos = %d, error %v, want 0", got, err)
	}
}
