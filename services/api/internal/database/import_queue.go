package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ImportQueueItem represents a queued file needing manual review.
type ImportQueueItem struct {
	ID               string         `json:"id"`
	UserID           string         `json:"user_id"`
	QueueType        string         `json:"item_type"` // image_no_exif|image_ambiguous|image_no_match|pdf_untyped|duplicate|import_error|sport_conflict
	Status           string         `json:"status"`    // pending|resolved|dismissed
	OriginalFilename string         `json:"filename"`
	ContentType      string         `json:"content_type"`
	FileSizeBytes    *int64         `json:"file_size,omitempty"`
	StorageBackend   *string        `json:"storage_backend,omitempty"`
	StoragePath      *string        `json:"storage_path,omitempty"`
	Metadata         map[string]any `json:"metadata"`
	CreatedAt        time.Time      `json:"created_at"`
	ResolvedAt       *time.Time     `json:"resolved_at,omitempty"`
}

// SportQuestion returns the reported sports of a sport conflict, nil if the
// item has none that can be read.
func (i ImportQueueItem) SportQuestion() *model.SportConflictMeta {
	raw, err := json.Marshal(i.Metadata)
	if i.QueueType != "sport_conflict" || err != nil {
		return nil
	}
	return model.ParseSportConflictMeta(raw)
}

// ListImportQueue returns all queue items for the user, optionally filtered by status.
// status="" or status="all" returns all items.
func (db *DB) ListImportQueue(ctx context.Context, userID, status string) ([]ImportQueueItem, error) {
	query := `
		SELECT id, user_id, queue_type, status, original_filename, content_type,
		       file_size_bytes, storage_backend, storage_path, metadata, created_at, resolved_at
		FROM import_queue
		WHERE user_id = $1`
	args := []any{userID}

	if status != "" && status != "all" {
		query += ` AND status = $2`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC LIMIT 1000`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]ImportQueueItem, 0)
	for rows.Next() {
		var item ImportQueueItem
		var metaRaw []byte
		if err := rows.Scan(
			&item.ID, &item.UserID, &item.QueueType, &item.Status,
			&item.OriginalFilename, &item.ContentType,
			&item.FileSizeBytes, &item.StorageBackend, &item.StoragePath,
			&metaRaw, &item.CreatedAt, &item.ResolvedAt,
		); err != nil {
			return nil, err
		}
		if metaRaw != nil {
			_ = json.Unmarshal(metaRaw, &item.Metadata)
		}
		if item.Metadata == nil {
			item.Metadata = map[string]any{}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CountPendingImportQueue returns the number of pending items for the user.
func (db *DB) CountPendingImportQueue(ctx context.Context, userID string) (int, error) {
	var count int
	err := db.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM import_queue WHERE user_id = $1 AND status = 'pending'`,
		userID,
	).Scan(&count)
	return count, err
}

// CreateImportQueueItem inserts a new item and returns its generated ID.
func (db *DB) CreateImportQueueItem(ctx context.Context, item ImportQueueItem) (string, error) {
	id := uuid.New().String()

	metaJSON, err := json.Marshal(item.Metadata)
	if err != nil {
		metaJSON = []byte("{}")
	}

	_, err = db.Pool.Exec(ctx, `
		INSERT INTO import_queue
			(id, user_id, queue_type, status, original_filename, content_type,
			 file_size_bytes, storage_backend, storage_path, metadata)
		VALUES ($1, $2, $3, 'pending', $4, $5, $6, $7, $8, $9)
	`, id, item.UserID, item.QueueType, item.OriginalFilename, item.ContentType,
		item.FileSizeBytes, item.StorageBackend, item.StoragePath, metaJSON,
	)
	return id, err
}

// UpdateImportQueueStatus updates the status (and optionally resolved_at) of an item.
// When status is 'dismissed', the corresponding import_log entry (linked via
// metadata->>'queue_id') is flipped from 'queued' to 'skipped' in the same
// transaction so the UI reflects the dismissal immediately.
func (db *DB) UpdateImportQueueStatus(ctx context.Context, id, userID, status string, resolvedAt *time.Time) error {
	if status != "dismissed" {
		_, err := db.Pool.Exec(ctx, `
			UPDATE import_queue
			SET status = $1, resolved_at = $2
			WHERE id = $3 AND user_id = $4
		`, status, resolvedAt, id, userID)
		return err
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("dismiss queue: begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := ignoreQueuedPhoto(ctx, tx, id, userID); err != nil {
		return fmt.Errorf("dismiss queue: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE import_queue
		SET status = $1, resolved_at = $2
		WHERE id = $3 AND user_id = $4`,
		status, resolvedAt, id, userID,
	); err != nil {
		return fmt.Errorf("dismiss queue: update queue: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE import_log
		SET status = 'skipped', updated_at = NOW()
		WHERE user_id = $1
		  AND status = 'queued'
		  AND metadata->>'queue_id' = $2`,
		userID, id,
	); err != nil {
		return fmt.Errorf("dismiss queue: update log: %w", err)
	}

	return tx.Commit(ctx)
}

// DeleteImportQueueItem hard-deletes an item (dismiss). Imports do not ask
// about a discarded photo again.
func (db *DB) DeleteImportQueueItem(ctx context.Context, id, userID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete queue: begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := ignoreQueuedPhoto(ctx, tx, id, userID); err != nil {
		return fmt.Errorf("delete queue: %w", err)
	}
	// The item before its log entry, in the same order as an assignment.
	if _, err := tx.Exec(ctx,
		`DELETE FROM import_queue WHERE id = $1 AND user_id = $2`,
		id, userID,
	); err != nil {
		return fmt.Errorf("delete queue: delete item: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE import_log
		SET status = 'skipped', updated_at = NOW()
		WHERE user_id = $1
		  AND status = 'queued'
		  AND metadata->>'queue_id' = $2`,
		userID, id,
	); err != nil {
		return fmt.Errorf("delete queue: update log: %w", err)
	}

	return tx.Commit(ctx)
}

// GetImportQueueItem returns a single item by ID for the given user.
func (db *DB) GetImportQueueItem(ctx context.Context, id, userID string) (*ImportQueueItem, error) {
	var item ImportQueueItem
	var metaRaw []byte
	err := db.Pool.QueryRow(ctx, `
		SELECT id, user_id, queue_type, status, original_filename, content_type,
		       file_size_bytes, storage_backend, storage_path, metadata, created_at, resolved_at
		FROM import_queue
		WHERE id = $1 AND user_id = $2
	`, id, userID).Scan(
		&item.ID, &item.UserID, &item.QueueType, &item.Status,
		&item.OriginalFilename, &item.ContentType,
		&item.FileSizeBytes, &item.StorageBackend, &item.StoragePath,
		&metaRaw, &item.CreatedAt, &item.ResolvedAt,
	)
	if err != nil {
		return nil, err
	}
	if metaRaw != nil {
		_ = json.Unmarshal(metaRaw, &item.Metadata)
	}
	if item.Metadata == nil {
		item.Metadata = map[string]any{}
	}
	return &item, nil
}

// FindActivitiesCoveringTime returns activities whose time window contains ts.
func (db *DB) FindActivitiesCoveringTime(ctx context.Context, userID string, ts time.Time) ([]ActivityTimeMatch, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id,
		       `+activityTitleSQL+` AS title,
		       a.started_at, a.ended_at
		FROM activities a
		WHERE a.user_id = $1
		  AND a.started_at <= $2
		  AND a.ended_at >= $2
		ORDER BY a.started_at DESC
		LIMIT 10
	`, userID, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ActivityTimeMatch
	for rows.Next() {
		var m ActivityTimeMatch
		if err := rows.Scan(&m.ID, &m.Title, &m.StartedAt, &m.EndedAt); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

// ActivityTimeMatch is a lightweight activity record used for time-based matching.
type ActivityTimeMatch struct {
	ID        string     `json:"id"`
	Title     *string    `json:"title,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// ResolveImportQueueItem marks a queue item as resolved AND flips the
// corresponding import_log entry (linked via metadata->>'queue_id') from
// 'queued' to 'completed'. Both updates run in one transaction so the UI
// doesn't show a stale "In Queue" badge after manual assignment.
// activityID may be empty (e.g. resolving without an activity assignment);
// when non-empty it is written to the import_log.activity_id column.
func (db *DB) ResolveImportQueueItem(ctx context.Context, id, userID, activityID string) error {
	return db.resolveImportQueueItem(ctx, id, userID, activityID, false, false)
}

// ErrPhotoImportQueueNotPending means an assignment no longer has a pending photo to resolve.
var ErrPhotoImportQueueNotPending = errors.New("photo queue item is no longer pending")

// PhotoQueueTypes are the queue types of a photo that waits for an activity:
// uploaded without a capture time, uploaded without exactly one matching
// activity, and imported without an activity.
var PhotoQueueTypes = []string{"image_no_exif", "image_ambiguous", "image_no_match"}

// ResolvePendingPhotoImportQueueItem acknowledges exactly one pending unmatched photo.
// A missing or already handled item leaves both the queue and its import log untouched.
// notStored means Skadia kept a nearly identical photo instead of this file;
// imports then do not ask about the file again.
func (db *DB) ResolvePendingPhotoImportQueueItem(ctx context.Context, id, userID, activityID string, notStored bool) error {
	return db.resolveImportQueueItem(ctx, id, userID, activityID, true, notStored)
}

func (db *DB) resolveImportQueueItem(ctx context.Context, id, userID, activityID string, pendingPhotoOnly, ignorePhoto bool) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("resolve queue: begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if ignorePhoto {
		if err := ignoreQueuedPhoto(ctx, tx, id, userID); err != nil {
			return fmt.Errorf("resolve queue: %w", err)
		}
	}
	query := `
		UPDATE import_queue
		SET status = 'resolved', resolved_at = NOW()
		WHERE id = $1 AND user_id = $2`
	args := []any{id, userID}
	if pendingPhotoOnly {
		query += ` AND queue_type = ANY($3) AND status = 'pending'`
		args = append(args, PhotoQueueTypes)
	}
	updated, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("resolve queue: update queue: %w", err)
	}
	if pendingPhotoOnly && updated.RowsAffected() != 1 {
		return ErrPhotoImportQueueNotPending
	}

	var actPtr *string
	if activityID != "" {
		actPtr = &activityID
	}
	if _, err := tx.Exec(ctx, `
		UPDATE import_log
		SET status = 'completed', activity_id = COALESCE($3, activity_id), updated_at = NOW()
		WHERE user_id = $1
		  AND status = 'queued'
		  AND metadata->>'queue_id' = $2`,
		userID, id, actPtr,
	); err != nil {
		return fmt.Errorf("resolve queue: update log: %w", err)
	}

	return tx.Commit(ctx)
}

// resolveImportQueueByActivity resolves the pending sport questions of the activity
// and returns their number. Call with the activity already locked when changing its
// sport in a transaction.
func resolveImportQueueByActivity(ctx context.Context, q Querier, userID, activityID string) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE import_queue
		SET status = 'resolved', resolved_at = NOW()
		WHERE `+pendingSportQuestionSQL, userID, activityID)
	return tag.RowsAffected(), err
}
