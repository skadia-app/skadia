package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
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

// deleteActivity deletes an owned activity and answers the request. Everything
// it consists of is deleted with it, or its legs and fusion sources become
// activities of their own.
func (h *Handler) deleteActivity(w http.ResponseWriter, r *http.Request, userID, id string, deleteSources bool) {
	deleted, cleanupPending, ok := h.deleteActivitySelection(w, r, userID, []string{id}, deleteSources)
	if !ok {
		return
	}
	if deleted == 0 {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if cleanupPending {
		// Preserve the existing no-content success contract: rows are already
		// deleted, and a cleanup failure must not invite another deletion.
		slog.Warn("delete activity: post-commit file cleanup incomplete", "id", id)
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteActivitySelection deletes the owned activities among selectedIDs with
// their files, and with deleteSources also everything they consist of (see
// PlanActivityDeletion). It answers the request only if it fails.
func (h *Handler) deleteActivitySelection(w http.ResponseWriter, r *http.Request, userID string, selectedIDs []string, deleteSources bool) (deleted int64, cleanupPending, ok bool) {
	// Snapshot the selection with its legs and sources for row-lock
	// revalidation. Retained ones are detached in the deletion transaction.
	lockCtx, cancelLock := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancelLock()
	plan, err := h.DB.PlanActivityDeletion(lockCtx, userID, selectedIDs, deleteSources)
	if err != nil {
		writeDeleteError(w, r, err, selectedIDs, "failed to list activity sources")
		return 0, false, false
	}
	if len(plan.DeletedIDs) == 0 {
		return 0, false, true
	}
	// Stop registered work before waiting for its lock. Keep source work alive
	// when its activity is retained; the transaction still locks and revalidates
	// all source rows before detaching them.
	cancelFusionCleanup(plan.DeletedIDs...)
	unlock, err := h.DB.AcquireActivityPostProcessLocks(lockCtx, append([]string{"!multisport:" + userID}, plan.DeletedIDs...))
	if err != nil {
		writeDeleteError(w, r, err, selectedIDs, "failed to lock activities")
		return 0, false, false
	}
	defer unlock()

	fileIDs, err := h.collectBulkActivityFiles(lockCtx, h.DB.Pool, userID, plan.DeletedIDs)
	if err != nil {
		writeDeleteError(w, r, err, selectedIDs, "failed to list activity files")
		return 0, false, false
	}
	// Finish the destructive phase even if the client disconnects. Files are
	// touched only after the row transaction commits, so a failed DB write
	// cannot strand live activities without their original files.
	deleteCtx, cancelDelete := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancelDelete()
	deleted, err = h.DB.DeletePlannedActivities(deleteCtx, userID, plan)
	if err != nil {
		writeDeleteError(w, r, err, selectedIDs, "failed to delete activities")
		return 0, false, false
	}
	cleanupPending = h.cleanupBulkActivityFiles(deleteCtx, userID, fileIDs)
	unlock()
	h.refreshReleasedMetaCompanions(r.Context(), userID, plan.ReleasedIDs)

	cacheCtx, cancelCache := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancelCache()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	return deleted, cleanupPending, true
}
