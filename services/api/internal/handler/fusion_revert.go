package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// RevertFusion restores the sources of a merged activity and deletes the result.
// POST /api/v1/activities/{id}/revert-fusion
func (h *Handler) RevertFusion(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	ctx := r.Context()

	if !h.checkFusionResult(w, r, userID, id) {
		return
	}

	// Wait for ongoing work before mutating any state. Acquire the activity
	// lock before the user fusion lock and the stream lock, in that order.
	shutdown.Cancel("post-commit-fusion-cleanup:" + id)
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if lockErr != nil {
		slog.Error("revert-fusion: acquire postprocess lock failed", "id", id, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock fusion result", r.URL.Path)
		return
	}
	defer unlockPostProcess()

	sourceIDs, ok := h.restoreFusionSources(w, r, userID, id)
	if !ok {
		return
	}
	// Snapshot all gear IDs across restored sources, the merged activity, and
	// any recording-group siblings before deletion cascades the merged row.
	gearCtx, gearCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	affectedGearIDs, gearSnapErr := h.DB.ListGearIDsForActivitiesAndGroupPeers(gearCtx, userID, append(slices.Clone(sourceIDs), id))
	gearCancel()
	if gearSnapErr != nil {
		slog.Warn("revert-fusion: snapshot gear ids failed", "id", id, "error", gearSnapErr)
	}
	if err := h.deleteFusionResult(ctx, userID, id); err != nil {
		unlockPostProcess()
		h.refreshRevertedFusionGear(ctx, userID, id, sourceIDs, affectedGearIDs, gearSnapErr != nil)
		slog.Error("revert-fusion: delete result failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete fusion result", r.URL.Path)
		return
	}
	unlockPostProcess()

	h.refreshRevertedFusionGear(ctx, userID, id, sourceIDs, affectedGearIDs, gearSnapErr != nil)
	h.invalidateRevertedFusion(ctx, userID, id)
	h.scheduleFusionSourceEfforts(id, sourceIDs)
	w.WriteHeader(http.StatusNoContent)
}

// Reject non-fusions before taking a lock. A concurrent revert can leave
// no memberships here (400) or remove them before the locked check (409).
func (h *Handler) checkFusionResult(w http.ResponseWriter, r *http.Request, userID, id string) bool {
	ctx := r.Context()
	activity, err := h.DB.GetActivity(ctx, id)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return false
	}

	var preCheckCount int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships
		 WHERE merged_id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&preCheckCount); err != nil {
		slog.Error("revert-fusion: pre-check get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return false
	}
	if preCheckCount == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity is not a fusion result", r.URL.Path)
		return false
	}
	return true
}

// Commit source visibility, photo ownership and membership removal together.
// Keep deletion outside this transaction but under the same activity lock.
func (h *Handler) restoreFusionSources(w http.ResponseWriter, r *http.Request, userID, id string) ([]string, bool) {
	ctx := r.Context()
	flipTx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("revert-fusion: begin tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to begin revert tx", r.URL.Path)
		return nil, false
	}
	defer flipTx.Rollback(ctx)

	revertLockAcquired, err := tryFusionLockTx(ctx, flipTx, userID)
	if err != nil {
		slog.Error("revert-fusion: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lock failed", r.URL.Path)
		return nil, false
	}
	if !revertLockAcquired {
		slog.Warn("revert-fusion: advisory lock contention — another fusion operation in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return nil, false
	}

	// A competing revert may have completed while we waited.
	memberships, err := h.DB.GetFusionMembershipsForMergedTx(ctx, flipTx, id)
	if err != nil {
		slog.Error("revert-fusion: get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return nil, false
	}
	if len(memberships) == 0 {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "activity already reverted by concurrent request", r.URL.Path)
		return nil, false
	}

	sourceIDs, err := fusionSourceIDsTx(ctx, flipTx, userID, id, memberships)
	if err != nil {
		slog.Error("revert-fusion: query parent_id children failed", "merged_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "query V1 sources failed", r.URL.Path)
		return nil, false
	}
	if err := restoreFusionLinksTx(ctx, flipTx, userID, id, sourceIDs); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return nil, false
	}
	if err := flipTx.Commit(ctx); err != nil {
		slog.Error("revert-fusion: commit flip tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "commit failed", r.URL.Path)
		return nil, false
	}
	return sourceIDs, true
}

// Legacy sources use parent_id. A recording in group mode can have only
// memberships, with one entry per field. Restore each source just once.
func fusionSourceIDsTx(ctx context.Context, tx pgx.Tx, userID, id string, memberships []database.FusionMembership) ([]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT id FROM activities WHERE parent_id = $1 AND user_id = $2`, id, userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := make(map[string]struct{})
	var sourceIDs []string
	add := func(sourceID string) {
		if _, dup := seen[sourceID]; !dup {
			seen[sourceID] = struct{}{}
			sourceIDs = append(sourceIDs, sourceID)
		}
	}
	for rows.Next() {
		var sourceID string
		if err := rows.Scan(&sourceID); err == nil {
			add(sourceID)
		}
	}
	for _, m := range memberships {
		add(m.SourceID)
	}
	return sourceIDs, nil
}

// Log the underlying database errors here and return only the public detail.
func restoreFusionLinksTx(ctx context.Context, tx pgx.Tx, userID, id string, sourceIDs []string) error {
	// Older group-mode sources can still have a multisport parent. Only
	// clear links that point at the result being reverted.
	if len(sourceIDs) > 0 {
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET parent_id = NULL
			 WHERE id = ANY($1) AND user_id = $2 AND parent_id = $3::uuid
			   AND NOT EXISTS (
			       SELECT 1 FROM activity_fusion_memberships
			       WHERE source_id = activities.id AND merged_id != $3::uuid
			   )`,
			sourceIDs, userID, id,
		); err != nil {
			slog.Error("revert-fusion: reset V2 sources failed", "error", err)
			return errors.New("reset V2 failed")
		}
	}

	// Include legacy children even when they lack a membership.
	if _, err := tx.Exec(ctx,
		`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore V1 sources failed", "error", err)
		return errors.New("restore V1 failed")
	}

	// Direct uploads have no source and follow the result on deletion.
	if _, err := tx.Exec(ctx,
		`UPDATE activity_photos
		 SET activity_id = source_activity_id,
		     source_activity_id = NULL
		 WHERE activity_id = $1
		   AND user_id = $2
		   AND source_activity_id IS NOT NULL`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore photos failed", "merged_id", id, "error", err)
		return errors.New("restore photos failed")
	}

	if err := database.DeleteFusionMembershipsForMerged(ctx, tx, id); err != nil {
		slog.Error("revert-fusion: delete memberships failed", "error", err)
		return errors.New("delete memberships failed")
	}
	return nil
}

// Start a fresh deletion budget after commit so that client cancellation
// cannot interrupt deletion and the lock wait consumes none of the budget.
func (h *Handler) deleteFusionResult(ctx context.Context, userID, id string) error {
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer deleteCancel()

	h.cleanupActivityFiles(deleteCtx, userID, id)

	// Stream deletion can fail independently of activity deletion.
	if err := h.DB.DeleteStreamsLocked(deleteCtx, id); err != nil {
		slog.Warn("revert-fusion: delete streams failed (continuing with activity delete)", "error", err)
	}

	err := h.DB.DeleteActivity(deleteCtx, userID, id)
	if errors.Is(err, database.ErrActivityNotFound) {
		return nil
	}
	return err
}

// refreshRevertedFusionGear recomputes gear usage totals after fusion
// memberships have been removed and deletion has been attempted.
func (h *Handler) refreshRevertedFusionGear(ctx context.Context, userID, mergedID string, sourceIDs, gearIDs []string, snapshotFailed bool) {
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if !snapshotFailed {
		if err := h.DB.RefreshGearUsageForIDs(refreshCtx, userID, gearIDs); err != nil {
			slog.Warn("revert-fusion: refresh gear usage failed", "id", mergedID, "error", err)
		}
		return
	}
	fallbackIDs := append(slices.Clone(sourceIDs), mergedID)
	if _, err := h.DB.RefreshGearUsageForActivities(refreshCtx, userID, fallbackIDs); err != nil {
		slog.Warn("revert-fusion: fallback refresh gear usage failed", "id", mergedID, "error", err)
	}
}

func (h *Handler) invalidateRevertedFusion(ctx context.Context, userID, id string) {
	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cacheCancel()
	if err := h.DB.DeleteFusionCandidatesForActivity(cacheCtx, id); err != nil {
		slog.Warn("revert-fusion: delete cached candidates failed", "id", id, "error", err)
	}
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
}

// Recompute sequentially to avoid competing for the same user lock.
func (h *Handler) scheduleFusionSourceEfforts(id string, sourceIDs []string) {
	if h.BestEfforts == nil || len(sourceIDs) == 0 {
		return
	}
	restoreIDs := append([]string(nil), sourceIDs...)
	svc := h.BestEfforts
	shutdown.Go("best-efforts-fusion-restore:"+id, func(bgCtx context.Context) {
		jobCtx, jobCancel := context.WithTimeout(bgCtx, 2*time.Minute)
		defer jobCancel()
		for _, actID := range restoreIDs {
			if jobCtx.Err() != nil {
				return
			}

			h.restoreFusionEffort(jobCtx, svc, actID)
		}
	})
}

func (h *Handler) restoreFusionEffort(ctx context.Context, svc *bestefforts.Service, targetID string) {
	unlockRestore, err := h.DB.AcquireActivityPostProcessLock(ctx, targetID)
	if err != nil {
		slog.Warn("revert-fusion: acquire postprocess lock for best efforts failed", "id", targetID, "error", err)
		return
	}
	defer unlockRestore()

	info, err := h.DB.GetBestEffortActivityInfo(ctx, targetID)
	if err != nil {
		slog.Warn("revert-fusion: get best effort info failed", "id", targetID, "error", err)
		return
	}
	if info == nil {
		return
	}
	stream, _, err := h.DB.GetEffectiveStreamPoints(ctx, targetID)
	if err != nil {
		slog.Warn("revert-fusion: get stream points failed", "id", targetID, "error", err)
		return
	}
	if _, err := svc.ComputeForActivity(ctx, *info, stream); err != nil {
		slog.Warn("revert-fusion: compute best efforts failed", "id", targetID, "error", err)
	}
}
