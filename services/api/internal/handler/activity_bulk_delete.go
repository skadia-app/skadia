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
	cancelFusionCleanup(ids...)
	lockIDs := append([]string{"!multisport:" + userID}, ids...)
	unlock, err := h.DB.AcquireActivityPostProcessLocks(lockCtx, lockIDs)
	if err != nil {
		slog.Error("bulk delete activities: acquire postprocess locks failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activities", r.URL.Path)
		return
	}
	defer unlock()

	fileIDs, err := h.collectBulkActivityFiles(lockCtx, h.DB.Pool, userID, ids)
	if err != nil {
		slog.Error("bulk delete activities: collect files failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activity files", r.URL.Path)
		return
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

// Collect the originals of the selected activities, including earlier versions.
func (h *Handler) collectBulkActivityFiles(ctx context.Context, q database.Querier, userID string, ids []string) ([]string, error) {
	if h.ShadowFS == nil {
		return nil, nil
	}
	rows, err := q.Query(ctx, `WITH RECURSIVE selected AS (
		SELECT id, file_id, sidecar_file_id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])
	), photos AS (
		SELECT id, file_id FROM activity_photos WHERE user_id = $1 AND activity_id IN (SELECT id FROM selected)
	), candidates AS (
		SELECT file_id AS id FROM selected WHERE file_id IS NOT NULL
		UNION SELECT sidecar_file_id FROM selected WHERE sidecar_file_id IS NOT NULL
		UNION SELECT file_id FROM photos WHERE file_id IS NOT NULL
		UNION SELECT id FROM user_files WHERE user_id = $1 AND (
			(parent_type = 'activity' AND parent_id IN (SELECT id FROM selected)) OR
			(parent_type = 'photo' AND parent_id IN (SELECT id FROM photos)))
	), eligible AS (
		SELECT f.id, f.file_type
		FROM user_files f
		WHERE f.user_id = $1 AND f.id IN (SELECT id FROM candidates)
			AND (f.parent_id IS NULL OR
				(f.parent_type = 'activity' AND (f.parent_id IN (SELECT id FROM selected) OR
					NOT EXISTS (SELECT 1 FROM activities a WHERE a.id = f.parent_id AND a.user_id = f.user_id))) OR
				(f.parent_type = 'photo' AND (f.parent_id IN (SELECT id FROM photos) OR
					NOT EXISTS (SELECT 1 FROM activity_photos p WHERE p.id = f.parent_id AND p.user_id = f.user_id))))
	), chain(id, visited, depth) AS (
		SELECT e.id, ARRAY[e.id], 0
		FROM eligible e
		WHERE e.file_type = 'activity'
		UNION ALL
		SELECT prev.id, c.visited || prev.id, c.depth + 1
		FROM chain c
		JOIN user_files prev
		  ON prev.replaced_by = c.id
		 AND prev.user_id = $1
		 AND prev.file_type = 'activity'
		WHERE c.depth < 1000
		  AND NOT (prev.id = ANY(c.visited))
		  AND `+database.ActivityOriginalUnownedSQL("prev")+`
		  AND NOT EXISTS (
				SELECT 1 FROM activities a
				WHERE a.file_id = prev.id
				  AND NOT (a.id = ANY($2::uuid[]))
			  )
	)
	SELECT id::text FROM (
		SELECT id FROM eligible
		UNION
		SELECT id FROM chain WHERE depth > 0
	) all_files
	ORDER BY id`, userID, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// cleanupBulkActivityFiles runs after commit. Each file is checked again under
// its row lock before deletion; files still referenced by surviving records are
// retained without error.
func (h *Handler) cleanupBulkActivityFiles(ctx context.Context, userID string, fileIDs []string) bool {
	if h.ShadowFS == nil || len(fileIDs) == 0 {
		return false
	}
	// The committed delete and its gear refresh may have used up the caller's
	// deadline. Give file cleanup its own bounded budget.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()

	// Prefer the row-locked reference check when available.
	unreferencedFS, _ := h.ShadowFS.(interface {
		DeleteUnreferencedWithCleanup(context.Context, string, string) (bool, error)
	})
	cleanupFS, _ := h.ShadowFS.(interface {
		DeleteWithCleanup(context.Context, string, string) (bool, error)
	})
	// A deletion can hand photos to a recording that remains.
	remaining, err := database.FilesWithoutPhoto(ctx, h.DB.Pool, userID, fileIDs)
	if err != nil {
		slog.Warn("bulk delete activities: file cleanup discovery failed", "error", err)
		return true
	}
	pending := false
	for len(remaining) > 0 {
		unreferenced, err := database.UnreferencedFileIDs(ctx, h.DB.Pool, userID, remaining)
		if err != nil {
			slog.Warn("bulk delete activities: file cleanup discovery failed", "error", err)
			return true
		}
		if len(unreferenced) == 0 {
			break
		}
		attempted := make(map[string]bool, len(unreferenced))
		for _, id := range unreferenced {
			attempted[id] = true
			var err error
			if unreferencedFS != nil {
				var incomplete bool
				incomplete, err = unreferencedFS.DeleteUnreferencedWithCleanup(ctx, userID, id)
				pending = pending || incomplete
			} else if cleanupFS != nil {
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
