package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytitle"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// InsertImportLog inserts a new import_log entry and returns the generated ID.
func (db *DB) InsertImportLog(ctx context.Context, entry model.ImportLogEntry) (string, error) {
	if privateHistory(entry.SourcePlatform) {
		entry.Filename = ""
	}
	if entry.SkipReason != nil {
		entry.SkipReason = new(importdiag.SkipReason(*entry.SkipReason))
	}
	var startedAt *string
	if entry.StartedAt != nil {
		startedAt = new(historyTime(*entry.StartedAt))
	}
	var id string
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO import_log
			(user_id, source_platform, filename, file_hash, file_size_bytes,
			 status, activity_id, error_msg, duration_ms, metadata, batch_id, skip_reason,
			 import_type)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9,
			CASE WHEN $14::text IS NULL THEN $10::jsonb
			     ELSE COALESCE($10::jsonb, '{}'::jsonb) || jsonb_build_object('started_at', $14::text) END,
			$11, $12, $13)
		RETURNING id`,
		entry.UserID, entry.SourcePlatform, entry.Filename, entry.FileHash,
		entry.FileSizeBytes, entry.Status, entry.ActivityID, importdiag.HistoryReason(entry.ErrorMsg),
		entry.DurationMs, entry.Metadata, entry.BatchID, entry.SkipReason,
		entry.ImportType, startedAt,
	).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("insert import log: %w", err)
	}
	return id, nil
}

// UpdateImportLogStatus updates the status and related fields of an import_log entry.
func (db *DB) UpdateImportLogStatus(ctx context.Context, id, status string, errorMsg *string, activityID *string, durationMs *int) error {
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log
		SET status = $2, error_msg = $3, activity_id = $4, duration_ms = $5
		WHERE id = $1`,
		id, status, importdiag.HistoryReason(errorMsg), activityID, durationMs,
	)
	if err != nil {
		return fmt.Errorf("update import log status: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("update import log status: row %s not found", id)
	}
	return nil
}

// UpdateImportLogFileHash writes a computed file hash back to the DB.
func (db *DB) UpdateImportLogFileHash(ctx context.Context, id, fileHash string) error {
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log SET file_hash = $2 WHERE id = $1`,
		id, fileHash,
	)
	if err != nil {
		return fmt.Errorf("update import log file_hash: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("update import log file_hash: row %s not found", id)
	}
	return nil
}

// UpdateImportLogSkipReason sets the skip_reason field of an import_log entry.
func (db *DB) UpdateImportLogSkipReason(ctx context.Context, id, skipReason string) error {
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log SET skip_reason = $2 WHERE id = $1`,
		id, importdiag.SkipReason(skipReason),
	)
	if err != nil {
		return fmt.Errorf("update import log skip_reason: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("update import log skip_reason: row %s not found", id)
	}
	return nil
}

// UpdateImportLogMetadata sets the metadata field of an import_log entry.
func (db *DB) UpdateImportLogMetadata(ctx context.Context, id string, metadata []byte) error {
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log SET metadata = $2 WHERE id = $1`,
		id, metadata,
	)
	if err != nil {
		return fmt.Errorf("update import log metadata: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("update import log metadata: row %s not found", id)
	}
	return nil
}

func (db *DB) CompleteDocumentImportLog(ctx context.Context, userID, docID, fileID string, success bool, markdownStatus string) error {
	if userID == "" || docID == "" {
		return nil
	}
	status := "completed"
	stepStatus := "completed"
	var errorMsg *string
	if !success {
		status = "error"
		stepStatus = "failed"
		msg := "document processing failed"
		errorMsg = &msg
	}
	if markdownStatus != "" && markdownStatus != "completed" && markdownStatus != "failed" && markdownStatus != "skipped" {
		markdownStatus = ""
	}
	result, err := db.Pool.Exec(ctx, `
			UPDATE import_log AS l
			SET status = $4,
			    error_msg = $5,
			    duration_ms = GREATEST(0, (EXTRACT(EPOCH FROM (NOW() - l.created_at)) * 1000)::int),
			    metadata = COALESCE(l.metadata, '{}'::jsonb) || jsonb_build_object(
			      'document_processed', jsonb_build_object('success', $3::boolean, 'file_id', NULLIF($2, ''), 'markdown_status', NULLIF($8, '')),
			      'steps', COALESCE((
			        SELECT jsonb_agg(
			          CASE
			            WHEN step->>'key' = 'markdown' AND $8 <> '' THEN jsonb_set(step, '{status}', to_jsonb($8::text), true)
			            WHEN step->>'status' = 'pending' THEN jsonb_set(step, '{status}', to_jsonb($6::text), true)
			            ELSE step
			          END ORDER BY ordinality
			        )
			        FROM jsonb_array_elements(COALESCE(l.metadata->'steps', '[]'::jsonb)) WITH ORDINALITY AS s(step, ordinality)
			      ), '[]'::jsonb)
			    )
			WHERE l.user_id = $7
			  AND l.import_type = 'document'
			  AND l.status IN ('pending', 'processing')
			  AND l.metadata->>'target_id' = $1
			  AND ($2 = '' OR l.metadata->>'file_id' = $2)`,
		docID, fileID, success, status, errorMsg, stepStatus, userID, markdownStatus,
	)
	if err != nil {
		return fmt.Errorf("complete document import log: %w", err)
	}
	if result.RowsAffected() == 0 {
		return nil
	}
	return nil
}

func (db *DB) SetQueuedDocumentImportProcessing(ctx context.Context, userID, queueID string, metadata json.RawMessage) error {
	if userID == "" || queueID == "" {
		return nil
	}
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log
		SET status = 'processing',
		    error_msg = NULL,
		    metadata = COALESCE(metadata, '{}'::jsonb) || $3::jsonb
		WHERE user_id = $1
		  AND metadata->>'queue_id' = $2
		  AND status IN ('queued', 'completed')`,
		userID, queueID, metadata,
	)
	if err != nil {
		return fmt.Errorf("set queued document import processing: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("set queued document import processing: queue row %s not found", queueID)
	}
	return nil
}

func (db *DB) SetQueuedDocumentImportError(ctx context.Context, userID, queueID string, errMsg string) error {
	if userID == "" || queueID == "" {
		return nil
	}
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log
		SET status = 'error',
		    error_msg = $3
		WHERE user_id = $1
		  AND metadata->>'queue_id' = $2
		  AND status IN ('queued', 'completed', 'processing')`,
		userID, queueID, importdiag.HistoryReason(&errMsg),
	)
	if err != nil {
		return fmt.Errorf("set queued document import error: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("set queued document import error: queue row %s not found", queueID)
	}
	return nil
}

// ListImportLog returns paginated import_log entries for a user, with optional filters.
// importType: "" = no filter; "unknown" = import_type IS NULL; other = import_type = value.
// Returns (entries, total, error).
func (db *DB) ListImportLog(ctx context.Context, userID string, statusFilter []string, sourcePlatform string, importType string, limit, offset int) ([]model.ImportLogEntry, int, error) {
	args := []any{userID}
	paramIdx := 2

	whereClause := "WHERE l.user_id = $1"

	if len(statusFilter) > 0 {
		whereClause += " AND l.status IN (" + sqlParameters(paramIdx, len(statusFilter)) + ")"
		for _, s := range statusFilter {
			args = append(args, s)
		}
		paramIdx += len(statusFilter)
	}

	if sourcePlatform != "" {
		whereClause += fmt.Sprintf(" AND l.source_platform = $%d", paramIdx)
		args = append(args, sourcePlatform)
		paramIdx++
	}

	if importType == "unknown" {
		whereClause += " AND l.import_type IS NULL"
	} else if importType != "" {
		whereClause += fmt.Sprintf(" AND l.import_type = $%d", paramIdx)
		args = append(args, importType)
		paramIdx++
	}

	var total int
	countSQL := "SELECT COUNT(*) FROM import_log l " + whereClause
	if err := db.Pool.QueryRow(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count import log: %w", err)
	}

	dataSQL := fmt.Sprintf(`
		SELECT l.id, l.user_id, l.source_platform, l.filename, l.file_hash, l.file_size_bytes,
		       l.status, l.activity_id, l.error_msg, l.duration_ms, l.metadata,
		       l.batch_id, l.skip_reason, l.import_type, l.created_at, l.updated_at,
		       CASE WHEN a.id IS NULL THEN '' ELSE %s END, a.started_at, NULLIF(a.timezone, '')
		FROM import_log l
		LEFT JOIN activities a ON a.id = l.activity_id AND a.user_id = l.user_id
		%s
		ORDER BY l.created_at DESC
		LIMIT $%d OFFSET $%d`,
		activitytitle.DisplayTitleSQLWithPublicSettings("a"), whereClause, paramIdx, paramIdx+1,
	)
	args = append(args, limit, offset)

	rows, err := db.Pool.Query(ctx, dataSQL, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list import log: %w", err)
	}
	defer rows.Close()

	entries := make([]model.ImportLogEntry, 0)
	for rows.Next() {
		var entry model.ImportLogEntry
		var metaBytes []byte
		if err := rows.Scan(
			&entry.ID, &entry.UserID, &entry.SourcePlatform, &entry.Filename,
			&entry.FileHash, &entry.FileSizeBytes, &entry.Status, &entry.ActivityID,
			&entry.ErrorMsg, &entry.DurationMs, &metaBytes, &entry.BatchID,
			&entry.SkipReason, &entry.ImportType, &entry.CreatedAt, &entry.UpdatedAt,
			&entry.ActivityTitle, &entry.StartedAt, &entry.Timezone,
		); err != nil {
			return nil, 0, fmt.Errorf("scan import log: %w", err)
		}
		entry.ErrorMsg = importdiag.HistoryReason(entry.ErrorMsg)
		if entry.SkipReason != nil {
			entry.SkipReason = new(importdiag.SkipReason(*entry.SkipReason))
		}
		if metaBytes != nil {
			entry.Metadata = json.RawMessage(metaBytes)
		}
		if entry.StartedAt == nil {
			entry.StartedAt = historyStart(metaBytes)
		}
		if privateHistory(entry.SourcePlatform) {
			entry.Filename = ""
			entry.UserID = ""
			entry.FileHash = nil
			entry.BatchID = nil
			entry.Metadata = historySteps(metaBytes)
			if entry.ImportType != nil && !model.IsValidImportType(*entry.ImportType) {
				entry.ImportType = nil
			}
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list import log rows: %w", err)
	}
	return entries, total, nil
}

// CleanupStaleProcessing marks timed-out 'processing' entries as 'error'.
// Returns the number of rows affected.
func (db *DB) CleanupStaleProcessing(ctx context.Context, olderThan time.Duration) (int, error) {
	cutoff := time.Now().Add(-olderThan)
	result, err := db.Pool.Exec(ctx, `
		UPDATE import_log
		SET status = 'error',
		    error_msg = 'timeout'
		WHERE status = 'processing' AND updated_at < $1`,
		cutoff,
	)
	if err != nil {
		return 0, fmt.Errorf("cleanup stale processing: %w", err)
	}
	return int(result.RowsAffected()), nil
}

// historyStart returns when the recording of an entry began, nil if that was not
// noted.
func historyStart(raw []byte) *time.Time {
	var metadata struct {
		StartedAt *time.Time `json:"started_at"`
	}
	if json.Unmarshal(raw, &metadata) != nil {
		return nil
	}
	return metadata.StartedAt
}

// historyTime is how the history stores when a recording began.
func historyTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func privateHistory(platform string) bool {
	switch platform {
	case "garmin", "strava", "upload", "hotfolder", "url", "agent":
		return true
	}
	return false
}

// Queue, document and deduplication links are internal. Expose only the
// progress fields used by the history view, including for legacy entries.
func historySteps(raw []byte) json.RawMessage {
	type step struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	var metadata struct {
		Steps    []step `json:"steps,omitempty"`
		DataType string `json:"data_type,omitempty"`
	}
	if json.Unmarshal(raw, &metadata) != nil {
		return nil
	}
	if metadata.DataType != "monitoring" {
		metadata.DataType = ""
	}
	safe := metadata.Steps[:0]
	for _, v := range metadata.Steps {
		switch v.Key {
		case "upload", "text_extraction", "markdown":
		default:
			continue
		}
		switch v.Status {
		case "pending", "processing", "completed", "skipped", "failed":
		default:
			continue
		}
		safe = append(safe, v)
	}
	if len(safe) == 0 && metadata.DataType == "" {
		return nil
	}
	metadata.Steps = safe
	data, _ := json.Marshal(metadata)
	return data
}
