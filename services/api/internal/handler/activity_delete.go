package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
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

	// Quellen-Handling für Fusion-Ergebnis und Multisport-Parent.
	sourcesMode := r.URL.Query().Get("sources")
	var childIDs []string
	if sourcesMode == "delete" {
		rows, qErr := h.DB.Pool.Query(r.Context(),
			`SELECT id FROM activities WHERE parent_id = $1 AND user_id = $2`, id, userID)
		if qErr != nil {
			slog.Error("delete activity: query child activities failed", "error", qErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list child activities", r.URL.Path)
			return
		}
		for rows.Next() {
			var cid string
			if err := rows.Scan(&cid); err != nil {
				slog.Error("delete activity: scan child id failed", "error", err)
				rows.Close()
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to scan child activity", r.URL.Path)
				return
			}
			childIDs = append(childIDs, cid)
		}
		if err := rows.Err(); err != nil {
			slog.Error("delete activity: rows iteration error", "error", err)
			rows.Close()
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list child activities", r.URL.Path)
			return
		}
		rows.Close()
	}

	lockIDs := make([]string, 0, 1+len(childIDs))
	lockIDs = append(lockIDs, id)
	lockIDs = append(lockIDs, childIDs...)
	for _, lockID := range lockIDs {
		shutdown.Cancel("post-commit-fusion-cleanup:" + lockID)
	}
	unlockLocks, lockErr := h.acquireActivityPostProcessLocksSorted(r.Context(), lockIDs)
	if lockErr != nil {
		slog.Error("delete activity: acquire postprocess lock failed", "id", id, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	defer unlockLocks()

	// Switch to a bounded non-cancellable context before destructive mutations
	// so a client disconnect mid-delete cannot leave deleted files with a live
	// DB row or half-deleted children.
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer deleteCancel()

	switch sourcesMode {
	case "restore":
		// Alle Kinder/Quellen wieder sichtbar machen.
		if _, err := h.DB.Pool.Exec(deleteCtx,
			`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
			id, userID,
		); err != nil {
			slog.Warn("delete activity: restore sources failed", "error", err)
		}
	case "delete":
		for _, cid := range childIDs {
			h.cleanupActivityFiles(deleteCtx, userID, cid)
			if err := h.DB.DeleteActivity(deleteCtx, userID, cid); err != nil && !errors.Is(err, database.ErrActivityNotFound) {
				slog.Warn("delete activity: delete child failed", "child_id", cid, "error", err)
			}
		}
	}

	// Clean up ShadowFS files before deleting the activity row.
	h.cleanupActivityFiles(deleteCtx, userID, id)

	// Explicitly remove best efforts before hard-delete (belt-and-suspenders: ON DELETE CASCADE
	// handles this, but an explicit call makes the intent clear and simplifies future soft-delete migrations).
	if err := h.DB.DeleteBestEffortsForActivity(deleteCtx, userID, id); err != nil {
		slog.Warn("delete activity: clean up best efforts failed", "id", id, "error", err)
	}

	if err := h.DB.DeleteActivity(deleteCtx, userID, id); err != nil {
		if errors.Is(err, database.ErrActivityNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("delete activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete activity", r.URL.Path)
		return
	}
	unlockLocks()

	// DeleteActivity queued the re-check of activities whose value
	// decisions used a deleted one as group source.
	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cacheCancel()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	w.WriteHeader(http.StatusNoContent)
}

// acquireActivityPostProcessLocksSorted acquires per-activity postprocess locks
// for the deduplicated activity IDs in ascending lexical order to prevent
// multi-activity lock-ordering inversions. If acquiring any lock fails, all
// previously acquired locks are released before returning the error.
func (h *Handler) acquireActivityPostProcessLocksSorted(ctx context.Context, ids []string) (func(), error) {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	slices.Sort(unique)

	unlocks := make([]func(), 0, len(unique))
	releaseAll := func() {
		for _, unlock := range slices.Backward(unlocks) {
			unlock()
		}
	}
	for _, id := range unique {
		unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, id)
		if err != nil {
			releaseAll()
			return nil, err
		}
		unlocks = append(unlocks, unlock)
	}
	var once sync.Once
	return func() {
		once.Do(releaseAll)
	}, nil
}

// DeleteActivities bulk-deletes multiple activities owned by the authenticated user.
//
// DELETE /api/v1/activities
// Body: {"ids": ["uuid1", "uuid2", ...]}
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
	if len(body.IDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "ids array required", r.URL.Path)
		return
	}
	if len(body.IDs) > 500 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max 500 ids per request", r.URL.Path)
		return
	}

	// Query child activity IDs of multisport parents so their files are cleaned up too.
	childRows, _ := h.DB.Pool.Query(r.Context(),
		`SELECT id FROM activities WHERE parent_id = ANY($1::uuid[]) AND user_id = $2`,
		body.IDs, userID,
	)
	var childIDs []string
	if childRows != nil {
		for childRows.Next() {
			var cid string
			if err := childRows.Scan(&cid); err == nil {
				childIDs = append(childIDs, cid)
			}
		}
		childRows.Close()
	}

	allDeleteIDs := body.IDs
	if len(childIDs) > 0 {
		allDeleteIDs = append(allDeleteIDs, childIDs...)
	}
	for _, actID := range allDeleteIDs {
		shutdown.Cancel("post-commit-fusion-cleanup:" + actID)
	}

	// Clean up ShadowFS files for each activity (including children) before bulk-deleting the DB rows.
	for _, actID := range allDeleteIDs {
		h.cleanupActivityFiles(r.Context(), userID, actID)
	}
	deleted, err := h.DB.DeleteActivities(r.Context(), userID, allDeleteIDs)
	if err != nil {
		slog.Error("bulk delete activities failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete activities", r.URL.Path)
		return
	}

	// DeleteActivities queued the re-check of activities whose value
	// decisions used a deleted one as group source.
	h.DB.InvalidateTerraIncognitaCache(r.Context(), userID)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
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
