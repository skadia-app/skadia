package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// refuseDuringDetection answers 409 if the decision about a lift came while the
// lifts are being detected again. It returns false for every other error.
func refuseDuringDetection(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, database.ErrLiftDetectionRunning) {
		return false
	}
	httputil.WriteProblem(w, http.StatusConflict, "Lift detection running",
		"the lifts of this activity are being detected again", "LIFT_RECOMPUTE_RUNNING", r.URL.Path)
	return true
}

// These follow-up writes happen after the candidate transaction commits.
// Keep that distinction visible to clients when a repair is needed.
func (h *Handler) finishLiftChange(w http.ResponseWriter, r *http.Request, activityID, userID string) {
	if err := h.reapplyRulesAfterLiftChange(r.Context(), activityID, userID); err != nil {
		slog.Error("lift correction follow-up failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lift change saved, but activity reconciliation failed", r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// A lift correction is a maintenance run. Only enrichment rules can
// change data, and a failed totals recheck must not trigger retraction.
func (h *Handler) reapplyRulesAfterLiftChange(ctx context.Context, activityID, userID string) error {
	release, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return fmt.Errorf("lock activity: %w", err)
	}
	defer release()
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return fmt.Errorf("load activity: %w", err)
	}
	if info == nil || info.UserID != userID || info.ImportPending {
		return errors.New("lift correction inputs unavailable")
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "totals"); err != nil {
		return fmt.Errorf("mark totals unavailable: %w", err)
	}
	change, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{})
	if err != nil {
		return fmt.Errorf("recheck totals: %w", err)
	}
	if change.EffectiveChanged {
		if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "load"); err != nil {
			return fmt.Errorf("mark load unavailable: %w", err)
		}
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, false, "totals"); err != nil {
		return fmt.Errorf("publish totals: %w", err)
	}
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}
	err = h.ReapplyRulesToActivity(ctx, activityID, userID, allRules, automation.Enriched)
	if errors.Is(err, automation.ErrRulesEnginePaused) {
		slog.Warn("lift correction rules skipped while engine paused", "activity_id", activityID)
		return nil
	}
	return err
}

// GetLiftCandidates returns unified lift ride candidates for an activity.
// GET /api/v1/activities/{id}/lifts/candidates
func (h *Handler) GetLiftCandidates(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	filter, ok := parseLiftCandidateFilter(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	candidates, err := h.DB.GetLiftCandidates(r.Context(), activityID, userID, filter)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("get activity lift candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, candidates)
}

func parseLiftCandidateFilter(w http.ResponseWriter, r *http.Request) (database.LiftCandidateFilter, bool) {
	q := r.URL.Query()
	filter := database.LiftCandidateFilter{}
	switch source := q.Get("source"); source {
	case "", "osm", "heuristic":
		filter.Source = source
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "source must be osm or heuristic", r.URL.Path)
		return filter, false
	}
	switch includeRejected := q.Get("include_rejected"); includeRejected {
	case "", "false":
		filter.IncludeRejected = false
	case "true":
		filter.IncludeRejected = true
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "include_rejected must be true or false", r.URL.Path)
		return filter, false
	}
	return filter, true
}

// ConfirmLiftCandidate marks a lift candidate as confirmed.
// POST /api/v1/activities/{id}/lift-candidates/{cid}/confirm
func (h *Handler) ConfirmLiftCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for confirm lift candidate failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	candID := chi.URLParam(r, "cid")
	if err := h.DB.ConfirmLiftCandidate(r.Context(), userID, candID, activityID); err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteProblem(w, http.StatusNotFound, "Cannot confirm",
				"lift candidate not found", "NOT_FOUND", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	h.finishLiftChange(w, r, activityID, userID)
}

// UnconfirmLiftCandidate reverts a candidate's confirmed flag to false.
// PATCH /api/v1/activities/{id}/lift-candidates/{cid}/unconfirm
//
// Restricted to NOT rejected_by_user — see database.UnconfirmLiftCandidate
// for the rationale. The handler probes the row first and returns a
// structured RFC7807 problem+json with a `code` field:
//   - 409 ALREADY_REJECTED — candidate has rejected_by_user=true
//   - 404 NOT_FOUND        — missing, wrong activity, or wrong owner (collapsed
//     to one status to avoid existence/owner leak)
func (h *Handler) UnconfirmLiftCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for unconfirm lift candidate failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	candID := chi.URLParam(r, "cid")

	// F12: probe the candidate state before calling UnconfirmLiftCandidate so we
	// can return a structured error that distinguishes the four failure cases.
	// The probe is a plain SELECT — no lock needed since the subsequent UPDATE
	// re-checks the same predicates atomically inside UnconfirmLiftCandidate.
	var probeRejected bool
	var probeActivityID string
	probeErr := h.DB.Pool.QueryRow(r.Context(),
		`SELECT rejected_by_user, activity_id::text
		 FROM activity_lift_candidates WHERE id = $1`, candID,
	).Scan(&probeRejected, &probeActivityID)
	switch {
	case errors.Is(probeErr, pgx.ErrNoRows):
		// Row does not exist at all.
		httputil.WriteProblem(w, http.StatusNotFound, "Cannot unconfirm",
			"lift candidate not found", "NOT_FOUND", r.URL.Path)
		return
	case probeErr != nil:
		slog.Error("unconfirm lift candidate: probe failed", "error", probeErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	// Collapse wrong-activity and wrong-owner into NOT_FOUND to avoid leaking
	// existence of candidates belonging to another user (AGENTS.md multi-user rule).
	if probeActivityID != activityID {
		httputil.WriteProblem(w, http.StatusNotFound, "Cannot unconfirm",
			"lift candidate not found", "NOT_FOUND", r.URL.Path)
		return
	}
	if probeRejected {
		httputil.WriteProblem(w, http.StatusConflict, "Cannot unconfirm",
			"candidate is already soft-rejected; restore it first", "ALREADY_REJECTED", r.URL.Path)
		return
	}
	if err := h.DB.UnconfirmLiftCandidate(r.Context(), userID, candID, activityID); err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			// Race: candidate was modified between probe and update — treat as NOT_FOUND.
			httputil.WriteProblem(w, http.StatusNotFound, "Cannot unconfirm",
				"lift candidate not found", "NOT_FOUND", r.URL.Path)
			return
		}
		slog.Error("unconfirm lift candidate failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	h.finishLiftChange(w, r, activityID, userID)
}

// RejectLiftCandidate deletes a lift candidate and recomputes activity lift stats.
// DELETE /api/v1/activities/{id}/lift-candidates/{cid}
func (h *Handler) RejectLiftCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for reject lift candidate failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	candID := chi.URLParam(r, "cid")
	if err := h.DB.RejectLiftCandidate(r.Context(), userID, candID, activityID); err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteProblem(w, http.StatusNotFound, "Cannot reject",
				"lift candidate not found", "NOT_FOUND", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	h.finishLiftChange(w, r, activityID, userID)
}

// ConfirmAllLiftCandidates handles POST /api/v1/activities/{id}/lifts/confirm-all.
//
// Bulk-confirms every unconfirmed, non-rejected lift candidate of the
// activity, sets lifts_acknowledged_at to NOW(), and recomputes lift_*
// aggregates atomically inside the DB layer. Idempotent.
//
// Phase 6.3.1.2 bullet 1.
func (h *Handler) ConfirmAllLiftCandidates(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for confirm-all lift candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	if err := h.DB.ConfirmAllLiftCandidates(r.Context(), userID, activityID); err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		// 0-row UPDATE on activities (race against deletion) → ErrNoRows → 404.
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("confirm-all lift candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	h.finishLiftChange(w, r, activityID, userID)
}

// RejectAllLiftCandidates handles POST /api/v1/activities/{id}/lifts/reject-all.
//
// Bulk-soft-rejects every unconfirmed, non-rejected lift candidate of
// the activity, sets lifts_acknowledged_at to NOW(), and recomputes
// aggregates atomically. Idempotent.
//
// Phase 6.3.1.2 bullet 2.
func (h *Handler) RejectAllLiftCandidates(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for reject-all lift candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	if err := h.DB.RejectAllLiftCandidates(r.Context(), userID, activityID); err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("reject-all lift candidates failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	h.finishLiftChange(w, r, activityID, userID)
}

// AcknowledgeLifts handles POST /api/v1/activities/{id}/lifts/acknowledge.
//
// Sets activities.lifts_acknowledged_at = NOW() without touching candidates.
// The X-close path of the review modal calls this so the modal does not
// auto-trigger again on the next visit (User-Quote 2026-05-08 #6).
//
// Phase 6.3.1.2 bullet 3.
func (h *Handler) AcknowledgeLifts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for acknowledge lifts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	if err := h.DB.AcknowledgeLifts(r.Context(), userID, activityID); err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("acknowledge lifts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RecalculateActivityLifts handles
// POST /api/v1/activities/{id}/lifts/recalculate-all.
//
// Detects the lifts of one activity again, without the earlier decisions of the
// user, in a background job. The stored lifts, including the rejected ones, and
// lifts_acknowledged_at stay until the new ones replace them: if the detection
// fails, nothing is lost.
//
// If the detection is switched off for this activity, there is nothing to
// detect and the lifts are removed right away. If it is switched off in the
// settings of the user, the answer is 409 LIFT_DETECTION_OFF and nothing
// changes. A sport without lifts gives 400 NOT_LIFT_ELIGIBLE.
//
// Disjoint from the user-wide POST /api/v1/lifts/recalculate-all
// (RecalculateLifts) which only clears the rejected_by_user flag across all
// of the user's activities and does not delete or re-enrich.
func (h *Handler) RecalculateActivityLifts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity for recalculate lifts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// F25: guard against wasting a DELETE+re-enrichment cycle on sports that
	// will never produce lift candidates. IsLiftRelevant mirrors the Python
	// detector's entry check (_is_lift_relevant_activity) 1:1.
	subType := ""
	if activity.SubType != nil {
		subType = *activity.SubType
	}
	if !lifts.IsLiftRelevant(activity.SportType, subType, activity.IsIndoor, activity.IsElectric, activity.IsVirtual) {
		httputil.WriteProblem(w, http.StatusBadRequest, "Cannot recalculate",
			"sport "+activity.SportType+" hat keine Lift-Erkennung",
			"NOT_LIFT_ELIGIBLE", r.URL.Path)
		return
	}

	settings, err := h.DB.GetOwnedActivityLiftSettings(r.Context(), userID, activityID)
	if err != nil {
		slog.Error("recalculate lifts: get lift settings failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	chosen, effective := h.liftDetectionOpts(r.Context(), settings)
	if effective.OSMSnap && !effective.Heuristic {
		if effective.OSMSnap, err = h.DB.HasOSMLifts(r.Context()); err != nil {
			slog.Error("recalculate lifts: check map data failed", "activity_id", activityID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
			return
		}
	}
	detects := effective.OSMSnap || effective.Heuristic
	offForActivity := settings.Enabled && (settings.OSMOverride != nil || settings.HeuristicOverride != nil)
	switch {
	case detects:
	case chosen.OSMSnap:
		httputil.WriteProblem(w, http.StatusConflict, "Cannot recalculate",
			"lifts are only detected from map data, and there is none", "LIFT_MAP_DATA_MISSING", r.URL.Path)
		return
	case !offForActivity:
		httputil.WriteProblem(w, http.StatusConflict, "Cannot recalculate",
			"lift detection is switched off", "LIFT_DETECTION_OFF", r.URL.Path)
		return
	}

	// F1: the 409 guard runs before anything is removed, so that a duplicate
	// request does not wipe the lifts a running job has just stored.
	if running, existingJobID, checkErr := h.DB.HasRunningLiftRecomputeJob(r.Context(), userID, activityID); checkErr != nil {
		slog.Warn("recalculate lifts: could not check for running job", "activity_id", activityID, "error", checkErr)
	} else if running && existingJobID != nil {
		httputil.WriteProblemWithJob(w, http.StatusConflict,
			"Re-Detect job already running",
			"a lift_recompute job for this activity is already running",
			"LIFT_RECOMPUTE_RUNNING", *existingJobID, r.URL.Path)
		return
	}

	// Create the tracked job before the lifts are touched. If the INSERT cannot
	// be guaranteed, the existing candidates and lift aggregates must remain
	// untouched so the user can retry without data loss.
	jobID, jobErr := h.registerJob(r.Context(), userID, "lift_recompute", &activityID, nil, 1)
	if jobErr != nil {
		if isLiftRecomputeUniqueViolation(jobErr) {
			// Race-loser path: the lift-recompute unique index rejected the
			// insert because another request slipped in between our
			// HasRunningLiftRecomputeJob check and this INSERT.
			if running, existingJobID, _ := h.DB.HasRunningLiftRecomputeJob(r.Context(), userID, activityID); running && existingJobID != nil {
				httputil.WriteProblemWithJob(w, http.StatusConflict,
					"Re-Detect job already running",
					"a lift_recompute job for this activity is already running",
					"LIFT_RECOMPUTE_RUNNING", *existingJobID, r.URL.Path)
				return
			}
			// Unique violation but no row visible — extremely unlikely (would
			// require the conflicting job to complete in the same instant).
			// Fall through to 500 so the caller retries.
		}
		slog.Error("recalculate lifts: failed to insert background job",
			"activity_id", activityID, "error", jobErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}

	jobCtx, ok := h.detachedJob(r.Context(), jobID, "lift_recompute", userID)
	if !ok {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	jobs := dbaccount.System(jobCtx, dbaccount.Jobs)
	if !detects {
		if err := h.DB.RecalculateActivityLifts(jobCtx, userID, activityID); err != nil {
			_ = h.DB.CompleteBackgroundJob(jobs, jobID, true, publicerr.Text(err))
			if errors.Is(err, pgx.ErrNoRows) {
				httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
				return
			}
			slog.Error("recalculate activity lifts failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
			return
		}
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, 1)
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, false, "")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	dbaccount.Go(jobCtx, func(jobCtx context.Context) {
		if err := h.detectLiftsAgain(jobCtx, userID, activityID, ""); err != nil {
			slog.Warn("recalculate lifts: detection failed, the stored lifts stay",
				"activity_id", activityID, "error", err)
			_ = h.DB.CompleteBackgroundJob(jobs, jobID, true, publicerr.Text(err))
			return
		}
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, 1)
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, false, "")
	})

	w.WriteHeader(http.StatusNoContent)
}

// isLiftRecomputeUniqueViolation reports whether err is a Postgres unique-
// violation on the lift_recompute background_jobs guard.
func isLiftRecomputeUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	return pgErr.Code == "23505" && pgErr.ConstraintName == "idx_bg_jobs_one_lift_recompute"
}

// detectLiftsAgain runs the lift detection alone, because the user asked for it,
// and forgets which lifts were confirmed or rejected. With onlyLift, the id of a
// lift from map data, it only stores the ride of this lift again and changes no
// other one. If it cannot run, it changes nothing and returns
// enrichment.ErrNoLiftDetection.
//
// It holds the lock of imports and recalculations, so that it neither reads a
// recording that is being replaced nor stores lifts of the earlier one.
func (h *Handler) detectLiftsAgain(ctx context.Context, userID, activityID, onlyLift string) error {
	release, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return fmt.Errorf("detect lifts again: %w", err)
	}
	defer release()
	settings, err := h.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return fmt.Errorf("detect lifts again: load enrichment settings: %w", err)
	}
	mapData, err := h.hasMapData(ctx)
	if err != nil {
		return fmt.Errorf("detect lifts again: %w", err)
	}
	return enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, enrichment.StreamEnrichmentSettings{
		EnableLiftDetection:  settings.EnableLiftDetection,
		RequireLifts:         true,
		OnlyLift:             onlyLift,
		DiscardLiftDecisions: onlyLift == "",
		FailOnModuleError:    true,
		ForceDisableOSMSnap:  !mapData,
	})
}

// RestoreLiftCandidate handles POST /api/v1/lift-candidates/{id}/restore.
//
// Clears the rejected_by_user flag on a soft-rejected candidate and returns it
// to the review queue with confirmed=false. A processing in between removed the
// ride of a rejected lift from map data. The detection then stores this ride
// again and touches no other lift. If that fails or needs a detection that is
// switched off, the lift stays without a ride and the call can be repeated.
//
// Owner check is enforced inside the DB layer via a JOIN to activities.
// 0-row UPDATE (wrong owner, nothing to restore, missing row) → 404.
//
// regression case. Phase 6.3.1.2 bullet 5.
func (h *Handler) RestoreLiftCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	candID := chi.URLParam(r, "id")
	activityID, lostEffort, err := h.DB.RestoreLiftCandidate(r.Context(), userID, candID)
	if err != nil {
		if refuseDuringDetection(w, r, err) {
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found",
				"candidate not found, not rejected, or owned by another user", r.URL.Path)
			return
		}
		slog.Error("restore lift candidate failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	if lostEffort {
		// Not cut short by a client that leaves: the lift is restored already.
		err := h.detectLiftsAgain(context.WithoutCancel(r.Context()), userID, activityID, candID)
		if err != nil && !errors.Is(err, enrichment.ErrNoLiftDetection) {
			slog.Error("restore lift candidate: detection failed", "activity_id", activityID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "lift restored, but the detection of its ride failed", r.URL.Path)
			return
		}
	}
	h.finishLiftChange(w, r, activityID, userID)
}
