package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
// with what it recomputes; without it the row re-matches all of the user's
// activities on the segment.
const segmentRecomputeKindKey = "segment_recompute_kind"

// segmentRecomputeEffortRanks is the kind of a row that only refreshes the
// ranks and counts of a segment (public→private switch).
const segmentRecomputeEffortRanks = "effort_ranks"

// insertSegmentRanksJob inserts the running segment_recompute row of a
// rank refresh, marked so that a takeover resumes it as a rank refresh and
// not as the full re-match the job type otherwise stands for.
func (h *Handler) insertSegmentRanksJob(ctx context.Context, userID, segmentID, name string) (string, error) {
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

// recomputeSegmentEffortsForActivity supersedes and re-matches segment_efforts
// only for a specific (segment_id, activity_id) tuple. Used by
// RecomputeEffortsForActivity (post-fusion cleanup) to avoid the user-wide
// recompute path.
//
// Superseding and inserting are wrapped in a single transaction so that a
// matching failure never leaves the pair with zero active efforts: if the INSERT
// fails, superseding is rolled back and the pre-recompute efforts stay active.
//
// Rank updates happen outside the transaction because they are non-critical and
// idempotent — a partial rank failure does not corrupt effort data.
//
// The caller is responsible for running this inside a shutdown.Go goroutine
// or other long-running context when appropriate.
func (h *Handler) recomputeSegmentEffortsForActivity(ctx context.Context, segmentID, activityID, userID string) error {
	// Load the activity to get sport metadata required by collectSegmentEfforts.
	act, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		return fmt.Errorf("load activity for segment rematch: %w", err)
	}
	if act == nil {
		return fmt.Errorf("activity %s not found for segment rematch", activityID)
	}

	subType := ""
	if act.SubType != nil {
		subType = *act.SubType
	}

	// Collect new efforts in-memory before opening the transaction — all reads
	// and pure computation with no side effects.
	// collectSegmentEfforts applies the same spatial pre-filter as the full
	// recompute path (GetSpatialCandidateSegments) so only the relevant segment
	// will produce efforts for this (activity_id, segment_id) pair.
	allEfforts, checkpointMatches, matchedSegmentIDs, _, _, err := collectSegmentEfforts(ctx, h.DB, activityID, userID, act.SportType, subType, act.GearID, act.StartedAt)
	if err != nil {
		return fmt.Errorf("collect new efforts for segment rematch: %w", err)
	}

	// Filter to only the target segmentID.
	//
	// collectSegmentEfforts may return efforts for all segments that spatially
	// overlap the activity's bbox, not just the requested one.  When the caller
	// loops over N overlapping segments and calls this function for each, the
	// DELETE targets only (segment_id, activity_id) — but inserting the full
	// allEfforts slice would re-insert efforts for segments that were not DELETEd,
	// silently duplicating them.  Primary key uuid-default does not catch this.
	// Filter here to make the function semantics honest: recompute exactly the
	// (segmentID, activityID) tuple.  (R3-1)
	efforts := make([]*model.SegmentEffort, 0, len(allEfforts))
	for _, e := range allEfforts {
		if e.SegmentID == segmentID {
			efforts = append(efforts, e)
		}
	}
	checkpointEfforts := make([]model.CheckpointMatchedEffort, 0, len(checkpointMatches))
	for _, match := range checkpointMatches {
		if match.Effort != nil && match.Effort.SegmentID == segmentID {
			checkpointEfforts = append(checkpointEfforts, match)
		}
	}

	tx, err := h.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("begin segment rematch tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := database.SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(ctx, tx, activityID, userID, []string{segmentID}, efforts, checkpointEfforts, nil, nil, nil); err != nil {
		return fmt.Errorf("supersede efforts for segment+activity: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit segment rematch tx: %w", err)
	}

	// Update ranks outside the transaction — non-critical, idempotent.
	matchedSegmentIDs[segmentID] = struct{}{}
	for segID := range matchedSegmentIDs {
		if err := h.DB.UpdateSegmentEffortRanks(ctx, segID); err != nil {
			slog.Warn("segment recompute: update ranks failed",
				"segment_id", segID, "activity_id", activityID, "error", err)
		}
	}
	return nil
}

func (h *Handler) recomputeSegmentEffortsForActivityInRun(ctx context.Context, claim database.SegmentRecalculationActivityClaim) error {
	act, err := h.DB.GetActivity(ctx, claim.ActivityID)
	if err != nil {
		return fmt.Errorf("load activity for segment recalculation run: %w", err)
	}
	if act == nil {
		return fmt.Errorf("activity %s not found for segment recalculation run", claim.ActivityID)
	}
	subType := ""
	if act.SubType != nil {
		subType = *act.SubType
	}

	allEfforts, checkpointMatches, _, _, _, err := collectSegmentEfforts(ctx, h.DB, claim.ActivityID, claim.UserID, act.SportType, subType, act.GearID, act.StartedAt)
	if err != nil {
		return fmt.Errorf("collect efforts for segment recalculation run: %w", err)
	}
	efforts := make([]*model.SegmentEffort, 0, len(allEfforts))
	for _, e := range allEfforts {
		if e.SegmentID == claim.SegmentID {
			efforts = append(efforts, e)
		}
	}
	checkpointEfforts := make([]model.CheckpointMatchedEffort, 0, len(checkpointMatches))
	for _, match := range checkpointMatches {
		if match.Effort != nil && match.Effort.SegmentID == claim.SegmentID {
			checkpointEfforts = append(checkpointEfforts, match)
		}
	}

	tx, err := h.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("begin segment recalculation activity tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := database.ValidateSegmentRecalculationActivityClaimTx(ctx, tx, claim); err != nil {
		return err
	}
	result, err := database.SupersedeSegmentEffortsForActivitySegmentsWithCheckpointTx(ctx, tx, claim.ActivityID, claim.UserID, []string{claim.SegmentID}, efforts, checkpointEfforts, &claim.RunID, claim.FromAt, claim.UntilAt)
	if err != nil {
		return fmt.Errorf("supersede segment recalculation activity: %w", err)
	}
	if err := database.CompleteSegmentRecalculationActivityTx(ctx, tx, claim, result); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit segment recalculation activity tx: %w", err)
	}
	if err := h.DB.UpdateSegmentEffortRanks(ctx, claim.SegmentID); err != nil {
		slog.Warn("segment recalculation run: update ranks failed", "segment_id", claim.SegmentID, "error", err)
	}
	if _, err := h.DB.RebuildTargetObservationsFromSegmentEfforts(ctx, claim.SegmentID, 1000); err != nil {
		slog.Warn("segment recalculation run: rebuild target observations failed", "segment_id", claim.SegmentID, "error", err)
	}
	return nil
}

// RecomputeEffortsForActivity re-matches a single activity against all
// spatially overlapping segments in one pass. Used by postCommitFusionCleanup
// after a fusion-merge.
//
// Complexity:
//
//	Previously O(N²): collectSegmentEfforts was called once per overlapping
//	segment (N calls, each loading the full GPS stream and running the spatial
//	pre-filter).
//
//	Now O(N): collectSegmentEfforts is called exactly once for the activity.
//	The returned efforts are grouped by segment_id in-memory, then each
//	segment gets a dedicated transactional DELETE + batch-INSERT of only its
//	slice of efforts.
//
// Table: activity_tracks.bbox (GEOMETRY Polygon 4326, Mig 000004).
// segment_versions.track (GEOMETRY LineString 4326, Mig 000032 GIST-indexed).
//
// Per-segment failures are logged as warnings and do not abort the loop —
// partial coverage is acceptable since the user can trigger a manual recompute.
func (h *Handler) RecomputeEffortsForActivity(ctx context.Context, activityID, userID string) error {
	// 1. Load activity metadata required by collectSegmentEfforts.
	act, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		return fmt.Errorf("load activity for segment rematch: %w", err)
	}
	if act == nil {
		return fmt.Errorf("activity %s not found for segment rematch", activityID)
	}
	subType := ""
	if act.SubType != nil {
		subType = *act.SubType
	}

	// 2. Collect all efforts for this activity in one pass (GPS stream loaded once).
	allEfforts, checkpointMatches, _, candidateSegmentIDs, _, err := collectSegmentEfforts(ctx, h.DB, activityID, userID, act.SportType, subType, act.GearID, act.StartedAt)
	if err != nil {
		return fmt.Errorf("collect efforts for activity rematch: %w", err)
	}

	// 3. Group efforts by segment_id for O(1) lookup per segment below.
	effortsBySegment := make(map[string][]*model.SegmentEffort, len(allEfforts))
	for _, e := range allEfforts {
		effortsBySegment[e.SegmentID] = append(effortsBySegment[e.SegmentID], e)
	}
	checkpointBySegment := make(map[string][]model.CheckpointMatchedEffort, len(checkpointMatches))
	for _, match := range checkpointMatches {
		if match.Effort != nil {
			checkpointBySegment[match.Effort.SegmentID] = append(checkpointBySegment[match.Effort.SegmentID], match)
		}
	}

	// 4. Recompute only segments that passed the same active-version candidate
	// selector as matching, plus existing platform efforts whose version was
	// valid for this activity time. Raw segment_versions overlap would delete
	// efforts for expired or future versions that are not valid for the activity.
	existingRows, err := h.DB.Pool.Query(ctx, `
		SELECT DISTINCT se.segment_id
		FROM segment_efforts se
		JOIN segment_versions sv ON sv.id = se.segment_version_id
		WHERE se.activity_id = $1
		  AND se.user_id = $2
		  AND se.superseded_at IS NULL
		  AND se.match_source_type = 'platform_activity'
		  AND se.matching_contract_version = 1
		  AND sv.matching_contract_version = 1
		  AND (
		      (se.matching_contract_key = 'course_gps_v1' AND sv.matching_contract_key = 'course_gps_v1')
		      OR (se.matching_contract_key = 'checkpoint_sequence_v1' AND sv.matching_contract_key = 'checkpoint_sequence_v1')
		  )
		  AND (sv.valid_from_at IS NULL OR sv.valid_from_at <= $3)
		  AND (sv.valid_until_at IS NULL OR $3 < sv.valid_until_at)
	`, activityID, userID, act.StartedAt)
	if err != nil {
		return fmt.Errorf("query existing active segment efforts: %w", err)
	}
	for existingRows.Next() {
		var segID string
		if err := existingRows.Scan(&segID); err != nil {
			existingRows.Close()
			return fmt.Errorf("scan existing active segment effort: %w", err)
		}
		candidateSegmentIDs[segID] = struct{}{}
	}
	if err := existingRows.Err(); err != nil {
		existingRows.Close()
		return fmt.Errorf("iterate existing active segment efforts: %w", err)
	}
	existingRows.Close()

	segmentIDs := make([]string, 0, len(candidateSegmentIDs))
	for segID := range candidateSegmentIDs {
		segmentIDs = append(segmentIDs, segID)
	}

	// 5. Per segment: transactional supersede + strict insert of only that
	// segment's efforts. Rank updates happen outside the transaction
	// (non-critical, idempotent).
	for _, segID := range segmentIDs {
		efforts := effortsBySegment[segID] // nil/empty when no GPS match for this segment

		if _, err := h.DB.SupersedeSegmentEffortsForActivitySegmentsWithCheckpoint(ctx, activityID, userID, []string{segID}, efforts, checkpointBySegment[segID], nil, nil, nil); err != nil {
			slog.Warn("post-fusion segment recompute: supersede failed",
				"activity_id", activityID,
				"segment_id", segID,
				"err", err)
			continue
		}

		if err := h.DB.UpdateSegmentEffortRanks(ctx, segID); err != nil {
			slog.Warn("post-fusion segment recompute: update ranks failed",
				"activity_id", activityID,
				"segment_id", segID,
				"err", err)
		}
		if _, err := h.DB.RebuildTargetObservationsFromSegmentEfforts(ctx, segID, 1000); err != nil {
			slog.Warn("post-fusion segment recompute: rebuild target observations failed",
				"activity_id", activityID,
				"segment_id", segID,
				"err", err)
		}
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
