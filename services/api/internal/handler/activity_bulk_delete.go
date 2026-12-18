package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// DeleteActivities bulk-deletes owned activities and their children.
// DELETE /api/v1/activities — body: {"ids": ["uuid1", "uuid2", ...]}.
func (h *Handler) DeleteActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if len(body.IDs) == 0 || len(body.IDs) > 500 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "ids must contain between 1 and 500 entries", r.URL.Path)
		return
	}
	lockCtx, cancelLock := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancelLock()
	ids, err := h.DB.ActivityDeleteIDs(lockCtx, userID, body.IDs)
	if err != nil {
		slog.Error("bulk delete activities: load selection failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}
	if len(ids) == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"deleted": 0})
		return
	}
	lockIDs := append([]string{"!multisport:" + userID}, ids...)
	unlock, err := h.DB.AcquireActivityPostProcessLocks(lockCtx, lockIDs)
	if err != nil {
		slog.Error("bulk delete activities: acquire postprocess locks failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activities", r.URL.Path)
		return
	}
	defer unlock()

	fileIDs, err := h.collectBulkActivityFiles(lockCtx, userID, ids)
	if err != nil {
		slog.Error("bulk delete activities: collect files failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activity files", r.URL.Path)
		return
	}
	for _, id := range ids {
		shutdown.Cancel("post-commit-fusion-cleanup:" + id)
	}
	// Finish the destructive phase even if the client disconnects. Files are
	// touched only after the row transaction commits, so a failed DB write
	// cannot strand live activities without their original files.
	deleteCtx, cancelDelete := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancelDelete()
	deleted, err := h.DB.DeleteSelectedActivities(deleteCtx, userID, body.IDs, ids)
	if err != nil {
		if errors.Is(err, database.ErrActivityDeleteSelectionChanged) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "activity selection changed; retry deletion", r.URL.Path)
			return
		}
		slog.Error("bulk delete activities failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete activities", r.URL.Path)
		return
	}
	cleanupPending := h.cleanupBulkActivityFiles(deleteCtx, userID, fileIDs)
	unlock()
	cacheCtx, cancelCache := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancelCache()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	response := map[string]any{"deleted": deleted}
	if cleanupPending {
		// The records are gone; do not report the operation as a failed delete.
		// Cleanup has no durable retry queue, so retain an explicit warning.
		response["cleanup_pending"] = true
	}
	httputil.WriteJSON(w, http.StatusOK, response)
}

// collectBulkActivityFiles snapshots originals, edits and photo derivatives
// before cascading rows disappear. A directly referenced shared file may still
// name a previously deleted parent; do not mistake that obsolete link for live
// ownership. Refuse partial discovery on any query error.
func (h *Handler) collectBulkActivityFiles(ctx context.Context, userID string, ids []string) ([]string, error) {
	if h.ShadowFS == nil {
		return nil, nil
	}
	rows, err := h.DB.Pool.Query(ctx, `WITH selected AS (
		SELECT id, file_id, sidecar_file_id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])
	), photos AS (
		SELECT id, file_id FROM activity_photos WHERE user_id = $1 AND activity_id IN (SELECT id FROM selected)
	), candidates AS (
		SELECT file_id AS id FROM selected UNION SELECT sidecar_file_id FROM selected
		UNION SELECT file_id FROM photos
		UNION SELECT id FROM user_files WHERE user_id = $1 AND (
			(parent_type = 'activity' AND parent_id IN (SELECT id FROM selected)) OR
			(parent_type = 'photo' AND parent_id IN (SELECT id FROM photos)))
	)
	SELECT f.id::text FROM user_files f WHERE f.user_id = $1 AND f.id IN (SELECT id FROM candidates)
		AND (f.parent_id IS NULL OR
			(f.parent_type = 'activity' AND (f.parent_id IN (SELECT id FROM selected) OR
				NOT EXISTS (SELECT 1 FROM activities a WHERE a.id = f.parent_id))) OR
			(f.parent_type = 'photo' AND (f.parent_id IN (SELECT id FROM photos) OR
				NOT EXISTS (SELECT 1 FROM activity_photos p WHERE p.id = f.parent_id))))
	ORDER BY f.id`, userID, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// cleanupBulkActivityFiles runs after commit. Shared files still referenced by
// surviving records are retained. Cleanup failures can leave orphaned files,
// never justify rolling back a successful deletion, and are reported separately.
func (h *Handler) cleanupBulkActivityFiles(ctx context.Context, userID string, fileIDs []string) bool {
	if h.ShadowFS == nil || len(fileIDs) == 0 {
		return false
	}
	// Older stores may only expose record-deletion errors. Unified storage also
	// reports physical cleanup failures without changing its legacy Delete API.
	cleanupFS, _ := h.ShadowFS.(interface {
		DeleteWithCleanup(context.Context, string, string) (bool, error)
	})
	remaining := slices.Clone(fileIDs)
	pending := false
	for len(remaining) > 0 {
		rows, err := h.DB.Pool.Query(ctx, `SELECT f.id::text FROM user_files f
			WHERE f.user_id = $1 AND f.id = ANY($2::uuid[])
			AND NOT EXISTS (SELECT 1 FROM activities a WHERE a.file_id = f.id OR a.sidecar_file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM activity_photos p WHERE p.file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM route_photos p WHERE p.file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM gear_documents d WHERE d.file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM tags t WHERE t.cover_file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM custom_map_markers m WHERE m.image_file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM file_attachments a WHERE a.file_id = f.id)
			AND NOT EXISTS (SELECT 1 FROM user_files r WHERE r.replaced_by = f.id)
			ORDER BY f.id`, userID, remaining)
		if err != nil {
			slog.Warn("bulk delete activities: file cleanup discovery failed", "error", err)
			return true
		}
		unreferenced, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			slog.Warn("bulk delete activities: file cleanup scan failed", "error", err)
			return true
		}
		if len(unreferenced) == 0 {
			break
		}
		attempted := make(map[string]bool, len(unreferenced))
		for _, id := range unreferenced {
			attempted[id] = true
			var err error
			if cleanupFS != nil {
				var incomplete bool
				incomplete, err = cleanupFS.DeleteWithCleanup(ctx, userID, id)
				pending = pending || incomplete
			} else {
				err = h.ShadowFS.Delete(ctx, userID, id)
			}
			if err != nil {
				slog.Warn("bulk delete activities: file cleanup failed", "file_id", id, "error", err)
				pending = true
			}
		}
		// Removing an archived predecessor can make its replacement eligible.
		// Recheck only this snapshot, and attempt each file at most once even
		// on errors, so a failed predecessor cannot cause a retry loop.
		remaining = slices.DeleteFunc(remaining, func(id string) bool { return attempted[id] })
	}
	return pending
}
