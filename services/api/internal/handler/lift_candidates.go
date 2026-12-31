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
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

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
// Hard-resets lift detection state for one activity (User-Quote 2026-05-08
// #5): DELETE all candidates (including rejected), DELETE coupled lift
// segment_efforts, clear lifts_acknowledged_at, then trigger re-enrichment
// from a pre-created background job (F2 fix: async
// dispatch prevents client-disconnect from leaving the activity in a
// half-reset state and avoids blocking long enrichment runs).
//
// F25 fix: non-lift-eligible sports (running, cycling indoor, etc.) are
// rejected with 400 NOT_LIFT_ELIGIBLE before any DELETE — the reset would be
// a no-op anyway, and returning early avoids unnecessary DB churn.
//
// The post-commit re-enrichment respects
// user_enrichment_settings.enable_lift_detection — a user who has lift
// detection disabled gets the reset only, no re-detection.
//
// Disjoint from the user-wide POST /api/v1/lifts/recalculate-all
// (RecalculateLifts) which only clears the rejected_by_user flag across all
// of the user's activities and does not delete or re-enrich.
//
// Phase 6.3.1.2 bullet 4.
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

	// F1: 409 guard MUST run BEFORE the destructive RecalculateActivityLifts
	// (DELETE + clear lifts_acknowledged_at). Previously the check ran after,
	// which meant a duplicate request would wipe candidates the still-running
	// job had just produced — exactly the data-loss the 409 was meant to
	// prevent. Reorder: check, then recalc.
	if running, existingJobID, checkErr := h.DB.HasRunningLiftRecomputeJob(r.Context(), userID, activityID); checkErr != nil {
		slog.Warn("recalculate lifts: could not check for running job", "activity_id", activityID, "error", checkErr)
	} else if running && existingJobID != nil {
		httputil.WriteProblemWithJob(w, http.StatusConflict,
			"Re-Detect job already running",
			"a lift_recompute job for this activity is already running",
			"LIFT_RECOMPUTE_RUNNING", *existingJobID, r.URL.Path)
		return
	}

	// Create the tracked job before the destructive reset. If the INSERT cannot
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
	// The detection usually finds the same lifts again, so their segments are
	// refreshed after it, at every end of the job.
	segments := &database.SegmentCollector{}
	refreshSegments := func() {
		if err := segments.Refresh(jobCtx, h.DB); err != nil {
			slog.Warn("recalculate lifts: refresh of the segments failed", "activity_id", activityID, "error", err)
		}
	}
	dispatched := false
	defer func() {
		if !dispatched {
			refreshSegments()
		}
	}()
	if err := h.DB.RecalculateActivityLifts(jobCtx, userID, activityID, segments); err != nil {
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, true, publicerr.Text(err))
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("recalculate activity lifts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}

	settings, settingsErr := h.DB.GetEnrichmentSettings(jobCtx, userID)
	if settingsErr != nil {
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, true, publicerr.Text(settingsErr))
		slog.Error("recalculate lifts: get enrichment settings failed", "activity_id", activityID, "error", settingsErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	overrideOSM, overrideHeuristic, overrideErr := h.DB.GetLiftDetectionOverride(jobCtx, activityID)
	if overrideErr != nil {
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, true, publicerr.Text(overrideErr))
		slog.Error("recalculate lifts: get lift override failed", "activity_id", activityID, "error", overrideErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	effective := lifts.EffectiveLiftDetectionOpts(
		settings.EnableLiftDetection,
		settings.EnableLiftDetectionOSM,
		settings.EnableLiftDetectionHeuristic,
		overrideOSM,
		overrideHeuristic,
	)
	if !effective.OSMSnap && !effective.Heuristic {
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, 1)
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, false, "")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	dispatched = true
	dbaccount.Go(jobCtx, func(jobCtx context.Context) {
		err := h.dispatchLiftReEnrichmentBackground(jobCtx, userID, activityID, segments)
		refreshSegments()
		if err != nil {
			slog.Warn("recalculate lifts: background re-enrichment failed (non-fatal)",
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

// dispatchLiftReEnrichmentBackground fires lift-only stream enrichment for the
// activity. Errors are returned so the background goroutine can update job
// status. No-op when EnableLiftDetection is false for the user.
//
// It holds the lock of imports and recalculations, so that it neither reads a
// recording that is being replaced nor stores lifts of the earlier one. The
// lifts were reset before, so it replaces them instead of relying on another run.
func (h *Handler) dispatchLiftReEnrichmentBackground(ctx context.Context, userID, activityID string, segments *database.SegmentCollector) error {
	release, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return fmt.Errorf("recalculate lifts: %w", err)
	}
	defer release()
	settings, err := h.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil || settings == nil {
		if err == nil {
			err = errors.New("enrichment settings not found")
		}
		return fmt.Errorf("recalculate lifts: load enrichment settings: %w", err)
	}
	if !settings.EnableLiftDetection {
		slog.Info("recalculate lifts: lift detection disabled for user; skipping re-enrichment",
			"activity_id", activityID, "user_id", userID)
		return nil
	}
	streamSettings := enrichment.StreamEnrichmentSettings{
		EnableLiftDetection: true,
		ReplaceLifts:        true,
		Segments:            segments,
		FailOnModuleError:   true,
		ForceDisableOSMSnap: h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != "",
	}
	return enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, streamSettings)
}

// RestoreLiftCandidate handles POST /api/v1/lift-candidates/{id}/restore.
//
// Clears the rejected_by_user flag on a soft-rejected candidate and returns it
// to the review queue with confirmed=false.
//
// Owner check is enforced inside the DB layer via a JOIN to activities.
// 0-row UPDATE (wrong owner, already-non-rejected, missing row) → 404.
//
// regression case. Phase 6.3.1.2 bullet 5.
func (h *Handler) RestoreLiftCandidate(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	candID := chi.URLParam(r, "id")
	activityID, err := h.DB.RestoreLiftCandidate(r.Context(), userID, candID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found",
				"candidate not found, not rejected, or owned by another user", r.URL.Path)
			return
		}
		slog.Error("restore lift candidate failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "", r.URL.Path)
		return
	}
	h.finishLiftChange(w, r, activityID, userID)
}
