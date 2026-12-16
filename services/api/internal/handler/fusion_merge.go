package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// ErrAlreadyFused is returned when a FusionMerge attempt includes a source
// activity that is already a member of another merged activity. The preflight
// check inside each merge tx (after advisory-lock acquisition) rejects this
// case, which protects against concurrent merges of the same [A, B] set.
var ErrAlreadyFused = errors.New("one or more sources already belong to a fusion")

// fusionMergeResponse is the JSON body returned by FusionMerge on success.
// Warnings carries non-fatal issues (gear copy failed, title-source nil, etc.)
// that the frontend should surface to the user via toast. The field is omitted
// when empty so clients that only read "id" continue to work unchanged.
type fusionMergeResponse struct {
	ID       string   `json:"id"`
	Warnings []string `json:"warnings,omitempty"`
}

// FusionMergeRequest describes the body for POST /api/v1/fusion-merge (no target).
// All sources are equal — the unified timeline is built from ALL timestamps.
type FusionMergeRequest struct {
	Sources         []string              `json:"sources"`   // all equal, min 2, max 6
	FieldMap        map[string]string     `json:"field_map"` // "hr" → "uuid-B", "gps" → "fuse"
	GPSFusionConfig *GPSFusionConfig      `json:"gps_fusion_config,omitempty"`
	Sport           *FusionSportSelection `json:"sport,omitempty"`
	TitleSource     *string               `json:"title_source,omitempty"`
	TagsMerge       bool                  `json:"tags_merge"`
	TagsSource      *string               `json:"tags_source,omitempty"`
	GearSource      *string               `json:"gear_source,omitempty"`
	FitLevel        bool                  `json:"fit_level"`
	GroupID         *string               `json:"group_id,omitempty"` // if fusing from a recording group
}

type FusionSportSelection struct {
	SportType  string `json:"sport_type"`
	SubType    string `json:"sub_type,omitempty"`
	IsElectric *bool  `json:"is_electric,omitempty"`
	IsIndoor   *bool  `json:"is_indoor,omitempty"`
	IsVirtual  *bool  `json:"is_virtual,omitempty"`
}

// Merge and revert share a non-blocking, transaction-scoped lock. The
// caller reports contention as a conflict and holds the lock through commit.
func tryFusionLockTx(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	key := dbutil.AdvisoryLockKey("fusion:" + userID)
	var acquired bool
	err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&acquired)
	return acquired, err
}

// FusionMerge implements the unified-timeline merge without a target activity.
// POST /api/v1/fusion-merge
// 409 split_in_progress while a split in one step of a source is pending or
// running.
func (h *Handler) FusionMerge(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	input, ok := h.prepareFusionMerge(w, r, userID)
	if !ok {
		return
	}
	req := input.req
	ctx := r.Context()

	tx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("fusion-merge: begin transaction failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to begin transaction", r.URL.Path)
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	lockAcquired, err := tryFusionLockTx(ctx, tx, userID)
	if err != nil {
		slog.Error("fusion-merge: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "fusion advisory lock: "+err.Error(), r.URL.Path)
		return
	}
	if !lockAcquired {
		slog.Warn("fusion-merge: advisory lock contention — another merge in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return
	}

	if !input.checkSourcesTx(w, r, tx) {
		return
	}

	merged, err := createMergedActivity(ctx, tx, input.metadataSource)
	if err != nil {
		slog.Error("fusion-merge: create merged activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create merged activity", r.URL.Path)
		return
	}

	earlyWarnings, err := applyFusionMetadataOverrides(ctx, tx, merged.ID, input.metadataSource.ID, req.FieldMap, input.activities)
	if err != nil {
		slog.Error("fusion-merge: metadata overrides failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to apply metadata overrides", r.URL.Path)
		return
	}
	if err := applyFusionSportSelection(ctx, tx, h.DB, merged.ID, req.Sport, req.GroupID); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	if err := h.mergeFusionStreamsTx(ctx, tx, input, merged.ID); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	fp := input.finalizeParams(merged)
	mergeWarnings, mergedTotals, err := h.applyFusionTxExtras(ctx, tx, fp)
	if err != nil {
		slog.Error("fusion-merge: applyFusionTxExtras failed, rolling back", "merged_id", merged.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "merge finalization failed: "+err.Error(), r.URL.Path)
		return
	}
	mergeWarnings = append(earlyWarnings, mergeWarnings...)

	if err := input.hideFusionSourcesTx(ctx, tx, merged.ID); err != nil {
		slog.Error("fusion-merge: hide sources failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "hide sources failed: "+err.Error(), r.URL.Path)
		return
	}
	updateFusionWindowTx(ctx, tx, merged.ID)
	groups, err := h.recordFusionMembershipsTx(ctx, tx, input, merged.ID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}
	fp.groupFlagsBefore = groups.before

	// Evaluate the final window and memberships. Only a single GPS source
	// can supply a distance decision.
	gpsSourceID := req.FieldMap["gps"]
	if gpsSourceID == "fuse" {
		gpsSourceID = ""
	}
	totalsChange, err := h.applyFusionTotals(ctx, tx, merged.ID, gpsSourceID, mergedTotals)
	if err != nil {
		slog.Error("fusion-merge: apply totals failed", "merged_id", merged.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "apply totals failed", r.URL.Path)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		slog.Error("fusion-merge: commit transaction failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to commit transaction", r.URL.Path)
		return
	}
	if err := h.DB.AfterTotalsChange(ctx, totalsChange); err != nil {
		slog.Warn("fusion-merge: refresh after totals change failed", "merged_id", merged.ID, "error", err)
	}
	if groups.startRecompute {
		h.DB.StartQueuedRecompute(ctx, userID)
	}

	// After commit, the supervisor owns cleanup independently of the request.
	shutdown.Go("post-commit-fusion-cleanup:"+merged.ID, func(bgCtx context.Context) {
		h.postCommitFusionCleanup(bgCtx, fp)
	})

	slog.Info("fusion-merge: completed", "new_id", merged.ID, "sources", req.Sources)
	httputil.WriteJSON(w, http.StatusCreated, fusionMergeResponse{
		ID:       merged.ID,
		Warnings: mergeWarnings,
	})
}

// RevertFusion löscht eine Fusion-Ergebnis-Aktivität und stellt die Quellen wieder her.
// POST /api/v1/activities/{id}/revert-fusion
func (h *Handler) RevertFusion(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	ctx := r.Context()

	activity, err := h.DB.GetActivity(ctx, id)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Pre-check OUTSIDE the advisory lock for fast-path rejection of non-fusion
	// activities. Running on db.Pool (READ COMMITTED) means this is *best-effort*:
	// a concurrent RevertFusion that just committed will be seen as either empty
	// (→ 400 "not a fusion") or non-empty (→ acquire lock → re-read empty → 409
	// Conflict). Both responses are correct; clients should treat 400/409 as
	// "this fusion is already being reverted or doesn't exist anymore".
	// The authoritative check is inside the advisory lock on the GetFusionMembershipsForMergedTx
	// call below (after pg_advisory_xact_lock).
	// user_id filter: defense-in-depth — a second call-site that omits the prior GetActivity
	// ownership check must not be able to observe another user's memberships.
	var preCheckCount int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships
		 WHERE merged_id = $1 AND user_id = $2`,
		id, userID,
	).Scan(&preCheckCount); err != nil {
		slog.Error("revert-fusion: pre-check get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return
	}
	if preCheckCount == 0 {
		// No memberships outside the lock → definitively not a fusion result.
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity is not a fusion result", r.URL.Path)
		return
	}

	// Best-effort cancel any same-pod postCommitFusionCleanup before acquiring
	// the outer per-activity postprocess lock so we don't wait for remaining
	// enrichment phases. Acquiring activity_postprocess:<id> BEFORE flipTx
	// ensures no DB state is mutated if waiting is cancelled or times out,
	// prevents flipTx from racing with DeleteActivity or postCommitFusionCleanup,
	// and preserves the acyclic lock order activity_postprocess -> fusion:<user>
	// (non-blocking try-xact) -> activity_streams.
	shutdown.Cancel("post-commit-fusion-cleanup:" + id)
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if lockErr != nil {
		slog.Error("revert-fusion: acquire postprocess lock failed", "id", id, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock fusion result", r.URL.Path)
		return
	}
	defer unlockPostProcess()

	// ── Atomic state-flip: parent_id + memberships ────────────────────────────
	// Advisory lock MUST be acquired BEFORE re-reading memberships to eliminate the
	// race between concurrent RevertFusion calls for the same user:
	//   Without the lock-before-reread, two concurrent requests can both read non-empty
	//   memberships, both enter the flip, and the second hits a 500 on DeleteActivity
	//   (already deleted by the first). With the lock-before-reread, the second request
	//   reads empty memberships under the lock and returns 409 Conflict (idempotent).
	flipTx, err := h.beginTx(ctx)
	if err != nil {
		slog.Error("revert-fusion: begin tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to begin revert tx", r.URL.Path)
		return
	}
	defer flipTx.Rollback(ctx)

	// pg_try_advisory_xact_lock returns immediately: true = lock acquired, false = contention.
	// On contention we return 409 immediately instead of blocking the connection indefinitely.
	revertLockAcquired, err := tryFusionLockTx(ctx, flipTx, userID)
	if err != nil {
		slog.Error("revert-fusion: advisory lock query failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lock failed", r.URL.Path)
		return
	}
	if !revertLockAcquired {
		slog.Warn("revert-fusion: advisory lock contention — another fusion operation in progress for this user", "user_id", userID)
		httputil.WriteError(w, http.StatusConflict, "Conflict", "another fusion operation is already in progress for this user", r.URL.Path)
		return
	}

	// Re-read memberships INSIDE the advisory lock.
	// If empty now but non-empty in the pre-check, a concurrent revert completed
	// while we were waiting for the lock — return 409 Conflict (idempotent).
	memberships, err := h.DB.GetFusionMembershipsForMergedTx(ctx, flipTx, id)
	if err != nil {
		slog.Error("revert-fusion: get memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "get memberships failed", r.URL.Path)
		return
	}
	if len(memberships) == 0 {
		// Pre-check had memberships; under-lock they are gone — concurrent revert won.
		httputil.WriteError(w, http.StatusConflict, "Conflict", "activity already reverted by concurrent request", r.URL.Path)
		return
	}

	// Collect source IDs via zwei Wege:
	// 1. parent_id-Query (V1-Sources haben parent_id = id) — must run inside lock TX
	// 2. Memberships already read above (V2-Sources haben parent_id=NULL)
	seenIDs := make(map[string]struct{})
	var sourceIDs []string

	// Weg 1: parent_id (V1) — read inside the TX so we see consistent state
	v1Rows, qErr := flipTx.Query(ctx,
		`SELECT id FROM activities WHERE parent_id = $1 AND user_id = $2`, id, userID,
	)
	if qErr != nil {
		slog.Error("revert-fusion: query parent_id children failed", "merged_id", id, "error", qErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "query V1 sources failed", r.URL.Path)
		return
	}
	for v1Rows.Next() {
		var sid string
		if err := v1Rows.Scan(&sid); err == nil {
			if _, dup := seenIDs[sid]; !dup {
				seenIDs[sid] = struct{}{}
				sourceIDs = append(sourceIDs, sid)
			}
		}
	}
	v1Rows.Close()

	// Weg 2: Memberships (V2 — sources haben keine parent_id)
	for _, m := range memberships {
		if _, dup := seenIDs[m.SourceID]; !dup {
			seenIDs[m.SourceID] = struct{}{}
			sourceIDs = append(sourceIDs, m.SourceID)
		}
	}

	// (a) Only undo links to this fusion. A group-mode membership may
	// predate the leg guard and still have its original multisport parent.
	// NOT EXISTS guard: if a source is also referenced by another fusion (merged_id != id),
	// its parent_id is left unchanged — it remains hidden under that other merged activity.
	// The cross-fusion guard reads activity_fusion_memberships directly.
	if len(sourceIDs) > 0 {
		if _, err := flipTx.Exec(ctx,
			`UPDATE activities SET parent_id = NULL
			 WHERE id = ANY($1) AND user_id = $2 AND parent_id = $3::uuid
			   AND NOT EXISTS (
			       SELECT 1 FROM activity_fusion_memberships
			       WHERE source_id = activities.id AND merged_id != $3::uuid
			   )`,
			sourceIDs, userID, id,
		); err != nil {
			slog.Error("revert-fusion: reset V2 sources failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "reset V2 failed", r.URL.Path)
			return
		}
	}

	// (b) Reset parent_id on any source that still points at the merged activity.
	// Applies to both V1 (always set parent_id=merged on sources) and V2-legacy-mode
	// (the default V2 path without group context, which also sets parent_id).
	// For V2-group-mode (group_id in the request), parent_id was never set and this UPDATE is a no-op.
	// CASCADE on DELETE activities removes the fusion from recording_group_members; the DEFERRED
	// trigger recomputes is_group_secondary + primary_activity_id.
	if _, err := flipTx.Exec(ctx,
		`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore V1 sources failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "restore V1 failed", r.URL.Path)
		return
	}

	// (c) Restore photos to their original source activities so the subsequent
	// DeleteActivity(mergedID) does NOT CASCADE-delete them. Runs inside flipTx to
	// preserve atomicity — if the restore fails the entire revert rolls back, memberships
	// remain intact, and the user gets a 500 they can retry. Photos without
	// source_activity_id (uploaded directly to the merged activity, not reassigned during
	// fusion) have no origin to restore to and will be CASCADE-deleted when the merged
	// activity row is deleted post-commit.
	// user_id filter: defense-in-depth, mirrors the copyRelatedTablesUnion reassign.
	if _, err := flipTx.Exec(ctx,
		`UPDATE activity_photos
		 SET activity_id = source_activity_id,
		     source_activity_id = NULL
		 WHERE activity_id = $1
		   AND user_id = $2
		   AND source_activity_id IS NOT NULL`,
		id, userID,
	); err != nil {
		slog.Error("revert-fusion: restore photos failed", "merged_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error",
			"restore photos failed", r.URL.Path)
		return
	}

	// (d) Memberships DELETE runs before DeleteActivity so RevertFusion leaves the DB in a
	// consistent state for any observer (tests, operators) between the two steps.
	if err := database.DeleteFusionMembershipsForMerged(ctx, flipTx, id); err != nil {
		slog.Error("revert-fusion: delete memberships failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "delete memberships failed", r.URL.Path)
		return
	}

	// Commit — parent_id flip + photo-restore + memberships-delete happen atomically.
	// Post-commit work (cleanupActivityFiles, DELETE streams, DeleteActivity,
	// candidate + cache invalidation, best-efforts recompute) runs outside the tx.
	// If the process crashes after this Commit but before DeleteActivity the merged
	// activity is orphaned — the Exit-Gate SQL (Task 8) detects this; recovery is manual.
	if err := flipTx.Commit(ctx); err != nil {
		slog.Error("revert-fusion: commit flip tx failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "commit failed", r.URL.Path)
		return
	}

	// Use a fresh bounded non-cancellable context after flipTx has committed so
	// a client disconnect cannot orphan the merged activity row, and lock wait
	// time never consumes the file/stream/row deletion budget.
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer deleteCancel()

	// Clean up ShadowFS files before deleting the fusion result.
	h.cleanupActivityFiles(deleteCtx, userID, id)

	// Delete streams explicitly under the activity's stream lock before deleting
	// the activity row (reliable on compressed TimescaleDB chunks). Non-fatal:
	// activity deletion is still attempted on error.
	if err := h.DB.DeleteStreamsLocked(deleteCtx, id); err != nil {
		slog.Warn("revert-fusion: delete streams failed (continuing with activity delete)", "error", err)
	}

	// Delete the merged activity row; activities whose group decision uses
	// it as source are queued for a re-check in the same transaction. Treat
	// ErrActivityNotFound as idempotent success in case an out-of-band
	// deletion removed the row already.
	if err := h.DB.DeleteActivity(deleteCtx, userID, id); err != nil && !errors.Is(err, database.ErrActivityNotFound) {
		slog.Error("revert-fusion: delete result failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete fusion result", r.URL.Path)
		return
	}
	unlockPostProcess()

	// Remove cached fusion candidate entries and invalidate heatmap coverage
	// cache using a fresh short budget independent of deletion duration.
	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cacheCancel()
	if err := h.DB.DeleteFusionCandidatesForActivity(cacheCtx, id); err != nil {
		slog.Warn("revert-fusion: delete cached candidates failed", "id", id, "error", err)
	}
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)

	// Recompute best efforts for restored source activities sequentially in a
	// single background job to avoid competing for the same user lock.
	if h.BestEfforts != nil && len(sourceIDs) > 0 {
		restoreIDs := append([]string(nil), sourceIDs...)
		svc := h.BestEfforts
		shutdown.Go("best-efforts-fusion-restore:"+id, func(bgCtx context.Context) {
			jobCtx, jobCancel := context.WithTimeout(bgCtx, 2*time.Minute)
			defer jobCancel()
			for _, actID := range restoreIDs {
				if jobCtx.Err() != nil {
					return
				}
				func(targetID string) {
					unlockRestore, err := h.DB.AcquireActivityPostProcessLock(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: acquire postprocess lock for best efforts failed", "id", targetID, "error", err)
						return
					}
					defer unlockRestore()

					info, err := h.DB.GetBestEffortActivityInfo(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: get best effort info failed", "id", targetID, "error", err)
						return
					}
					if info == nil {
						return
					}
					stream, _, err := h.DB.GetEffectiveStreamPoints(jobCtx, targetID)
					if err != nil {
						slog.Warn("revert-fusion: get stream points failed", "id", targetID, "error", err)
						return
					}
					if _, err := svc.ComputeForActivity(jobCtx, *info, stream); err != nil {
						slog.Warn("revert-fusion: compute best efforts failed", "id", targetID, "error", err)
					}
				}(actID)
			}
		})
	}

	w.WriteHeader(http.StatusNoContent)
}
