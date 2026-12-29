// services/api/internal/handler/admin_rename.go
package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// PostAdminRenameUser triggers a per-user+type rename executed in the background.
// The foreground resolves schema + library-dir snapshots so that admin mid-job
// changes do not affect an already-started rename job.
// One rename job may run per user (unique partial index
// idx_bg_jobs_one_running): a request that finds one gets 200 +
// rename_in_progress.
// POST /api/v1/admin/users/{id}/files/{type}/rename-execute
func (h *Handler) PostAdminRenameUser(w http.ResponseWriter, r *http.Request) {
	if h.rejectS3LibraryMutation(w, r) {
		return
	}

	targetID := chi.URLParam(r, "id")
	fileType := chi.URLParam(r, "type")

	if !isAllowedFileType(fileType) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unknown file type", r.URL.Path)
		return
	}

	basePath := h.Config.LibraryBasePath
	ctx := dbaccount.System(r.Context(), dbaccount.Upkeep)
	if basePath == "" {
		var localCount int
		if err := h.DB.Pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM user_files
			 WHERE user_id = $1 AND file_type = $2 AND storage_backend = 'local' AND status = 'active'`,
			targetID, fileType,
		).Scan(&localCount); err != nil {
			slog.Error("admin-rename: count local files", "error", err, "target_id", targetID)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
			return
		}
		if localCount == 0 {
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"status":  "ok",
				"renamed": 0,
				"note":    "rename not applicable for non-local backends",
			})
			return
		}
		slog.Error("admin-rename: LibraryBasePath not configured for local files", "target_id", targetID, "file_type", fileType, "local_files", localCount)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "library base path not configured", r.URL.Path)
		return
	}

	snaps, err := h.renameSnapshots(r.Context(), fileType, &targetID)
	if errors.Is(err, shadowfs.ErrUserNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "user not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("admin-rename: resolve library dir", "error", err, "target_id", targetID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "resolve", r.URL.Path)
		return
	}

	jobID, registered, err := h.registerRenameJob(dbaccount.System(ctx, dbaccount.Jobs), targetID)
	if err != nil {
		slog.Error("admin-rename: insert job", "error", err, "target_id", targetID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "db", r.URL.Path)
		return
	}
	if !registered {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "rename_in_progress"})
		return
	}

	h.goLocalJob(context.Background(), "admin-rename:"+targetID+":"+fileType, jobID, renameJobType, targetID, func(bgCtx context.Context) {
		h.executeFileRenameBackground(bgCtx, targetID, fileType, basePath, jobID, snaps[0].schema, snaps[0].dir)
	})
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "job_id": jobID})
}

// PostAdminRenameBulk kicks off a rename for all active users for one fileType.
//
// Design (v2):
//   - Cluster-wide serialization via pg_try_advisory_lock on a constant key
//     — avoids requiring a new background_jobs row with NULL user_id
//     (column is NOT NULL) and avoids 23505 races on a dedicated unique index.
//   - Resolve all snapshots under their owners before responding.
//   - Per-user shadowfs_rename rows are inserted iteratively in the
//     background goroutine. A user who has a running per-user job already
//     (user-triggered or from a previous bulk) is skipped and does not block
//     the rest of the bulk run.
//
// POST /api/v1/admin/rename-execute-bulk
// Body: {"file_type": "activity"}
func (h *Handler) PostAdminRenameBulk(w http.ResponseWriter, r *http.Request) {
	if h.rejectS3LibraryMutation(w, r) {
		return
	}

	body, ok := httputil.DecodeJSON[struct {
		FileType string `json:"file_type"`
	}](w, r)
	if !ok {
		return
	}
	if !isAllowedFileType(body.FileType) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unknown file type", r.URL.Path)
		return
	}
	ctx := dbaccount.System(r.Context(), dbaccount.Upkeep)
	if h.Config.LibraryBasePath == "" {
		var localCount int
		if err := h.DB.Pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM user_files
			 WHERE file_type = $1 AND storage_backend = 'local' AND status = 'active'`,
			body.FileType,
		).Scan(&localCount); err != nil {
			slog.Error("admin-rename-bulk: count local files", "error", err, "file_type", body.FileType)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
			return
		}
		if localCount == 0 {
			httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "note": "not applicable"})
			return
		}
		slog.Error("admin-rename-bulk: LibraryBasePath not configured for local files", "file_type", body.FileType, "local_files", localCount)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "library base path not configured", r.URL.Path)
		return
	}

	// The lock is session-scoped and stays on its own connection across the
	// foreground and the background goroutine, until the bulk run finishes.
	// unlock does not depend on the request: it must also release the lock
	// when the client has gone away.
	unlock, locked, err := h.DB.TryAcquireSessionAdvisoryLock(ctx, bulkRenameAdvisoryLockKey, "admin bulk rename")
	if err != nil {
		slog.Error("admin-rename-bulk: try lock", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lock", r.URL.Path)
		return
	}
	if !locked {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "bulk_rename_in_progress"})
		return
	}
	// The background run takes the lock over at the end of this handler. On
	// every earlier way out, a panic included, the handler releases it.
	handedOver := false
	defer func() {
		if !handedOver {
			unlock()
		}
	}()

	snaps, err := h.renameSnapshots(r.Context(), body.FileType, nil)
	if err != nil {
		slog.Error("admin-rename-bulk: batch query", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "batch query", r.URL.Path)
		return
	}

	// candidate_count = users matched before the background loop; not all may
	// actually start (some are skipped because a per-user rename is already
	// running). started_count is only knowable after the background goroutine
	// completes — see logs for the full breakdown.
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"candidate_count": len(snaps),
		"user_count":      len(snaps),
	})

	basePath := h.Config.LibraryBasePath
	fileType := body.FileType

	handedOver = true
	shutdown.Go("admin-rename-bulk:"+fileType, func(bgCtx context.Context) {
		// Release the lock at the end, whatever happened to the single users
		// and also when bgCtx ends during a graceful shutdown.
		defer unlock()

		var started, skipped, failed, stopped int

		for i, s := range snaps {
			// Registering a job does not end with bgCtx, so a shutdown has
			// to stop the loop here: every remaining user would otherwise
			// get a job that renames nothing.
			if bgCtx.Err() != nil {
				stopped = len(snaps) - i
				break
			}
			// Register the per-user job. A user who already has a running
			// rename job is skipped.
			perUserJobID, registered, err := h.registerRenameJob(dbaccount.System(bgCtx, dbaccount.Jobs), s.uid)
			if err != nil {
				slog.Warn("admin-rename-bulk: insert per-user job", "error", err, "uid", s.uid)
				failed++
				continue
			}
			if !registered {
				skipped++
				continue
			}

			work, ok := h.jobContext(bgCtx, perUserJobID, renameJobType, s.uid)
			if !ok {
				failed++
				continue
			}
			h.executeFileRenameBackground(work, s.uid, fileType, basePath, perUserJobID, s.schema, s.dir)
			started++
		}

		attrs := []any{"file_type", fileType, "total", len(snaps), "started", started, "already_running", skipped, "failed", failed, "not_started", stopped}
		if stopped > 0 || failed > 0 {
			slog.Warn("admin-rename-bulk: dispatch incomplete", attrs...)
		} else {
			slog.Info("admin-rename-bulk: dispatch complete", attrs...)
		}
	})
}

type renameSnapshot struct{ uid, dir, schema string }

// Wait for the worker while the caller still owns the bulk lock. The
// request can cancel selection but never supplies the target identity.
func (h *Handler) renameSnapshots(request context.Context, fileType string, target *string) ([]renameSnapshot, error) {
	if !h.DB.Accounts.AllowsAdminWork(request) {
		return nil, dbaccount.ErrInvalid
	}
	var snaps []renameSnapshot
	done := make(chan error)
	shutdown.Go("rename-selection:"+uuid.NewString(), func(worker context.Context) {
		ctx, cancel := context.WithTimeout(worker, 5*time.Minute)
		defer cancel()
		stop := context.AfterFunc(request, cancel)
		defer stop()
		schemas := shadowfs.SnapshotSchema(h.Settings, shadowfs.NewSchemaRenderer(), fileType)
		snapshot := func(account context.Context, id string) error {
			schema, err := schemas.Resolve(account, h.DB.Pool, id)
			if err != nil {
				return err
			}
			dir, err := shadowfs.ResolveLibraryDirName(account, h.DB.Pool, id)
			if err == nil {
				snaps = append(snaps, renameSnapshot{id, dir, schema})
			}
			return err
		}
		if target == nil {
			done <- h.DB.ForEachRenameUser(ctx, fileType, snapshot)
		} else {
			account, err := h.DB.Accounts.WorkAccount(ctx, *target)
			if err == nil {
				err = snapshot(account, *target)
			}
			done <- err
		}
	})
	err := <-done
	return snaps, errors.Join(err, request.Err())
}
