package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

// isValidImportPath validates that a file path from DB metadata points to
// a legitimate import temp file. Defense-in-depth against DB manipulation.
func isValidImportPath(path string) bool {
	cleaned := filepath.Clean(path)
	return strings.HasPrefix(cleaned, os.TempDir()) && strings.Contains(filepath.Base(cleaned), "skadia-import-")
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
	staleRows, err := pool.Query(ctx,
		`SELECT id, user_id FROM background_jobs
		 WHERE job_type = 'data_import'
		   AND updated_at < NOW() - INTERVAL '30 minutes'
		   AND (
		     status IN ('queued','running')
		     OR (status = 'uploading' AND NOT (COALESCE(metadata, '{}'::jsonb) ? 'import_upload'))
		   )
		   AND `+staleTransferOwnerGoneSQL)
	if err != nil {
		errs = append(errs, fmt.Errorf("data import cleanup: query stale jobs: %w", err))
	} else {
		type staleImport struct{ id, userID string }
		var staleImports []staleImport
		for staleRows.Next() {
			var e staleImport
			if staleRows.Scan(&e.id, &e.userID) == nil {
				staleImports = append(staleImports, e)
			}
		}
		staleRows.Close()
		for _, e := range staleImports {
			if h.ArtifactStore == nil {
				continue
			}
			h.abortIncompleteArtifactUploads(ctx, "import", e.userID, e.id)
			if err := h.ArtifactStore.DeletePrefix(ctx, gdprartifacts.ArtifactPrefix{Kind: "import", UserID: e.userID, JobID: e.id}); err != nil {
				slog.Warn("data import cleanup: delete stale import artifacts failed", "job_id", e.id, "error", err)
				continue
			}
			_ = h.releaseGDPRArtifactCapacity(ctx, e.id, e.userID, 0)
		}
	}

	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', error = 'stale: pod crash', updated_at = NOW(),
		        metadata = `+dropUnownedFilePathSQL+`
		 WHERE job_type = 'data_import'
		   AND updated_at < NOW() - INTERVAL '30 minutes'
		   AND (
		     status IN ('queued','running')
		     OR (status = 'uploading' AND NOT (COALESCE(metadata, '{}'::jsonb) ? 'import_upload'))
		   )
		   AND `+staleTransferOwnerGoneSQL); err != nil {
		errs = append(errs, fmt.Errorf("data import cleanup: update stale jobs: %w", err))
	}

	// Class 2: expired completed/failed jobs whose legacy local file belongs
	// to no live instance. The file itself is removed by the temp dir sweep
	// of RunLocalTransferFileCleanup.
	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = metadata - 'file_path'
		 WHERE job_type = 'data_import' AND status IN ('completed','failed')
		   AND updated_at < NOW() - INTERVAL '25 hours'
		   AND metadata->>'file_path' IS NOT NULL
		   AND `+fileOwnerGoneSQL); err != nil {
		errs = append(errs, fmt.Errorf("data import cleanup: clear expired file paths: %w", err))
	}

	expiredArtifactRows, err := pool.Query(ctx,
		`SELECT id, user_id
		 FROM background_jobs
		 WHERE job_type = 'data_import'
		   AND status IN ('completed','failed')
		   AND metadata ? 'artifact'
		   AND updated_at < NOW() - INTERVAL '25 hours'`)
	if err != nil {
		errs = append(errs, fmt.Errorf("data import cleanup: query expired artifact jobs: %w", err))
	} else {
		type expiredArtifact struct{ id, userID string }
		var artifactJobs []expiredArtifact
		for expiredArtifactRows.Next() {
			var e expiredArtifact
			if err := expiredArtifactRows.Scan(&e.id, &e.userID); err == nil {
				artifactJobs = append(artifactJobs, e)
			}
		}
		expiredArtifactRows.Close()
		for _, e := range artifactJobs {
			if h.ArtifactStore == nil {
				continue
			}
			h.abortIncompleteArtifactUploads(ctx, "import", e.userID, e.id)
			if err := h.ArtifactStore.DeletePrefix(ctx, gdprartifacts.ArtifactPrefix{Kind: "import", UserID: e.userID, JobID: e.id}); err != nil {
				slog.Warn("data import cleanup: delete expired import artifacts failed", "job_id", e.id, "error", err)
				continue
			}
			if err := h.releaseGDPRArtifactCapacity(ctx, e.id, e.userID, 0); err != nil {
				slog.Warn("data import cleanup: release expired import reservation failed", "job_id", e.id, "error", err)
				continue
			}
			// The staged objects are gone: drop the artifact reference so this
			// sweep does not revisit the job and finished-job retention can
			// expire it. updated_at stays unchanged, as for expired exports.
			if _, err := pool.Exec(ctx, `
				UPDATE background_jobs
				SET metadata = (metadata - 'artifact')
				        || jsonb_build_object('artifact_expired_at', to_jsonb(NOW())),
				    updated_at = updated_at
				WHERE id = $1 AND job_type = 'data_import'`, e.id); err != nil {
				slog.Warn("data import cleanup: clear expired import artifact metadata failed", "job_id", e.id, "error", err)
			}
		}
	}

	expiredUploads, err := pool.Query(ctx, `
		SELECT id, user_id
		FROM background_jobs
		WHERE job_type = 'data_import'
		  AND status = 'uploading'
		  AND (metadata #>> '{import_upload,expires_at}')::timestamptz <= clock_timestamp()`)
	if err != nil {
		errs = append(errs, fmt.Errorf("data import cleanup: query expired multipart uploads: %w", err))
		return errors.Join(errs...)
	}
	type expiredUpload struct{ id, userID string }
	var uploads []expiredUpload
	for expiredUploads.Next() {
		var e expiredUpload
		if err := expiredUploads.Scan(&e.id, &e.userID); err == nil {
			uploads = append(uploads, e)
		}
	}
	expiredUploads.Close()
	for _, e := range uploads {
		if err := h.cleanupExpiredImportUpload(ctx, e.id, e.userID); err != nil {
			errs = append(errs, fmt.Errorf("data import cleanup: expired multipart upload %s: %w", e.id, err))
		}
	}
	h.cleanupFailedImportArtifactsWithoutMetadata(ctx)
	return errors.Join(errs...)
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
		return err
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
		return err
	}
	if aborter, ok := h.ArtifactStore.(gdprartifacts.IncompleteMultipartAborter); ok {
		if err := aborter.AbortIncompleteUploads(ctx, gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID}); err != nil {
			return err
		}
	}
	if err := h.ArtifactStore.DeletePrefix(ctx, gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID}); err != nil {
		return err
	}
	// Release only after deletion, retaining the shared pending-cleanup guard.
	if _, err := tx.Exec(ctx, `
		UPDATE gdpr_artifact_reservations r
		SET committed_bytes = 0, released_at = COALESCE(r.released_at, NOW()), updated_at = NOW()
		FROM background_jobs j
		WHERE r.job_id = $1 AND r.user_id = $2 AND j.id = r.job_id
		  AND NOT (COALESCE(j.metadata, '{}'::jsonb) ? 'pending_artifact_cleanup')`, jobID, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'failed', error = 'upload_expired', finished_at = NOW(), updated_at = NOW(),
		    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{import_upload,state}', to_jsonb('expired'::text), true)
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'`, jobID, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (h *Handler) cleanupFailedImportArtifactsWithoutMetadata(ctx context.Context) {
	if h.ArtifactStore == nil {
		return
	}
	rows, err := h.DB.Pool.Query(ctx, `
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
		  )`)
	if err != nil {
		slog.Warn("data import cleanup: query failed imports without metadata failed", "error", err)
		return
	}
	type failedImport struct{ id, userID string }
	var jobs []failedImport
	for rows.Next() {
		var job failedImport
		if err := rows.Scan(&job.id, &job.userID); err == nil {
			jobs = append(jobs, job)
		}
	}
	rows.Close()
	for _, job := range jobs {
		h.abortIncompleteArtifactUploads(ctx, "import", job.userID, job.id)
		if err := h.ArtifactStore.DeletePrefix(ctx, gdprartifacts.ArtifactPrefix{Kind: "import", UserID: job.userID, JobID: job.id}); err != nil {
			slog.Warn("data import cleanup: delete failed import prefix without metadata failed", "job_id", job.id, "error", err)
			continue
		}
		if err := h.releaseGDPRArtifactCapacity(ctx, job.id, job.userID, 0); err != nil {
			slog.Warn("data import cleanup: release failed import reservation without metadata failed", "job_id", job.id, "error", err)
		}
	}
}
