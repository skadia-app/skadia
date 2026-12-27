package shadowfs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const fileRecordColumns = `id, user_id, file_type, storage_backend, storage_path, content_type,
		file_name, size_bytes, file_hash, parent_type, parent_id, has_sidecar,
		is_renaming, status, replaced_by, created_at, updated_at`

func scanFileRecord(row pgx.Row) (FileRecord, error) {
	var r FileRecord
	err := row.Scan(&r.ID, &r.UserID, &r.FileType, &r.StorageBackend, &r.StoragePath,
		&r.ContentType, &r.FileName, &r.SizeBytes, &r.FileHash, &r.ParentType, &r.ParentID,
		&r.HasSidecar, &r.IsRenaming, &r.Status, &r.ReplacedBy, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

// findContent returns the oldest active file of the entry's user and type with
// this content, or pgx.ErrNoRows.
func findContent(ctx context.Context, q database.Querier, entry FileEntry, hash string) (FileRecord, error) {
	rec, err := scanFileRecord(q.QueryRow(ctx, `SELECT `+fileRecordColumns+` FROM user_files
		WHERE user_id = $1 AND file_type = $2 AND file_hash = $3 AND status = 'active'
		  AND (file_type <> 'activity' OR
		       (parent_type IS NOT DISTINCT FROM $4 AND parent_id IS NOT DISTINCT FROM $5))
		ORDER BY created_at, id LIMIT 1`, entry.UserID, entry.FileType, hash, entry.ParentType, entry.ParentID))
	rec.Reused = err == nil
	return rec, err
}

// listRecords queries user_files from the DB. Used by both backends.
func listRecords(ctx context.Context, pool *pgxpool.Pool, userID string, fileType *string) ([]FileRecord, error) {
	query := `SELECT ` + fileRecordColumns + ` FROM user_files WHERE user_id = $1 AND ` + AvailableFileSQL
	args := []any{userID}
	if fileType != nil {
		query += " AND file_type = $2"
		args = append(args, *fileType)
	}
	query += " ORDER BY created_at DESC"

	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []FileRecord
	for rows.Next() {
		r, err := scanFileRecord(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, rows.Err()
}

// diskUsage sums size_bytes from active user_files only. Used by both backends.
// Archived and purging files are excluded from quota accounting.
func diskUsage(ctx context.Context, q database.Querier, userID string) (int64, error) {
	var total int64
	err := q.QueryRow(ctx,
		`SELECT COALESCE(SUM(size_bytes), 0) FROM user_files
		 WHERE user_id = $1 AND status = 'active'
		 AND file_type NOT IN ('thumb', 'preview')`, userID).Scan(&total)
	return total, err
}
