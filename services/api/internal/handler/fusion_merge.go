package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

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
// in plain English, WarningDetails the same issues in the same order with a
// code that a client can translate. Both are omitted when empty so clients
// that only read "id" continue to work unchanged.
type fusionMergeResponse struct {
	ID             string          `json:"id"`
	Warnings       []string        `json:"warnings,omitempty"`
	WarningDetails []fusionWarning `json:"warning_details,omitempty"`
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

	ids, err := database.FusionSourceIDs(ctx, h.DB.Pool, userID, req.Sources)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to resolve recordings", r.URL.Path)
		return
	}
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	unlock, err := h.DB.AcquireActivityPostProcessLocks(lockCtx, append(ids, "!multisport:"+userID))
	cancel()
	if err != nil {
		writeFusionConflict(w, r, fusionCodeBusy, "recordings are being updated")
		return
	}
	defer unlock()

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
		writeFusionConflict(w, r, fusionCodeBusy, "another fusion operation is already in progress for this user")
		return
	}

	if err := database.LockFusionStreamsTx(ctx, tx, ids); err != nil {
		slog.Error("fusion-merge: lock source streams failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to lock recordings", r.URL.Path)
		return
	}
	if !input.checkSourcesTx(w, r, tx) {
		return
	}
	acquired, err := database.TryLockWorkshopAssignmentsTx(ctx, tx, userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to lock gear assignments", r.URL.Path)
		return
	}
	if !acquired {
		writeFusionConflict(w, r, "workshop_busy", "gear is being updated, retry fusion")
		return
	}
	// The preflight used unlocked rows. Repeat the source selection from
	// locked metadata before using any field, time range or file reference.
	acts, err := database.LoadLockedFusionSourcesTx(ctx, tx, userID, req.Sources, ids)
	if err != nil {
		slog.Warn("fusion-merge: pin sources failed", "error", err)
		writeFusionConflict(w, r, fusionCodeBusy, "recordings changed during merge")
		return
	}
	input, ok = selectFusionSources(w, r, userID, req, acts)
	if !ok {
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
	sportChanged, err := applyFusionSportSelection(ctx, tx, h.DB, merged.ID, req.Sport, req.GroupID)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	// After the sport selection: it may lift an exclusion.
	if err := applyFusionDisplaySettings(ctx, tx, merged.ID, ids, req.Sport != nil); err != nil {
		slog.Error("fusion-merge: apply display settings failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to apply display settings", r.URL.Path)
		return
	}

	if err := h.mergeFusionStreamsTx(ctx, tx, input, merged.ID); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	fp := input.finalizeParams(merged)
	fp.sportChanged = sportChanged
	// Workshop eligibility depends on the start of the merged timeline.
	if err := updateFusionWindowTx(ctx, tx, &fp); err != nil {
		slog.Error("fusion-merge: determine window failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to determine recording window", r.URL.Path)
		return
	}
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
	unlock()
	if fp.fitLevel {
		// Keep attachment independent of HTTP cancellation after commit, but
		// report its outcome to the caller before returning the merge result.
		// Stay below common proxy timeouts: the merge itself is stored.
		fitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		warnings, err := h.fitLevelMerge(fitCtx, fp)
		cancel()
		mergeWarnings = append(mergeWarnings, warnings...)
		if err != nil {
			slog.Error("fusion-merge: FIT attachment failed", "error", err)
			mergeWarnings = append(mergeWarnings, fusionWarning{Code: "file_not_attached", Message: "The recording was merged, but its FIT file could not be attached."})
		}
	}
	if err := h.DB.AfterTotalsChange(ctx, totalsChange); err != nil {
		slog.Warn("fusion-merge: refresh after totals change failed", "merged_id", merged.ID, "error", err)
	}
	// The committed visibility change affects source assignments and their
	// immediate legs even when no effective metrics changed on the result.
	gearActivityIDs := append([]string{merged.ID}, req.Sources...)
	gearCtx, cancelGearRefresh := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	if _, err := h.DB.RefreshGearUsageForActivityVisibilityChange(gearCtx, gearActivityIDs, userID); err != nil {
		slog.Warn("fusion-merge: refresh gear usage failed", "merged_id", merged.ID, "error", err)
	}
	cancelGearRefresh()

	if groups.startRecompute {
		h.DB.StartQueuedRecompute(ctx, userID)
	}

	// After commit, the supervisor owns cleanup independently of the request.
	shutdown.Go("post-commit-fusion-cleanup:"+merged.ID, func(bgCtx context.Context) {
		h.postCommitFusionCleanup(bgCtx, fp)
	})

	h.scheduleFusionAnalyticsRefresh(userID, "merge:"+merged.ID)

	slog.Info("fusion-merge: completed", "new_id", merged.ID, "sources", req.Sources)
	httputil.WriteJSON(w, http.StatusCreated, fusionMergeResponse{
		ID:             merged.ID,
		Warnings:       fusionWarningMessages(mergeWarnings),
		WarningDetails: mergeWarnings,
	})
}
