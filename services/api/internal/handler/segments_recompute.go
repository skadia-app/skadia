package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

type segmentOperationRequest struct {
	OperationID string `json:"operation_id"`
}

func decodeSegmentOperationID(r *http.Request, fallbackPrefix string) (string, error) {
	var req segmentOperationRequest
	if r.Body != nil {
		err := json.NewDecoder(r.Body).Decode(&req)
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
	}
	if strings.TrimSpace(req.OperationID) != "" {
		return strings.TrimSpace(req.OperationID), nil
	}
	return fallbackPrefix + ":" + uuid.NewString(), nil
}

// segmentRecomputeKindKey marks a segment_recompute row in its metadata
// with what it recomputes. Rows without it are older and stood for matching
// all of the user's activities on the segment again.
const segmentRecomputeKindKey = "segment_recompute_kind"

// segmentRecomputeEffortRanks is the kind of a row that only refreshes the
// ranks and counts of a segment (public→private switch).
const segmentRecomputeEffortRanks = "effort_ranks"

// insertSegmentRanksJob inserts the running segment_recompute row of a
// rank refresh, marked so that a takeover can tell it from the older rows of
// this type. The insert does not end with the context of the caller, see
// jobInsertContext.
func (h *Handler) insertSegmentRanksJob(parent context.Context, userID, segmentID, name string) (string, error) {
	ctx, cancel := jobInsertContext(parent)
	defer cancel()
	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	jobID, err := h.DB.InsertBackgroundJobTx(ctx, tx, userID, "segment_recompute", &segmentID, &name, 1)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE background_jobs
		   SET metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
		 WHERE id = $1`, jobID, segmentRecomputeKindKey, segmentRecomputeEffortRanks); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return jobID, nil
}

// runSegmentToPrivateRecompute refreshes ranks and counts of a segment that
// became private. Its job type segment_recompute is resumable: when the
// process stops or loses the row, the row stays running for the takeover.
func (h *Handler) runSegmentToPrivateRecompute(ctx context.Context, jobID, segmentID string) {
	err := h.DB.UpdateSegmentEffortRanks(ctx, segmentID)
	if keepRowForHandOver(ctx) {
		slog.Info("update segment: recompute stopped, left for resume", "job_id", jobID, "segment_id", segmentID)
		return
	}
	if err != nil {
		slog.Warn("update segment: recompute after public→private failed", "segment_id", segmentID, "error", err)
	}
	_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, err != nil || ctx.Err() != nil, legacyJobErrorText(ctx, err))
}

// recomputeSegmentEffortsForActivity matches an activity against a single
// segment and refreshes the ranks there. The refresh is idempotent and may
// fail without harm to the efforts. Lifts imported from map data keep their
// efforts; the lift detection replaces them.
func (h *Handler) recomputeSegmentEffortsForActivity(ctx context.Context, segmentID, activityID, userID string) error {
	scope := database.SegmentMatchScope{ActivityID: activityID, UserID: userID, SegmentIDs: []string{segmentID}}
	if _, err := replaceSegmentEfforts(ctx, h.DB, scope, nil); err != nil {
		return err
	}
	if err := h.DB.UpdateSegmentEffortRanks(ctx, segmentID); err != nil {
		slog.Warn("segment recompute: update ranks failed",
			"segment_id", segmentID, "activity_id", activityID, "error", err)
	}
	return nil
}

// recomputeSegmentEffortsForActivityInRun matches the claimed activity of a
// recalculation run and ends it. New runs of lifts imported from map data are
// refused, but older ones may still be queued; they end without a change.
func (h *Handler) recomputeSegmentEffortsForActivityInRun(ctx context.Context, claim database.SegmentRecalculationActivityClaim) error {
	scope := database.SegmentMatchScope{ActivityID: claim.ActivityID, UserID: claim.UserID, SegmentIDs: []string{claim.SegmentID}, IncludeHidden: true}
	_, err := replaceSegmentEfforts(ctx, h.DB, scope, &claim)
	return err
}

// refreshRecalculatedSegment refreshes the ranks and observations of a run's
// segment once the run is finished, and now and then before that. Ranks cover
// all efforts; observation rebuilding is limited to the newest 1000 active
// efforts, so older efforts may still lack observations. Batching avoids
// repeated segment-wide work after every activity. The final refresh also
// takes place while the process is stopping.
func (h *Handler) refreshRecalculatedSegment(ctx context.Context, claim database.SegmentRecalculationActivityClaim) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	due, err := h.DB.SegmentRecalculationRefreshDue(ctx, claim.RunID)
	if err != nil {
		slog.Warn("segment recalculation run: read progress failed", "run_id", claim.RunID, "error", err)
	}
	if !due && err == nil {
		return
	}
	if err := h.DB.RefreshSegmentResults(ctx, claim.SegmentID); err != nil {
		slog.Warn("segment recalculation run: refresh of the segment failed", "segment_id", claim.SegmentID, "error", err)
	}
}

// RecomputeEffortsForActivity matches the activity again after two recordings
// were merged into it, and refreshes the segments concerned.
func (h *Handler) RecomputeEffortsForActivity(ctx context.Context, activityID, userID string) error {
	segmentIDs, err := replaceSegmentEfforts(ctx, h.DB, database.SegmentMatchScope{ActivityID: activityID, UserID: userID}, nil)
	if err != nil {
		return err
	}
	// The efforts on imported lifts stay, but which recording counts for a
	// ride can have changed.
	liftIDs, err := database.ImportedLiftSegmentIDs(ctx, h.DB.Pool, activityID)
	if err != nil {
		return err
	}
	if err := h.DB.RefreshSegmentResults(ctx, append(segmentIDs, liftIDs...)...); err != nil {
		slog.Warn("post-fusion segment recompute: refresh failed", "activity_id", activityID, "error", err)
	}
	return nil
}

// RecomputeSegment queues durable recalculation activities for the caller's
// GPS activities against a single segment.
func (h *Handler) RecomputeSegment(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	isAdmin, _ := r.Context().Value(middleware.IsAdminKey).(bool)
	if !h.requireFeatureAvailable(w, r, capabilities.KeySegmentRecompute) {
		return
	}
	operationID, err := decodeSegmentOperationID(r, "manual-recompute")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid request body", r.URL.Path)
		return
	}

	seg, err := h.DB.GetSegment(r.Context(), id, userID, isAdmin, false)
	if err != nil {
		slog.Error("segment recompute: get segment failed", "segment_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get segment", r.URL.Path)
		return
	}
	if seg == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return
	}

	runID, total, err := h.DB.SeedSegmentRecalculationRun(r.Context(), userID, database.SegmentRecalculationScope{
		SegmentID:       id,
		OwnerUserID:     userID,
		IncludeAllUsers: false,
		OperationID:     operationID,
	}, "manual segment recompute", map[string]any{
		"source":      "manual_recompute",
		"visibility":  "user_visible",
		"entity_name": seg.Name,
	})
	if writeImportedLiftError(w, r, err) {
		return
	}
	if errors.Is(err, database.ErrSegmentNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("segment recompute: seed recalculation run failed", "segment_id", id, "user_id", userID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to queue recompute", r.URL.Path)
		return
	}
	h.startSegmentRecalculationRuns("manual-segment-recompute")

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status":           "recompute queued",
		"run_id":           runID,
		"total_activities": total,
		"segment_name":     seg.Name,
	})
}
