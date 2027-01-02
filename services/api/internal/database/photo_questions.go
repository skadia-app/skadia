package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// A file with a photo, known by its size and SHA-256, has one state per
// account: it is on an activity, else it waits for an answer in the import
// queue, else it was discarded, else it is unknown. The importer package
// establishes this state at the end of every import. This file has the
// statements for it.
//
// Lock order of everything that changes a question: the question, several ones
// by ID, then the ignored photo, then the import log.

// keepClosedPhotoQuestion locks an item of the import queue that is about to get
// the status, and refuses this with ErrPhotoImportQueueNotPending for a question
// about a photo that no longer waits. Its file is gone, so that it cannot be
// opened again. If it was answered or closed, it cannot be discarded either: it
// shows where the user put the photo.
func keepClosedPhotoQuestion(ctx context.Context, tx pgx.Tx, id, userID, status string) error {
	var closed bool
	err := tx.QueryRow(ctx, `
		SELECT queue_type = ANY($3) AND (status = 'resolved' OR status <> 'pending' AND $4 = 'pending')
		FROM import_queue WHERE id = $1 AND user_id = $2 FOR UPDATE`,
		id, userID, PhotoQueueTypes, status).Scan(&closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if closed {
		return ErrPhotoImportQueueNotPending
	}
	return nil
}

// ErrPhotoImportQueueNotPending means that a question about a photo no longer
// waits for an answer: it was answered, closed or discarded.
var ErrPhotoImportQueueNotPending = errors.New("photo queue item is no longer pending")

// PhotoQueueTypes are the queue types of a photo that waits for an activity:
// without a capture time, with at least one suggestion, and with a time but
// without a suggestion.
var PhotoQueueTypes = []string{"image_no_exif", "image_ambiguous", "image_no_match"}

// photoQuestionClosedSQL marks the questions in import_queue that were closed
// without an answer of the user.
const photoQuestionClosedSQL = `status = 'resolved', resolved_at = NOW(),
	metadata = COALESCE(metadata, '{}'::jsonb) || '{"auto_closed": true}'::jsonb`

// photoQuestionHashSQL is the SHA-256 of the photo the question q is about.
// Older questions do not name it. Then the import log does for uploads and the
// name of the thumbnail for imports. The record of the file itself comes last:
// it goes away with a missing file and changes with a damaged one.
const photoQuestionHashSQL = `COALESCE(
	q.metadata->>'file_hash',
	(SELECT l.file_hash FROM import_log l
	 WHERE l.user_id = q.user_id AND l.metadata->>'queue_id' = q.id::text AND l.file_hash IS NOT NULL LIMIT 1),
	(SELECT substring(t.file_name FROM '^([0-9a-f]{64})_thumb\.jpg$') FROM user_files t
	 WHERE t.user_id = q.user_id AND t.id::text = q.metadata->>'file_store_id_thumb'),
	(SELECT f.file_hash FROM user_files f
	 WHERE f.user_id = q.user_id AND f.id::text = q.metadata->>'file_store_id'))`

// StoredFileIDs returns the files stored for the question: the original and,
// if there is one, its thumbnail.
func (i ImportQueueItem) StoredFileIDs() []string {
	return queueFileIDs(i.Metadata)
}

func queueFileIDs(metadata map[string]any) []string {
	var ids []string
	for _, key := range []string{"file_store_id", "file_store_id_thumb"} {
		if id, _ := metadata[key].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// WaitingPhotoQuestions returns the questions about a photo that wait for an
// answer, the oldest first.
func (db *DB) WaitingPhotoQuestions(ctx context.Context, userID string, size int64, hash string) ([]ImportQueueItem, error) {
	items, err := waitingPhotoQuestions(ctx, db.Pool, userID, size, hash)
	if err != nil {
		return nil, fmt.Errorf("list questions about a photo: %w", err)
	}
	return items, nil
}

func waitingPhotoQuestions(ctx context.Context, q Querier, userID string, size int64, hash string) ([]ImportQueueItem, error) {
	// The size comes first, and alone: finding the hash of an older question is
	// slow, and an import asks for each of its photos.
	rows, err := q.Query(ctx, `
		WITH sized AS MATERIALIZED (
			SELECT id FROM import_queue
			WHERE user_id = $1 AND status = 'pending' AND queue_type = ANY($2)
			  AND (file_size_bytes = $3 OR file_size_bytes IS NULL))
		SELECT `+importQueueColumns+`
		FROM import_queue q JOIN sized USING (id)
		WHERE `+photoQuestionHashSQL+` = $4
		ORDER BY q.created_at, q.id`,
		userID, PhotoQueueTypes, size, hash)
	if err != nil {
		return nil, err
	}
	return collectImportQueueItems(rows)
}

// PhotoDiscarded reports whether the user discarded the photo.
func (db *DB) PhotoDiscarded(ctx context.Context, userID, hash string) (bool, error) {
	var discarded bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM import_ignored_photos WHERE user_id = $1 AND file_hash = $2)`,
		userID, hash).Scan(&discarded)
	if err != nil {
		return false, fmt.Errorf("look up discarded photo: %w", err)
	}
	return discarded, nil
}

// CreatePhotoQuestion adds a question about a photo and returns its ID. The
// entry of the import log waits for it from the same moment on, so that
// whoever closes the question finds the entry.
func (db *DB) CreatePhotoQuestion(ctx context.Context, item ImportQueueItem, entry *ImportTracker) (string, error) {
	var id string
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		if id, err = insertImportQueueItem(ctx, tx, item); err != nil {
			return err
		}
		return entry.queueTx(ctx, tx, id)
	})
	if err != nil {
		return "", fmt.Errorf("create question about a photo: %w", err)
	}
	return id, nil
}

// UpdatePhotoQuestion writes the type, files and metadata of item to the
// question, which has to be waiting still: otherwise nothing changes and the
// error is ErrPhotoImportQueueNotPending. It closes the surplus questions about
// the same photo and returns their files. What waited for them in the import
// log, and entry, then wait for the one that is left. entry can be nil.
func (db *DB) UpdatePhotoQuestion(ctx context.Context, item ImportQueueItem, surplusIDs []string, entry *ImportTracker) (surplusFileIDs []string, err error) {
	metadata, err := json.Marshal(item.Metadata)
	if err != nil {
		return nil, fmt.Errorf("update question about a photo: %w", err)
	}
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		waiting, err := lockPhotoQuestions(ctx, tx, item.UserID, append([]string{item.ID}, surplusIDs...))
		if err != nil {
			return err
		}
		if !slices.Contains(waiting, item.ID) {
			return ErrPhotoImportQueueNotPending
		}
		if _, err := tx.Exec(ctx, `
			UPDATE import_queue
			SET queue_type = $3, file_size_bytes = $4, storage_backend = $5, storage_path = $6, metadata = $7
			WHERE id = $1 AND user_id = $2`,
			item.ID, item.UserID, item.QueueType, item.FileSizeBytes, item.StorageBackend, item.StoragePath, metadata,
		); err != nil {
			return err
		}
		surplus := slices.DeleteFunc(waiting, func(id string) bool { return id == item.ID })
		if surplusFileIDs, err = closePhotoQuestionsTx(ctx, tx, item.UserID, surplus); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE import_log
			SET metadata = metadata || jsonb_build_object('queue_id', $3::text), updated_at = NOW()
			WHERE user_id = $1 AND status = 'queued' AND metadata->>'queue_id' = ANY($2)`,
			item.UserID, surplus, item.ID,
		); err != nil {
			return err
		}
		return entry.queueTx(ctx, tx, item.ID)
	})
	if err != nil {
		return nil, fmt.Errorf("update question about a photo: %w", err)
	}
	return surplusFileIDs, nil
}

// ClosePhotoQuestions closes all questions about a photo that is on an activity
// now and returns their files. The photo also no longer counts as discarded,
// even if the user discards it at the same moment. notStored means that Skadia
// kept a nearly identical photo instead, see ResolvePendingPhotoImportQueueItem.
func (db *DB) ClosePhotoQuestions(ctx context.Context, userID string, size int64, hash, activityID string, notStored bool) (fileIDs []string, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		questions, err := waitingPhotoQuestions(ctx, tx, userID, size, hash)
		if err != nil {
			return err
		}
		ids := make([]string, len(questions))
		for i, question := range questions {
			ids[i] = question.ID
		}
		if ids, err = lockPhotoQuestions(ctx, tx, userID, ids); err != nil {
			return err
		}
		if fileIDs, err = closePhotoQuestionsTx(ctx, tx, userID, ids); err != nil {
			return err
		}
		if !notStored {
			if _, err := tx.Exec(ctx,
				`DELETE FROM import_ignored_photos WHERE user_id = $1 AND file_hash = $2`, userID, hash,
			); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `
			UPDATE import_log
			SET status = 'completed', activity_id = $3, updated_at = NOW()
			WHERE user_id = $1 AND status = 'queued' AND metadata->>'queue_id' = ANY($2)`,
			userID, ids, activityID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("close questions about a photo: %w", err)
	}
	return fileIDs, nil
}

// lockPhotoQuestions locks the questions and returns those that still wait.
func lockPhotoQuestions(ctx context.Context, tx pgx.Tx, userID string, ids []string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM import_queue
		WHERE user_id = $1 AND id = ANY($2::uuid[]) AND status = 'pending' AND queue_type = ANY($3)
		ORDER BY id
		FOR UPDATE`, userID, ids, PhotoQueueTypes)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// closePhotoQuestionsTx closes questions locked by lockPhotoQuestions.
func closePhotoQuestionsTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) (fileIDs []string, err error) {
	rows, err := tx.Query(ctx, `
		UPDATE import_queue SET `+photoQuestionClosedSQL+`
		WHERE user_id = $1 AND id = ANY($2::uuid[])
		RETURNING metadata`, userID, ids)
	if err != nil {
		return nil, err
	}
	closed, err := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
	if err != nil {
		return nil, err
	}
	for _, metadata := range closed {
		fileIDs = append(fileIDs, queueFileIDs(metadata)...)
	}
	return fileIDs, nil
}

// queueTx marks the entry as waiting for a question, see Queued.
func (t *ImportTracker) queueTx(ctx context.Context, q Querier, queueID string) error {
	if t == nil || t.logID == "" {
		return nil
	}
	_, err := q.Exec(ctx, `
		UPDATE import_log
		SET status = 'queued',
		    duration_ms = $2,
		    metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object('queue_id', $3::text)
		WHERE id = $1`,
		t.logID, int(time.Since(t.start).Milliseconds()), queueID)
	return err
}
