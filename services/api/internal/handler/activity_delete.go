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
)

// Deletion can wait for an in-flight change to a recording group. Only a proven
// lock conflict or a changed selection is retryable. Any other timeout stays a
// logged error.
func writeDeleteError(w http.ResponseWriter, r *http.Request, err error, selectedIDs []string, detail string) {
	if errors.Is(err, database.ErrActivityDeleteSelectionChanged) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "activity selection changed; retry deletion", r.URL.Path)
		return
	}
	if database.IsRecordingGroupBusy(err) || errors.Is(err, database.ErrActivityLockTimeout) {
		writeFusionConflict(w, r, fusionCodeBusy, "recordings are being updated")
		return
	}
	slog.Error("delete activities: "+detail, "selected", len(selectedIDs), "first_id", selectedIDs[0], "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", detail, r.URL.Path)
}

func (h *Handler) DeleteActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership before deleting.
	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		writeDeleteError(w, r, err, []string{id}, "failed to load activity")
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Use the stored ID consistently when the request uses another UUID spelling.
	h.deleteActivity(w, r, userID, activity.ID, r.URL.Query().Get("sources") == "delete")
}

// deleteActivity deletes an owned activity and answers the request. Its legs or
// fusion sources are deleted with it or become activities of their own.
func (h *Handler) deleteActivity(w http.ResponseWriter, r *http.Request, userID, id string, deleteSources bool) {
	// Snapshot the parent with its legs or sources for row-lock revalidation.
	// Retained ones are detached in the deletion transaction.
	lockCtx, cancelLock := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancelLock()
	ids, err := h.DB.ActivityDeleteIDs(lockCtx, userID, []string{id})
	if err != nil {
		writeDeleteError(w, r, err, []string{id}, "failed to list activity sources")
		return
	}
	if !slices.Contains(ids, id) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	deletedIDs := []string{id}
	if deleteSources {
		deletedIDs = ids
	}
	// Stop registered work before waiting for its lock. Keep source work alive
	// when its activity is retained; the transaction still locks and revalidates
	// all source rows before detaching them.
	cancelFusionCleanup(deletedIDs...)
	unlock, err := h.DB.AcquireActivityPostProcessLocks(lockCtx, append([]string{"!multisport:" + userID}, deletedIDs...))
	if err != nil {
		writeDeleteError(w, r, err, []string{id}, "failed to lock activity")
		return
	}
	defer unlock()

	fileIDs, err := h.collectBulkActivityFiles(lockCtx, h.DB.Pool, userID, deletedIDs)
	if err != nil {
		writeDeleteError(w, r, err, []string{id}, "failed to list activity files")
		return
	}
	// Finish the row transaction independently of a disconnected client.
	// File cleanup happens only after commit.
	deleteCtx, cancelDelete := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancelDelete()
	if err := h.DB.DeleteActivitySelection(deleteCtx, userID, id, ids, deleteSources); err != nil {
		writeDeleteError(w, r, err, []string{id}, "failed to delete activity")
		return
	}
	if h.cleanupBulkActivityFiles(deleteCtx, userID, fileIDs) {
		// Preserve the existing no-content success contract: rows are already
		// deleted, and a cleanup failure must not invite another deletion.
		slog.Warn("delete activity: post-commit file cleanup incomplete", "id", id)
	}
	unlock()
	if !deleteSources {
		h.refreshReleasedMetaCompanions(r.Context(), userID, slices.DeleteFunc(ids, func(other string) bool { return other == id }))
	}

	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cacheCancel()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	w.WriteHeader(http.StatusNoContent)
}
