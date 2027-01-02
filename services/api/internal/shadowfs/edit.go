package shadowfs

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// EditLocation identifies one version. A save keeps the file ID but changes
// the location, so a reader can tell a replaced file from a missing one.
type EditLocation struct {
	ID, Backend, Path string
}

// OwnedEditSidecar ignores inherited references. An edit without a parent
// belongs to the activity only if no other activity points to it.
func OwnedEditSidecar(ctx context.Context, q database.Querier, userID, activityID string) (EditLocation, error) {
	var loc EditLocation
	err := q.QueryRow(ctx, `
		SELECT uf.id, uf.storage_backend, uf.storage_path
		FROM activities a
		JOIN user_files uf ON uf.id = a.sidecar_file_id
		WHERE a.id = $1 AND a.user_id = $2 AND uf.user_id = $2
		  AND uf.file_type = 'edit'
		  AND (uf.parent_type IS NULL OR uf.parent_type = 'activity')
		  AND (uf.parent_id = a.id OR (uf.parent_id IS NULL AND NOT EXISTS (
		      SELECT 1 FROM activities other
		      WHERE other.sidecar_file_id = uf.id AND other.id <> a.id
		  )))`, activityID, userID).Scan(&loc.ID, &loc.Backend, &loc.Path)
	if errors.Is(err, pgx.ErrNoRows) {
		return EditLocation{}, nil
	}
	return loc, err
}

// The partial index reserves the parent even for an archived file. Prefer
// that record over an exclusive legacy link, but retire both locations.
// Take file locks before the registration lock, as local moves do.
func previousEdits(ctx context.Context, q database.Querier, entry FileEntry, lock bool) ([]EditLocation, error) {
	query := `SELECT id, storage_backend, storage_path, parent_id IS NULL, status
		FROM user_files WHERE user_id = $1 AND file_type = 'edit'
		AND (parent_type IS NULL OR parent_type = 'activity')
		AND (parent_id = $2 OR ($3 AND parent_id IS NULL AND id = (
			SELECT sidecar_file_id FROM activities WHERE id = $2 AND user_id = $1
		))) ORDER BY parent_id NULLS LAST`
	if lock {
		query += " FOR UPDATE"
	}
	rows, err := q.Query(ctx, query, entry.UserID, entry.ParentID, entry.LinkActivityEdits)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var old []EditLocation
	var legacy bool
	for rows.Next() {
		var loc EditLocation
		var status string
		if err := rows.Scan(&loc.ID, &loc.Backend, &loc.Path, &legacy, &status); err != nil {
			return nil, err
		}
		if status == "purging" {
			return nil, errors.New("shadowfs: edits are being deleted")
		}
		old = append(old, loc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if legacy {
		// A separate statement sees references added while waiting for the
		// file lock. A shared legacy file belongs to neither activity.
		linked, err := OwnedEditSidecar(ctx, q, entry.UserID, *entry.ParentID)
		if err != nil {
			return nil, err
		}
		if linked != old[len(old)-1] {
			old = old[:len(old)-1]
		}
	}
	return old, nil
}

func retryEditRegistration(ctx context.Context, err error, attempt int) bool {
	// Only server errors that abort the transaction. A lost confirmation
	// can mean that the first attempt already committed this exact path.
	pg, ok := errors.AsType[*pgconn.PgError](err)
	if ok && pg.Code == "23505" && pg.ConstraintName == "idx_user_files_edit_upsert" {
		return attempt < 3
	}
	return database.RetryDeadlock(ctx, err, attempt)
}

func (u *UnifiedShadowFS) registerEdit(ctx context.Context, entry FileEntry, file FileRecord, limit int64) (FileRecord, error) {
	var old []EditLocation
	var rec FileRecord
	var err error
	for attempt := 0; ; attempt++ {
		err = pgx.BeginFunc(ctx, u.pool, func(tx pgx.Tx) error {
			var txErr error
			rec, old, txErr = registerEditTx(ctx, tx, entry, file, limit)
			return txErr
		})
		if !retryEditRegistration(ctx, err, attempt) {
			break
		}
	}
	if err != nil {
		return FileRecord{}, err
	}
	for _, loc := range old {
		if loc.Backend != rec.StorageBackend || loc.Path != rec.StoragePath {
			u.removePreviousEdit(ctx, loc)
		}
	}
	return rec, nil
}

func lockEditOwner(ctx context.Context, tx pgx.Tx, entry FileEntry) error {
	// Once a purge has claimed the user, its files are no longer available,
	// even if they still have active registrations. The lock only keeps the
	// user row from being deleted. A stronger one would wait for every write
	// that invalidates the user's fusion cache, and could deadlock with it.
	var id string
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 AND purge_started_at IS NULL FOR KEY SHARE`, entry.UserID).Scan(&id); err != nil {
		return err
	}
	if !entry.LinkActivityEdits {
		return nil
	}
	return tx.QueryRow(ctx, `SELECT id FROM activities WHERE id = $1 AND user_id = $2 FOR UPDATE`,
		entry.ParentID, entry.UserID).Scan(&id)
}

// The previous locations are only safe to retire after a confirmed commit.
func registerEditTx(ctx context.Context, tx pgx.Tx, entry FileEntry, file FileRecord, limit int64) (FileRecord, []EditLocation, error) {
	if err := lockEditOwner(ctx, tx, entry); err != nil {
		return FileRecord{}, nil, err
	}
	old, err := previousEdits(ctx, tx, entry, true)
	if err != nil {
		return FileRecord{}, nil, err
	}
	if err := lockRegistration(ctx, tx, entry.UserID); err != nil {
		return FileRecord{}, nil, err
	}
	var rec FileRecord
	if len(old) == 0 {
		rec, err = insertFile(ctx, tx, entry, file)
	} else {
		rec, err = scanFileRecord(tx.QueryRow(ctx, `UPDATE user_files SET
			size_bytes = $3, file_hash = $4, content_type = $5, storage_backend = $6,
			storage_path = $7, parent_type = 'activity', parent_id = $8, updated_at = NOW(),
			status = 'active', replaced_by = NULL
			WHERE id = $1 AND user_id = $2 RETURNING `+fileRecordColumns,
			old[0].ID, entry.UserID, file.SizeBytes, file.FileHash, file.ContentType,
			file.StorageBackend, file.StoragePath, entry.ParentID))
	}
	if err != nil {
		return FileRecord{}, nil, err
	}
	if entry.LinkActivityEdits {
		if err := linkActivityEdit(ctx, tx, rec); err != nil {
			return FileRecord{}, nil, err
		}
		if len(old) == 2 {
			if _, err := deleteFileRow(ctx, tx, entry.UserID, old[1].ID); err != nil {
				return FileRecord{}, nil, err
			}
		}
	}
	// The old sizes have already been replaced. No further credit applies.
	return rec, old, checkRegisteredQuota(ctx, tx, entry.UserID, nil, limit)
}

func linkActivityEdit(ctx context.Context, tx pgx.Tx, rec FileRecord) error {
	var linked bool
	err := tx.QueryRow(ctx, `UPDATE activities SET has_edits = true, sidecar_file_id = $1
		WHERE id = $2 AND user_id = $3 RETURNING has_edits AND sidecar_file_id = $1`,
		rec.ID, rec.ParentID, rec.UserID).Scan(&linked)
	if err != nil {
		return err
	}
	if !linked {
		return errors.New("shadowfs: activity did not retain its edit link")
	}
	return nil
}

func (u *UnifiedShadowFS) removePreviousEdit(ctx context.Context, old EditLocation) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	be, err := u.backendFor(old.Backend)
	if err == nil {
		path, ok := libraryPath(u.basePath, old.Path, old.Backend)
		if !ok {
			err = errors.New("invalid registered edit path")
		} else {
			err = be.Delete(ctx, path, u.bucketOpts("edit"))
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "shadowfs: removing previous edits failed", "file_id", old.ID,
			"backend", old.Backend, "reason", importdiag.LogReason(err))
	}
}
