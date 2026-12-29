package auth

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// isValidImportPath validates that a file path from DB metadata points to
// a legitimate import temp file. Defense-in-depth against DB manipulation.
func isValidImportPath(path string) bool {
	cleaned := filepath.Clean(path)
	return strings.HasPrefix(cleaned, os.TempDir()) && strings.Contains(filepath.Base(cleaned), "skadia-import-")
}

type importCleanupJob struct{ ID, UserID string }

func (h *Handler) cleanupImportJobs(ctx context.Context, query string, cleanup func(context.Context, string, string) error) error {
	rows, err := h.DB.Pool.Query(ctx, query)
	if err != nil {
		return transferDBError("select import cleanup jobs failed", "", err)
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[importCleanupJob])
	if err != nil {
		return transferDBError("read import cleanup jobs failed", "", err)
	}
	var errs []error
	for _, j := range jobs {
		if h.ArtifactStore == nil {
			continue
		}
		if err := cleanup(ctx, j.ID, j.UserID); err != nil {
			slog.Warn("import cleanup pending", "job_id", j.ID, "reason", storagecleanup.Reason(err))
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (h *Handler) removeImportFiles(ctx context.Context, jobID, userID string) error {
	return gdprartifacts.CleanupUpload(ctx, h.ArtifactStore, gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID})
}

func (h *Handler) releaseImportFiles(ctx context.Context, jobID, userID string) error {
	prefix := gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID}
	if err := gdprartifacts.CleanupJob(ctx, h.ArtifactStore, prefix); err != nil {
		return err
	}
	if err := h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0); err != nil {
		return transferDBError("release import reservation failed", jobID, err)
	}
	return nil
}

func (h *Handler) finishImportCleanup(jobID, userID string) {
	if err := h.releaseImportFiles(context.Background(), jobID, userID); err != nil {
		slog.Warn("import cleanup pending", "job_id", jobID, "reason", err)
	}
}

// cleanupStaleImportJobs is the import part of RunGDPRArtifactMaintenance
// (database and object-store work only; local temp files belong to
// RunLocalTransferFileCleanup on the instance that wrote them):
//
//  1. STALE: queued/running jobs (and uploads without multipart state) that
//     have not made progress in >30 min and whose owner is gone (no worker
//     id or no live worker, see staleTransferOwnerGoneSQL) are marked as
//     failed; their staged objects are deleted.
//  2. EXPIRED: completed/failed jobs older than 25 hours lose their legacy
//     file_path when no live instance owns the file, and their staged
//     objects.
//  3. Expired multipart uploads and failed imports without metadata release
//     their storage.
func (h *Handler) cleanupStaleImportJobs(ctx context.Context) error {
	pool := h.DB.Pool
	var errs []error

	// Class 1: stale running/queued
	// Claim stale jobs before removing files, so only rows that actually
	// transitioned to failed are cleaned up.
	errs = append(errs, h.cleanupImportJobs(ctx, `UPDATE background_jobs SET status = 'failed', error = 'stale: pod crash', updated_at = NOW(),
		        metadata = `+dropUnownedFilePathSQL+`
		 WHERE job_type = 'data_import'
		   AND updated_at < NOW() - INTERVAL '30 minutes'
		   AND (
		     status IN ('queued','running')
		     OR (status = 'uploading' AND NOT (COALESCE(metadata, '{}'::jsonb) ? 'import_upload'))
		   )
		   AND `+staleTransferOwnerGoneSQL+` RETURNING id,user_id`, h.releaseImportFiles))

	// Class 2: expired completed/failed jobs whose legacy local file belongs
	// to no live instance. The file itself is removed by the temp dir sweep
	// of RunLocalTransferFileCleanup.
	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = metadata - 'file_path'
		 WHERE job_type = 'data_import' AND status IN ('completed','failed')
		   AND updated_at < NOW() - INTERVAL '25 hours'
		   AND metadata->>'file_path' IS NOT NULL
		   AND `+fileOwnerGoneSQL); err != nil {
		errs = append(errs, transferDBError("clear expired file paths failed", "", err))
	}

	errs = append(errs, h.cleanupImportJobs(ctx, `SELECT id, user_id
		 FROM background_jobs
		 WHERE job_type = 'data_import'
		   AND status IN ('completed','failed')
		   AND metadata ? 'artifact'
		   AND updated_at < NOW() - INTERVAL '25 hours'`, h.expireImportFiles))
	errs = append(errs, h.cleanupImportJobs(ctx, `
		SELECT id, user_id
		FROM background_jobs
		WHERE job_type = 'data_import'
		  AND status = 'uploading'
		  AND (metadata #>> '{import_upload,expires_at}')::timestamptz <= clock_timestamp()`, h.cleanupExpiredImportUpload))
	errs = append(errs, h.cleanupFailedImportArtifactsWithoutMetadata(ctx))
	return errors.Join(errs...)
}

func (h *Handler) expireImportFiles(ctx context.Context, jobID, userID string) error {
	if err := h.releaseImportFiles(ctx, jobID, userID); err != nil {
		return err
	}
	// Keep the retention clock unchanged when retiring the reference.
	if _, err := h.DB.Pool.Exec(ctx, `UPDATE background_jobs
 SET metadata = (metadata - 'artifact') || jsonb_build_object('artifact_expired_at', to_jsonb(NOW())),
 updated_at=updated_at WHERE id=$1 AND user_id=$2 AND job_type='data_import'`, jobID, userID); err != nil {
		return transferDBError("clear expired import metadata failed", jobID, err)
	}
	return nil
}

// cleanupExpiredImportUpload rechecks ownership of the uploading state before
// deleting staged objects. Starting an import and expiring it serialize on the
// same job row, so a previously selected job cannot lose its running input.
func (h *Handler) cleanupExpiredImportUpload(ctx context.Context, jobID, userID string) error {
	if h.ArtifactStore == nil {
		return nil
	}
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return transferDBError("expire import upload failed", jobID, err)
	}
	defer tx.Rollback(ctx)
	var lockedJobID string
	err = tx.QueryRow(ctx, `
		SELECT id FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		  AND (metadata #>> '{import_upload,expires_at}')::timestamptz <= clock_timestamp()
		FOR UPDATE`, jobID, userID).Scan(&lockedJobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return transferDBError("expire import upload failed", jobID, err)
	}
	if err := h.removeImportFiles(ctx, jobID, userID); err != nil {
		return err
	}
	// Release only after deletion, retaining the shared pending-cleanup guard.
	if _, err := tx.Exec(ctx, `
		UPDATE gdpr_artifact_reservations r
		SET committed_bytes = 0, released_at = COALESCE(r.released_at, NOW()), updated_at = NOW()
		FROM background_jobs j
		WHERE r.job_id = $1 AND r.user_id = $2 AND j.id = r.job_id
		  AND NOT (COALESCE(j.metadata, '{}'::jsonb) ? 'pending_artifact_cleanup')`, jobID, userID); err != nil {
		return transferDBError("expire import upload failed", jobID, err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'failed', error = 'upload_expired', finished_at = NOW(), updated_at = NOW(),
		    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{import_upload,state}', to_jsonb('expired'::text), true)
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'`, jobID, userID); err != nil {
		return transferDBError("expire import upload failed", jobID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return transferDBError("commit import cleanup failed", jobID, err)
	}
	return nil
}

func (h *Handler) cleanupFailedImportArtifactsWithoutMetadata(ctx context.Context) error {
	return h.cleanupImportJobs(ctx, `
		SELECT j.id::text, j.user_id::text
		FROM background_jobs j
		WHERE j.job_type = 'data_import'
		  AND j.status = 'failed'
		  AND NOT (COALESCE(j.metadata, '{}'::jsonb) ? 'artifact')
		  AND EXISTS (
		    SELECT 1
		    FROM gdpr_artifact_reservations r
		    WHERE r.job_id = j.id::uuid
		      AND r.user_id = j.user_id::uuid
		      AND r.released_at IS NULL
		  )`, h.releaseImportFiles)
}
