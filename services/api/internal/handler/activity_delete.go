package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func (h *Handler) DeleteActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership before deleting.
	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("delete activity: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Use the stored ID consistently when the request uses another UUID spelling.
	id = activity.ID

	// Snapshot the parent and its sources for row-lock revalidation. Retained
	// sources are detached by the foreign key in the deletion transaction.
	lockCtx, cancelLock := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancelLock()
	ids, err := h.DB.ActivityDeleteIDs(lockCtx, userID, []string{id})
	if err != nil {
		slog.Error("delete activity: list sources failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activity sources", r.URL.Path)
		return
	}
	if !slices.Contains(ids, id) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	deleteSources := r.URL.Query().Get("sources") == "delete"
	deletedIDs := []string{id}
	if deleteSources {
		deletedIDs = ids
	}
	// Stop registered work before waiting for its lock. Keep source work alive
	// when its activity is retained; the transaction still locks and revalidates
	// all source rows before detaching them. Cancellation is not rolled back if
	// deletion fails, and does not automatically restart the interrupted stage.
	for _, deletedID := range deletedIDs {
		shutdown.Cancel("post-commit-fusion-cleanup:" + deletedID)
	}
	unlock, err := h.DB.AcquireActivityPostProcessLocks(lockCtx, append([]string{"!multisport:" + userID}, deletedIDs...))
	if err != nil {
		slog.Error("delete activity: acquire postprocess locks failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	defer unlock()

	fileIDs, err := h.collectBulkActivityFiles(lockCtx, h.DB.Pool, userID, deletedIDs)
	if err != nil {
		slog.Error("delete activity: collect files failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activity files", r.URL.Path)
		return
	}
	// Finish the row transaction independently of a disconnected client.
	// File cleanup happens only after commit.
	deleteCtx, cancelDelete := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancelDelete()
	if err := h.DB.DeleteActivitySelection(deleteCtx, userID, id, ids, deleteSources); err != nil {
		if errors.Is(err, database.ErrActivityDeleteSelectionChanged) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "activity selection changed; retry deletion", r.URL.Path)
			return
		}
		slog.Error("delete activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete activity", r.URL.Path)
		return
	}
	if h.cleanupBulkActivityFiles(deleteCtx, userID, fileIDs) {
		// Preserve the existing no-content success contract: rows are already
		// deleted, and a cleanup failure must not invite another deletion.
		slog.Warn("delete activity: post-commit file cleanup incomplete", "id", id)
	}
	unlock()

	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cacheCancel()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	w.WriteHeader(http.StatusNoContent)
}

// cleanupActivityFiles deletes all ShadowFS and legacy S3 files associated with an activity:
// the activity file, edit sidecar, photo originals, and photo sidecars.
// Errors are logged as warnings (best-effort). Must be called before the DB row is deleted.
// NOTE: Cleanup issues multiple sequential DB queries (one per file type). For large bulk
// deletes this could be batched into a single query per type; acceptable for current scale.
func (h *Handler) cleanupActivityFiles(ctx context.Context, userID, activityID string) {
	if h.ShadowFS == nil {
		return
	}

	// Activity original file (ShadowFS) + legacy S3 fallback.
	var actFileID, fileHash, origFormat string
	_ = h.DB.Pool.QueryRow(ctx,
		`SELECT COALESCE(file_id::text, ''), COALESCE(file_hash, ''), COALESCE(original_file_format, 'fit')
		 FROM activities WHERE id = $1 AND user_id = $2`,
		activityID, userID,
	).Scan(&actFileID, &fileHash, &origFormat)
	if actFileID != "" && h.ShadowFS != nil {
		if err := h.ShadowFS.Delete(ctx, userID, actFileID); err != nil {
			slog.Warn("cleanup activity files: shadowfs delete failed", "file_id", actFileID, "error", err)
		}
	}
	// Delete edit sidecars (activity editor .edits.json files, NOT .meta companions).
	// .meta companions are deleted automatically by Delete() via deleteInlineCompanions().
	// Edit sidecar file(s): an activity can accumulate multiple edit sidecar versions;
	// delete all of them. Using Query (not QueryRow) to handle the multi-row case.
	if h.ShadowFS != nil {
		editRows, editErr := h.DB.Pool.Query(ctx,
			`SELECT id::text FROM user_files
			 WHERE file_type = 'edit' AND parent_type = 'activity' AND parent_id = $1 AND user_id = $2`,
			activityID, userID,
		)
		if editErr == nil {
			for editRows.Next() {
				var editFileID string
				if scanErr := editRows.Scan(&editFileID); scanErr == nil && editFileID != "" {
					if err := h.ShadowFS.Delete(ctx, userID, editFileID); err != nil {
						slog.Warn("cleanup activity files: shadowfs delete edit sidecar failed", "file_id", editFileID, "error", err)
					}
				}
			}
			editRows.Close()
		}
	}
	// Photo originals + all derivatives (thumb, preview) via parent_type/parent_id.
	// Query photo IDs and their ShadowFS file_id in one pass, then delete all
	// user_files entries with parent_type='photo' and parent_id=photoID.
	if h.ShadowFS != nil {
		photoRows, photoErr := h.DB.Pool.Query(ctx,
			`SELECT id::text, COALESCE(file_id::text, '')
			 FROM activity_photos WHERE activity_id = $1 AND user_id = $2`,
			activityID, userID,
		)
		if photoErr == nil {
			for photoRows.Next() {
				var photoID, photoFileID string
				if scanErr := photoRows.Scan(&photoID, &photoFileID); scanErr != nil {
					continue
				}
				// Delete original file.
				if photoFileID != "" {
					if err := h.ShadowFS.Delete(ctx, userID, photoFileID); err != nil {
						slog.Warn("cleanup activity files: shadowfs delete photo failed", "file_id", photoFileID, "error", err)
					}
				}
				// Delete all derivatives (thumb, preview) registered under parent_type='photo'.
				derivRows, derivErr := h.DB.Pool.Query(ctx,
					`SELECT id::text FROM user_files
					 WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2`,
					userID, photoID,
				)
				if derivErr == nil {
					for derivRows.Next() {
						var derivID string
						if scanErr := derivRows.Scan(&derivID); scanErr == nil && derivID != "" {
							if err := h.ShadowFS.Delete(ctx, userID, derivID); err != nil {
								slog.Warn("cleanup activity files: shadowfs delete photo derivative failed", "deriv_id", derivID, "error", err)
							}
						}
					}
					derivRows.Close()
				}
			}
			photoRows.Close()
		}
	}
}
