package auth

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// Local transfer files are legacy export and import files under the
// instance's temp dir, recorded in background_jobs.metadata.file_path. A row
// that records such a file also names the instance that wrote it in
// metadata.file_worker_id (the task worker id of that API process), because
// only that instance can delete the file.
const (
	exportTempPrefix = "skadia-export-"
	importTempPrefix = importutil.TempImportDirPrefix

	// localTransferFileMaxAge is how long a transfer file or directory in
	// the temp dir may stay without a row that still needs it (download TTL
	// of 24 h plus one hour).
	localTransferFileMaxAge = 25 * time.Hour
)

// workerAliveSQL is true when the task_workers row named by the expression
// %[1]s has heartbeated within the worker lease (database.WorkerAliveLease,
// the value the scheduler judges liveness by).
var workerAliveSQL = `EXISTS (SELECT 1 FROM task_workers w
	WHERE w.worker_id = %[1]s AND w.heartbeat_at > now() - interval '` +
	strconv.Itoa(int(database.WorkerAliveLease/time.Second)) + ` seconds')`

// staleTransferOwnerGoneSQL narrows the stale-progress rule to rows that no
// live API instance owns: rows without a worker id (written before the
// upgrade, by another process, or not yet running) or whose worker is no
// longer alive. A slow job of a healthy neighbour is never failed.
var staleTransferOwnerGoneSQL = `(background_jobs.worker_id IS NULL OR NOT ` +
	fmt.Sprintf(workerAliveSQL, `background_jobs.worker_id`) + `)`

// fileOwnerGoneSQL is true when the row's local file belongs to no live
// instance: no file_worker_id (rows written before the upgrade) or a worker
// that is no longer alive.
var fileOwnerGoneSQL = `(NULLIF(background_jobs.metadata->>'file_worker_id', '') IS NULL OR NOT ` +
	fmt.Sprintf(workerAliveSQL, `background_jobs.metadata->>'file_worker_id'`) + `)`

// dropUnownedFilePathSQL is the metadata of a row without its file_path when
// no live instance owns the file, else unchanged.
var dropUnownedFilePathSQL = `CASE WHEN background_jobs.metadata ? 'file_path' AND ` + fileOwnerGoneSQL +
	` THEN background_jobs.metadata - 'file_path' ELSE background_jobs.metadata END`

// failStaleExportJobs is the export part of RunGDPRArtifactMaintenance:
//
//  1. STALE: queued/running exports without progress for 30 minutes whose
//     owner is gone are marked as failed.
//  2. EXPIRED: completed/failed exports older than 25 hours lose their
//     legacy file_path when no live instance owns the file.
//
// Local files are left to RunLocalTransferFileCleanup.
func failStaleExportJobs(ctx context.Context, pool *pgxpool.Pool) error {
	var errs []error
	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', error = 'stale: pod crash', updated_at = NOW(),
		        metadata = `+dropUnownedFilePathSQL+`
		 WHERE job_type = 'gdpr_export' AND status IN ('queued','running')
		   AND updated_at < NOW() - INTERVAL '30 minutes'
		   AND `+staleTransferOwnerGoneSQL); err != nil {
		errs = append(errs, transferDBError("gdpr export cleanup: update stale jobs", "", err))
	}
	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = metadata - 'file_path'
		 WHERE job_type = 'gdpr_export' AND status IN ('completed','failed')
		   AND updated_at < NOW() - INTERVAL '25 hours'
		   AND metadata->>'file_path' IS NOT NULL
		   AND `+fileOwnerGoneSQL); err != nil {
		errs = append(errs, transferDBError("gdpr export cleanup: clear expired file paths", "", err))
	}
	return errors.Join(errs...)
}

// RunLocalTransferFileCleanup is the body of the per-instance scheduled job
// maintenance.local_transfer_files. workerID is this process's task worker
// id. It deletes the local export and import files recorded by rows of this
// instance that are stale or expired and clears their file_path, then
// removes export and import files and directories in the temp dir that are
// older than 25 hours (files of an earlier process of the same container).
func (h *Handler) RunLocalTransferFileCleanup(ctx context.Context, workerID string) error {
	if h == nil || h.DB == nil {
		return nil
	}
	return cleanupLocalTransferFiles(ctx, h.DB.Pool, workerID, os.TempDir(), time.Now())
}

func cleanupLocalTransferFiles(ctx context.Context, pool *pgxpool.Pool, workerID, tempDir string, now time.Time) error {
	var errs []error
	if workerID != "" {
		errs = append(errs, cleanupOwnedTransferFiles(ctx, pool, workerID))
	}
	errs = append(errs, sweepTransferTempDir(ctx, tempDir, now.Add(-localTransferFileMaxAge)))
	return errors.Join(errs...)
}

// cleanupOwnedTransferFiles deletes the files of this instance's rows that
// no longer need them: stale running rows, rows failed as stale, and
// finished rows older than 25 hours.
func cleanupOwnedTransferFiles(ctx context.Context, pool *pgxpool.Pool, workerID string) error {
	rows, err := pool.Query(ctx, `
		SELECT id::text, job_type, metadata->>'file_path'
		  FROM background_jobs
		 WHERE job_type IN ('gdpr_export', 'data_import')
		   AND metadata->>'file_worker_id' = $1
		   AND NULLIF(metadata->>'file_path', '') IS NOT NULL
		   AND (
		     (status IN ('queued', 'running') AND updated_at < NOW() - INTERVAL '30 minutes')
		     OR (status = 'failed' AND error = 'stale: pod crash')
		     OR (status IN ('completed', 'failed') AND updated_at < NOW() - INTERVAL '25 hours')
		   )`, workerID)
	if err != nil {
		return fmt.Errorf("local transfer cleanup: query owned files: %w", err)
	}
	type ownedFile struct{ id, jobType, path string }
	var files []ownedFile
	for rows.Next() {
		var f ownedFile
		if err := rows.Scan(&f.id, &f.jobType, &f.path); err == nil {
			files = append(files, f)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("local transfer cleanup: read owned files: %w", err)
	}

	var errs []error
	for _, f := range files {
		valid := (f.jobType == "gdpr_export" && isValidExportPath(f.path)) ||
			(f.jobType == "data_import" && isValidImportPath(f.path))
		if valid {
			if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("local transfer cleanup: remove file failed", "job_id", f.id, "reason", importdiag.LogReason(err))
				continue
			}
		}
		if _, err := pool.Exec(ctx,
			`UPDATE background_jobs SET metadata = metadata - 'file_path'
			 WHERE id = $1 AND metadata->>'file_worker_id' = $2`, f.id, workerID); err != nil {
			errs = append(errs, fmt.Errorf("local transfer cleanup: clear file_path of %s: %w", f.id, err))
		}
	}
	return errors.Join(errs...)
}

// sweepTransferTempDir removes export and import files and directories
// directly in tempDir that were last modified before cutoff.
func sweepTransferTempDir(ctx context.Context, tempDir string, cutoff time.Time) error {
	parent, err := os.OpenRoot(tempDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("local transfer cleanup: open temp dir: %w", err)
	}
	defer parent.Close()
	dir, err := parent.Open(".")
	if err != nil {
		return fmt.Errorf("local transfer cleanup: open temp entries: %w", err)
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("local transfer cleanup: read temp dir: %w", err)
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := e.Name()
		if !strings.HasPrefix(name, exportTempPrefix) && !strings.HasPrefix(name, importTempPrefix) {
			continue
		}
		info, err := parent.Lstat(name)
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if info.IsDir() && strings.HasPrefix(name, importTempPrefix) {
			err = importutil.RemoveAbandonedImportDir(parent, name, info)
			if errors.Is(err, importutil.ErrUploadDirUnavailable) {
				continue
			}
			if errors.Is(err, importutil.ErrImportLockUnavailable) {
				slog.Warn("local transfer cleanup: cannot claim import directory", "reason", importutil.ErrImportLockUnavailable.Error())
				continue
			}
		} else if strings.HasPrefix(name, importTempPrefix) {
			// An import entry not claimed as a directory is never removed recursively.
			err = parent.Remove(name)
		} else {
			err = parent.RemoveAll(name)
		}
		if err != nil {
			slog.Warn("local transfer cleanup: remove temp entry failed", "reason", importdiag.LogReason(err))
			continue
		}
		slog.Info("local transfer cleanup: removed temp entry")
	}
	return nil
}
