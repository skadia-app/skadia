package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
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
		writeFusionTxError(w, r, err, "failed to resolve recordings")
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
		writeFusionTxError(w, r, err, "failed to begin transaction")
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	input, ok = input.lockSourcesTx(w, r, tx, ids)
	if !ok {
		return
	}

	merged, err := createMergedActivity(ctx, tx, input.metadataSource)
	if err != nil {
		writeFusionTxError(w, r, err, "failed to create merged activity")
		return
	}

	earlyWarnings, err := applyFusionMetadataOverrides(ctx, tx, merged.ID, input.metadataSource.ID, req.FieldMap, input.activities)
	if err != nil {
		writeFusionTxError(w, r, err, "failed to apply metadata overrides")
		return
	}
	sportChanged, err := input.applySport(ctx, tx, h.DB, merged.ID)
	if err != nil {
		if req.Sport == nil || database.IsRecordingGroupBusy(err) {
			writeFusionTxError(w, r, err, "failed to apply sport choice")
		} else {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		}
		return
	}
	// After the sport selection: it may lift an exclusion.
	if err := applyFusionDisplaySettings(ctx, tx, merged.ID, ids, req.appliesSport()); err != nil {
		writeFusionTxError(w, r, err, "failed to apply display settings")
		return
	}

	if err := h.mergeFusionStreamsTx(ctx, tx, input, merged.ID); err != nil {
		writeFusionTxError(w, r, err, err.public)
		return
	}

	fp := input.finalizeParams(merged)
	fp.sportChanged = sportChanged
	// Workshop eligibility depends on the start of the merged timeline.
	if err := updateFusionWindowTx(ctx, tx, &fp); err != nil {
		writeFusionTxError(w, r, err, "failed to determine recording window")
		return
	}
	mergeWarnings, mergedTotals, err := h.applyFusionTxExtras(ctx, tx, fp)
	if err != nil {
		writeFusionTxError(w, r, err, "merge finalization failed: "+publicerr.Text(err))
		return
	}
	mergeWarnings = append(earlyWarnings, mergeWarnings...)

	if err := input.hideFusionSourcesTx(ctx, tx, merged.ID); err != nil {
		writeFusionTxError(w, r, err, "hide sources failed: "+publicerr.Text(err))
		return
	}
	startRecompute, err := h.recordFusionMembershipsTx(ctx, tx, input, merged.ID)
	if err != nil {
		writeFusionTxError(w, r, err, publicerr.Text(err))
		return
	}

	totalsChange, ok := h.commitFusionResult(w, r, tx, input, &fp, mergedTotals)
	if !ok {
		return
	}
	unlock()
	mergeWarnings = h.finishCommittedFusion(ctx, fp, totalsChange, startRecompute, mergeWarnings)

	slog.Info("fusion-merge: completed", "new_id", merged.ID, "sources", req.Sources)
	httputil.WriteJSON(w, http.StatusCreated, fusionMergeResponse{
		ID:             merged.ID,
		Warnings:       fusionWarningMessages(mergeWarnings),
		WarningDetails: mergeWarnings,
	})
}

// A lock conflict rolls back the entire merge, including conflicts inside
// optional savepoints. The client can retry the same choice.
func writeFusionTxError(w http.ResponseWriter, r *http.Request, err error, message string) {
	if database.IsRecordingGroupBusy(err) {
		writeFusionConflict(w, r, fusionCodeBusy, "recordings are being updated")
		return
	}
	slog.Error("fusion-merge: transaction failed", "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", message, r.URL.Path)
}

// Pin sport tags before the fusion lock for a group or an explicit choice.
func (input *fusionMergeInput) lockSourcesTx(w http.ResponseWriter, r *http.Request, tx pgx.Tx, ids []string) (*fusionMergeInput, bool) {
	ctx, req, userID := r.Context(), input.req, input.userID
	if req.appliesSport() {
		if err := database.LockSportChoiceTx(ctx, tx, userID); err != nil {
			writeFusionTxError(w, r, err, "failed to lock sport choice")
			return nil, false
		}
	}
	lockAcquired, err := database.TryFusionLockTx(ctx, tx, userID)
	if err != nil {
		writeFusionTxError(w, r, err, "fusion advisory lock: "+publicerr.Text(err))
		return nil, false
	}
	if !lockAcquired {
		slog.Warn("fusion-merge: advisory lock contention — another merge in progress for this user", "user_id", userID)
		writeFusionConflict(w, r, fusionCodeBusy, "another fusion operation is already in progress for this user")
		return nil, false
	}

	if err := database.LockFusionStreamsTx(ctx, tx, ids); err != nil {
		writeFusionTxError(w, r, err, "failed to lock recordings")
		return nil, false
	}
	if !input.checkSourcesTx(w, r, tx) {
		return nil, false
	}
	acquired, err := database.TryLockWorkshopAssignmentsTx(ctx, tx, userID)
	if err != nil {
		writeFusionTxError(w, r, err, "failed to lock gear assignments")
		return nil, false
	}
	if !acquired {
		writeFusionConflict(w, r, "workshop_busy", "gear is being updated, retry fusion")
		return nil, false
	}
	// The preflight used unlocked rows. Repeat the source selection from
	// locked metadata before using any field, time range or file reference.
	acts, err := database.LoadLockedFusionSourcesTx(ctx, tx, userID, req.Sources, ids)
	if err != nil {
		slog.Warn("fusion-merge: pin sources failed", "error", err)
		writeFusionConflict(w, r, fusionCodeBusy, "recordings changed during merge")
		return nil, false
	}
	locked, ok := selectFusionSources(w, r, userID, req, acts)
	if !ok || !req.hasGroup() || req.Sport != nil {
		return locked, ok
	}
	locked.inheritedSport, err = database.PrimaryRecordingSportTx(ctx, tx, userID, *req.GroupID)
	if err != nil {
		writeFusionTxError(w, r, err, "failed to read the primary recording sport")
		return nil, false
	}
	return locked, true
}

// The sport, any new moving time and both refresh requests must all be
// durable before the merged file can be attached.
func (h *Handler) commitFusionResult(w http.ResponseWriter, r *http.Request, tx pgx.Tx, input *fusionMergeInput, fp *fusionFinalizeParams, mergedTotals *database.FileTotals) (database.TotalsChange, bool) {
	ctx, req, userID, merged := r.Context(), input.req, input.userID, fp.merged
	// Evaluate the final window and memberships. Only a single GPS source
	// can supply a distance decision.
	gpsSourceID := req.FieldMap["gps"]
	if gpsSourceID == "fuse" {
		gpsSourceID = ""
	}
	if req.appliesSport() {
		queued, err := database.ApplyFusionSportTx(ctx, tx, input.metadataSource, merged.ID, mergedTotals)
		if err != nil {
			writeFusionTxError(w, r, err, "failed to apply sport to merged recording")
			return database.TotalsChange{}, false
		}
		if queued {
			fp.sportChanged = append(fp.sportChanged, merged.ID)
		}
	}
	totalsChange, err := h.applyFusionTotals(ctx, tx, merged.ID, gpsSourceID, mergedTotals)
	if err != nil {
		writeFusionTxError(w, r, err, "apply totals failed")
		return database.TotalsChange{}, false
	}

	// Last, because every other request for the activity starts the job at once.
	if err := database.QueueFusionResultTx(ctx, tx, userID, merged.ID); err != nil {
		writeFusionTxError(w, r, err, "failed to queue the recompute")
		return database.TotalsChange{}, false
	}
	if req.hasGroup() {
		err = database.FinishGroupSportTx(ctx, tx, userID)
	} else if req.Sport != nil {
		err = database.CheckGroupRestoreTx(ctx, tx, userID)
	}
	if err != nil {
		writeFusionTxError(w, r, err, "failed to check restore before sport choice")
		return database.TotalsChange{}, false
	}
	if err := tx.Commit(ctx); err != nil {
		writeFusionTxError(w, r, err, "failed to commit transaction")
		return database.TotalsChange{}, false
	}
	return totalsChange, true
}

func (h *Handler) finishCommittedFusion(ctx context.Context, fp fusionFinalizeParams, totalsChange database.TotalsChange, startRecompute bool, mergeWarnings []fusionWarning) []fusionWarning {
	userID, merged := fp.userID, fp.merged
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
	gearActivityIDs := append([]string{merged.ID}, fp.allSourceIDs...)
	gearCtx, cancelGearRefresh := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	if _, err := h.DB.RefreshGearUsageForActivityVisibilityChange(gearCtx, gearActivityIDs, userID); err != nil {
		slog.Warn("fusion-merge: refresh gear usage failed", "merged_id", merged.ID, "error", err)
	}
	cancelGearRefresh()

	if startRecompute {
		h.DB.StartQueuedRecompute(ctx, userID)
	}

	// After commit, the supervisor owns cleanup independently of the request.
	shutdown.Go(fusionCleanupTask(merged.ID), func(bgCtx context.Context) {
		h.postCommitFusionCleanup(dbaccount.InheritWork(bgCtx, dbaccount.As(ctx, userID)), fp)
	})

	h.DB.StartCountingRefresh(ctx, userID)

	return mergeWarnings
}
