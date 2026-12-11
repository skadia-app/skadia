package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Value decision API: the user's choice of the effective source of the
// governed totals (distance, elevation, moving time) of one activity.
//
//	PUT    /api/v1/activities/{id}/value-decisions/{metric}              {source, source_activity_id?}
//	DELETE /api/v1/activities/{id}/value-decisions/{metric}
//	POST   /api/v1/activities/{id}/value-decisions/{metric}/acknowledge
//	POST   /api/v1/activities/{id}/value-decisions/{metric}/revert
//	DELETE /api/v1/activities/{id}/value-decisions/{metric}/transition
//
// All five take an optional If-Match with the metric's version from
// value_check (0 when the metric has no decision row yet): 3, "3" or
// W/"3". A mismatch returns 409 with the current value_check. A decision
// applied at once returns 200 with the resulting value_check and the
// metric's version as ETag; a request that needs background work (the
// elevation model rewrite, the switch-back from it, or a re-read of the
// original file) is recorded as a value transition and returns 202
// {job_id, status: "started"} (job_id absent when the job could not be
// started; the runner starts it later); value_check reports it as the
// metric's transition until the job is done.

// Problem codes of the value decision API.
const (
	valueCodeInvalidMetric        = "invalid_value_metric"
	valueCodeInvalidSource        = "invalid_value_source"
	valueCodeInvalidDecision      = "invalid_value_decision"
	valueCodeSourceUnavailable    = "value_source_unavailable"
	valueCodeVersionConflict      = "value_decision_version_conflict"
	valueCodeDEMUnavailable       = "dem_unavailable"
	valueCodeNotApplicable        = "value_check_not_applicable"
	valueCodeNothingToAcknowledge = "nothing_to_acknowledge"
	valueCodeNothingToRevert      = "nothing_to_revert"
	valueCodeInvalidIfMatch       = "invalid_if_match"
	// valueCodeSplitInProgress refuses an elevation request (and another
	// split) while a split in one step of the activity is pending or
	// running (409).
	valueCodeSplitInProgress = "split_in_progress"
	// valueCodeTransitionPending refuses a request that must wait for a
	// pending value transition (409): dismissing a transition that has not
	// failed, or a split while a switch-back from the elevation model is
	// pending.
	valueCodeTransitionPending = "value_transition_pending"
)

// valueDecisionMetrics are the metrics of the API.
var valueDecisionMetrics = map[string]valuecheck.Metric{
	string(valuecheck.MetricDistance):   valuecheck.MetricDistance,
	string(valuecheck.MetricElevation):  valuecheck.MetricElevation,
	string(valuecheck.MetricMovingTime): valuecheck.MetricMovingTime,
}

// valueDecisionSources are the source names the API knows. Whether a
// source fits the metric is decided by the write path
// (ErrInvalidValueDecision → 400).
var valueDecisionSources = map[string]valuecheck.Source{
	string(valuecheck.SourceFile):      valuecheck.SourceFile,
	string(valuecheck.SourceGPS):       valuecheck.SourceGPS,
	string(valuecheck.SourceRecording): valuecheck.SourceRecording,
	string(valuecheck.SourceGroup):     valuecheck.SourceGroup,
	string(valuecheck.SourceDEM):       valuecheck.SourceDEM,
}

// valueDecisionMaxBody caps the PUT body ({source, source_activity_id}).
const valueDecisionMaxBody = 4 << 10

type putValueDecisionRequest struct {
	Source           string `json:"source"`
	SourceActivityID string `json:"source_activity_id,omitempty"`
}

// valueDecisionConflict is the 409 body: the problem plus the current
// state.
type valueDecisionConflict struct {
	model.ProblemDetail
	ValueCheck *database.ActivityValueCheck `json:"value_check"`
}

// activityDetailResponse is the activity detail with its value check.
type activityDetailResponse struct {
	*model.Activity
	ValueCheck *database.ActivityValueCheck `json:"value_check,omitempty"`
}

// parseValueIfMatch reads If-Match as a decision version. Absent or "*"
// returns nil (no condition); a single non-negative integer, bare, quoted
// or weak, returns it; anything else is malformed (ok false).
func parseValueIfMatch(raw string) (*int, bool) {
	v := strings.TrimSpace(raw)
	if v == "" || v == "*" {
		return nil, true
	}
	if strings.Contains(v, ",") {
		return nil, false
	}
	v = strings.TrimPrefix(v, "W/")
	if strings.HasPrefix(v, `"`) || strings.HasSuffix(v, `"`) {
		if len(v) < 2 || !strings.HasPrefix(v, `"`) || !strings.HasSuffix(v, `"`) {
			return nil, false
		}
		v = v[1 : len(v)-1]
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}

// valueDecisionTarget validates the common parts of a value decision
// request: the user's activity (404 otherwise), the metric and If-Match.
func (h *Handler) valueDecisionTarget(w http.ResponseWriter, r *http.Request) (userID string, activity *model.Activity, m valuecheck.Metric, ifVersion *int, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", nil, "", nil, false
	}
	activity, _, ok = h.requireActivity(w, r, userID)
	if !ok {
		return "", nil, "", nil, false
	}
	m, known := valueDecisionMetrics[chi.URLParam(r, "metric")]
	if !known {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"metric must be distance, elevation or moving_time", valueCodeInvalidMetric, r.URL.Path)
		return "", nil, "", nil, false
	}
	ifVersion, valid := parseValueIfMatch(r.Header.Get("If-Match"))
	if !valid {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"If-Match must carry one decision version", valueCodeInvalidIfMatch, r.URL.Path)
		return "", nil, "", nil, false
	}
	return userID, activity, m, ifVersion, true
}

// PutActivityValueDecision stores the user's decision for one metric.
//
// PUT /api/v1/activities/{id}/value-decisions/{metric}
//
// Body: {"source": "file"|"gps"|"recording"|"group"|"dem", "source_activity_id": "<uuid>"}
// (source_activity_id with group only). Elevation dem returns 202 and
// rewrites the altitude from the elevation model in the background, or 422
// dem_unavailable with the reason of value_check.elevation.dem_availability
// (problem members reason and coverage_pct). Elevation file or recording
// while the stored altitude is elevation model altitude returns 202 and
// restores the recorded altitude first (422 no_original_file without an
// original with stream points). file for a distance whose imported value is
// not stored returns 202 and re-reads the original file first. Any elevation
// request returns 409 split_in_progress while a split in one step of the
// activity is pending or running.
func (h *Handler) PutActivityValueDecision(w http.ResponseWriter, r *http.Request) {
	userID, activity, m, ifVersion, ok := h.valueDecisionTarget(w, r)
	if !ok {
		return
	}
	var req putValueDecisionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, valueDecisionMaxBody)).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	src, known := valueDecisionSources[req.Source]
	if !known {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"source must be file, gps, recording, group or dem", valueCodeInvalidSource, r.URL.Path)
		return
	}
	if req.SourceActivityID != "" {
		if _, err := uuid.Parse(req.SourceActivityID); err != nil {
			httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
				"source_activity_id must be an activity id", valueCodeInvalidDecision, r.URL.Path)
			return
		}
	}
	ud := database.UserDecision{Metric: m, Source: src, SourceActivityID: req.SourceActivityID, IfVersion: ifVersion}
	h.requestValueDecision(w, r, userID, activity.ID, ud, database.ValueRequestOptions{})
}

// DeleteActivityValueDecision removes the decision of one metric; the
// policy decides again (which may set a new automatic decision).
//
// DELETE /api/v1/activities/{id}/value-decisions/{metric}
func (h *Handler) DeleteActivityValueDecision(w http.ResponseWriter, r *http.Request) {
	userID, activity, m, ifVersion, ok := h.valueDecisionTarget(w, r)
	if !ok {
		return
	}
	h.requestValueDecision(w, r, userID, activity.ID,
		database.UserDecision{Metric: m, Clear: true, IfVersion: ifVersion}, database.ValueRequestOptions{})
}

// AcknowledgeActivityValueDecision marks the metric's open item (automatic
// or rule decision, fallback, hint) as seen. A later re-check keeps the
// acknowledgement while the item stays the same.
//
// POST /api/v1/activities/{id}/value-decisions/{metric}/acknowledge
func (h *Handler) AcknowledgeActivityValueDecision(w http.ResponseWriter, r *http.Request) {
	_, activity, m, ifVersion, ok := h.valueDecisionTarget(w, r)
	if !ok {
		return
	}
	if err := h.DB.AcknowledgeActivityValueDecision(r.Context(), activity.ID, m, ifVersion); err != nil {
		h.writeValueDecisionError(w, r, activity.ID, err)
		return
	}
	h.writeValueCheckState(w, r, activity.ID, m)
}

// RevertActivityValueDecision takes back the metric's automatic correction
// (decision origin auto): the imported value applies again, the finding
// stays open as a hint, and the check makes no new automatic correction for
// it until the imported value changes or the user or a device rule decides.
// 422 nothing_to_revert without an automatic correction that can be taken
// back (the user's own decision or a device rule's).
//
// POST /api/v1/activities/{id}/value-decisions/{metric}/revert
func (h *Handler) RevertActivityValueDecision(w http.ResponseWriter, r *http.Request) {
	userID, activity, m, ifVersion, ok := h.valueDecisionTarget(w, r)
	if !ok {
		return
	}
	h.requestValueDecision(w, r, userID, activity.ID,
		database.UserDecision{Metric: m, Revert: true, IfVersion: ifVersion}, database.ValueRequestOptions{})
}

// DismissActivityValueTransition removes the metric's failed value
// transition (value_check.<metric>.transition with state failed) without
// changing the decision, the totals or the stored streams, and returns 200
// with the value check like the other decision routes. The metric's
// version is bumped. Nothing to dismiss: 200 with the current state. 409
// value_transition_pending while the transition is pending or running,
// 409 split_in_progress for a pending split in one step.
//
// DELETE /api/v1/activities/{id}/value-decisions/{metric}/transition
func (h *Handler) DismissActivityValueTransition(w http.ResponseWriter, r *http.Request) {
	_, activity, m, ifVersion, ok := h.valueDecisionTarget(w, r)
	if !ok {
		return
	}
	if err := h.DB.DismissFailedValueTransition(r.Context(), activity.ID, m, ifVersion); err != nil {
		h.writeValueDecisionError(w, r, activity.ID, err)
		return
	}
	h.writeValueCheckState(w, r, activity.ID, m)
}

// requestDistanceDecision records a distance decision of the distance
// correction endpoints (requestValueDecision); a gps decision runs on the
// value_transition worker.
func (h *Handler) requestDistanceDecision(w http.ResponseWriter, r *http.Request, userID, activityID string, ud database.UserDecision) {
	h.requestValueDecision(w, r, userID, activityID, ud,
		database.ValueRequestOptions{QueueDistanceGPS: ud.Source == valuecheck.SourceGPS})
}

// requestValueDecision records the user's decision ud through
// applyUserValueDecisionWith and writes the response: 202 with the user's
// value_transition job when it was queued, else 200 with the value check;
// the problem of writeValueDecisionError when it was refused.
func (h *Handler) requestValueDecision(w http.ResponseWriter, r *http.Request, userID, activityID string, ud database.UserDecision, opt database.ValueRequestOptions) {
	ctx := r.Context()
	res, err := h.applyUserValueDecisionWith(ctx, userID, activityID, ud, opt)
	if err != nil {
		h.writeValueDecisionError(w, r, activityID, err)
		return
	}
	if !res.Queued {
		h.writeValueCheckState(w, r, activityID, ud.Metric)
		return
	}
	jobID, err := h.startValueTransitionJob(ctx, userID)
	if err != nil {
		// The transition is committed; the runner's sweep starts the job.
		slog.Error("value decision: start value transition job failed", "activity_id", activityID, "error", err)
	}
	httputil.WriteJSON(w, http.StatusAccepted, valueTransitionStarted(jobID, nil))
}

// valueTransitionStarted is the 202 body of a queued value transition:
// status "started", the user's value_transition job id (GET
// /value-jobs/{job_id} serves its status) and the extra members. job_id is
// left out when the job could not be started after the commit; the
// runner's sweep starts it, and GET …/value-check/status follows the
// transition either way.
func valueTransitionStarted(jobID string, extra map[string]string) map[string]string {
	body := map[string]string{"status": "started"}
	if jobID != "" {
		body["job_id"] = jobID
	}
	maps.Copy(body, extra)
	return body
}

// applyBulkValueDecision records the user's decision ud for one of the
// user's activities from a bulk value action: the write path of the value
// decision API (applyUserValueDecisionWith) with the change marked as part
// of a batch (database.ValueRequestOptions.Bulk).
func (h *Handler) applyBulkValueDecision(ctx context.Context, userID, activityID string, ud database.UserDecision) (database.RequestResult, error) {
	return h.applyUserValueDecisionWith(ctx, userID, activityID, ud, database.ValueRequestOptions{Bulk: true})
}

// applyUserValueDecisionWith determines the request's options and records
// ud through database.RequestActivityValueDecision. An elevation request
// while a split in one step of the activity is pending or running is
// refused with *database.SplitInProgressError (checked here first so no
// other refusal hides it, and again under the stream lock). A distance file
// or clear request whose stored file distance is unknown checks first that
// the original file can be read (a storage read, outside the stream lock).
// An elevation dem request is refused with *database.DEMUnavailableError
// while the value check reports the elevation model unavailable (and not
// applied). A decision applied at once refreshes the .meta companion; a
// queued one (Queued) leaves that to the value_transition job, which the
// caller starts, unless the request stored the activity's first check. A
// failure of the follow-up steps after the commit is logged and not
// returned.
func (h *Handler) applyUserValueDecisionWith(ctx context.Context, userID, activityID string, ud database.UserDecision, opt database.ValueRequestOptions) (database.RequestResult, error) {
	if ud.Metric == valuecheck.MetricElevation {
		ps, err := database.PendingSplitTransition(ctx, h.DB.Pool, activityID)
		if err != nil {
			return database.RequestResult{}, err
		}
		if ps != nil {
			return database.RequestResult{}, &database.SplitInProgressError{Split: *ps}
		}
	}
	switch {
	case ud.Metric == valuecheck.MetricDistance && (ud.Clear || ud.Source == valuecheck.SourceFile):
		unknown, err := h.DB.ValueFileUnknown(ctx, activityID, valuecheck.MetricDistance)
		if err == nil && unknown {
			opt.OriginalReadable, err = h.originalFileReadable(ctx, activityID)
		}
		if err != nil {
			return database.RequestResult{}, fmt.Errorf("read file value: %w", err)
		}
	case ud.Metric == valuecheck.MetricElevation && !ud.Clear && ud.Source == valuecheck.SourceDEM:
		vc, err := h.activityValueCheck(ctx, activityID)
		if err != nil {
			return database.RequestResult{}, fmt.Errorf("load value check: %w", err)
		}
		if vc == nil {
			return database.RequestResult{}, database.ErrValueCheckNotApplicable
		}
		if a := vc.Elevation.DEMAvailability; a != nil && !a.Available && !a.Applied {
			return database.RequestResult{}, &database.DEMUnavailableError{Reason: a.Reason, CoveragePct: a.CoveragePct}
		}
	}
	res, err := h.DB.RequestActivityValueDecision(ctx, activityID, userID, ud, opt)
	switch {
	case err == nil:
	case res.Change.ActivityID != "":
		// Committed; only a follow-up step (AfterTotalsChange) failed.
		slog.Error("value decision: follow-up after totals change failed", "activity_id", activityID, "error", err)
	default:
		return res, err
	}
	if !res.Queued || res.Change.ActivityID != "" {
		h.refreshActivityMetaCompanion(ctx, userID, activityID)
	}
	return res, nil
}

// activityValueCheck returns the activity's value check
// (database.GetActivityValueCheck, nil for a multisport parent) with
// value_check.elevation.dem_availability.
func (h *Handler) activityValueCheck(ctx context.Context, activityID string) (*database.ActivityValueCheck, error) {
	vc, err := h.DB.GetActivityValueCheck(ctx, activityID)
	if err != nil || vc == nil {
		return vc, err
	}
	a, err := h.demAvailability(ctx, activityID, vc)
	if err != nil {
		return nil, err
	}
	vc.Elevation.DEMAvailability = a
	return vc, nil
}

// demAvailability says whether the elevation model can be selected as the
// activity's elevation source. The first reason that applies wins: the
// capability, an elevation that is not checked (other than for missing
// altitude, which the model supplies), too little GPS, no original with
// stream points (by its stored format label, no storage read), the current
// failure of the last dem transition (the job's verdict wins over the
// estimate below), and the coverage of the loaded tiles (DEMCoverage, only
// while the model is not applied).
func (h *Handler) demAvailability(ctx context.Context, activityID string, vc *database.ActivityValueCheck) (*database.DEMAvailability, error) {
	f := vc.DEMFacts
	out := &database.DEMAvailability{Applied: f.Applied}
	refuse := func(reason string, pct *float64) (*database.DEMAvailability, error) {
		out.Reason, out.CoveragePct = reason, pct
		return out, nil
	}
	if h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyDEMCorrection) != "" {
		return refuse(database.DEMReasonCapabilityUnavailable, nil)
	}
	if e := vc.Elevation.Eligibility; e == nil ||
		(e.Status == valuecheck.EligibilityUnknown && e.Reason != valuecheck.EligReasonNoAltitude) {
		return refuse(database.DEMReasonNotChecked, nil)
	}
	if e := vc.Distance.Eligibility; e != nil && e.Reason == valuecheck.EligReasonNoGPS {
		return refuse(database.DEMReasonNoGPS, nil)
	}
	if !f.HasOriginal {
		return refuse(database.DEMReasonNoOriginalFile, nil)
	}
	if f.FailureCode != "" {
		return refuse(f.FailureCode, f.FailureCoveragePct)
	}
	if !f.Applied {
		cov, err := h.DB.DEMCoverage(ctx, h.DB.Pool, activityID)
		if err != nil {
			return nil, err
		}
		switch cov.Status {
		case database.DEMCoverageNoGPS:
			return refuse(database.DEMReasonNoGPS, nil)
		case database.DEMCoverageNone:
			return refuse(database.DEMReasonCoverageNone, nil)
		case database.DEMCoveragePartial:
			pct := cov.Pct
			return refuse(database.DEMReasonCoveragePartial, &pct)
		}
	}
	out.Available = true
	return out, nil
}

// demUnavailableProblem is the 422 body of a refused elevation model
// request: the problem plus the reason of dem_availability.
type demUnavailableProblem struct {
	model.ProblemDetail
	Reason      string   `json:"reason"`
	CoveragePct *float64 `json:"coverage_pct,omitempty"`
}

// writeDEMUnavailable writes 422 dem_unavailable with the reason.
func writeDEMUnavailable(w http.ResponseWriter, r *http.Request, reason string, pct *float64) {
	body := demUnavailableProblem{
		ProblemDetail: model.ProblemDetail{
			Type:     "https://skadia.io/errors/" + valueCodeDEMUnavailable,
			Title:    "Elevation Model Unavailable",
			Status:   http.StatusUnprocessableEntity,
			Detail:   "the elevation model cannot be selected for this activity: " + reason,
			Code:     valueCodeDEMUnavailable,
			Instance: r.URL.Path,
		},
		Reason:      reason,
		CoveragePct: pct,
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusUnprocessableEntity)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

// writeValueCheckState writes 200 with the activity's value_check and the
// metric's version as ETag.
func (h *Handler) writeValueCheckState(w http.ResponseWriter, r *http.Request, activityID string, m valuecheck.Metric) {
	vc, err := h.activityValueCheck(r.Context(), activityID)
	if err != nil {
		slog.Error("value decision: load value check failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load value check", r.URL.Path)
		return
	}
	if vc == nil {
		h.writeValueDecisionError(w, r, activityID, database.ErrValueCheckNotApplicable)
		return
	}
	w.Header().Set("ETag", `"`+strconv.Itoa(vc.Metric(m).Version)+`"`)
	httputil.WriteJSON(w, http.StatusOK, vc)
}

// writeValueDecisionError maps the errors of the value decision write path
// to problem responses; a version mismatch carries the current state.
// splitInProgressProblem is the 409 split_in_progress problem with the
// pending split.
type splitInProgressProblem struct {
	model.ProblemDetail
	Split database.ActivityValueTransitionSplit `json:"split"`
}

// writeSplitInProgress writes 409 split_in_progress: a split in one step of
// the activity is pending or running (value_check.elevation.transition.split)
// and keeps its elevation transition until it is done or failed. Member
// split {split_at, new_activity_id} is the pending split.
func writeSplitInProgress(w http.ResponseWriter, r *http.Request, split database.ValueTransitionSplit) {
	body := splitInProgressProblem{
		ProblemDetail: model.ProblemDetail{
			Type:     "https://skadia.io/errors/" + valueCodeSplitInProgress,
			Title:    "Split In Progress",
			Status:   http.StatusConflict,
			Detail:   "the activity is being split; elevation changes are possible once the split is done",
			Code:     valueCodeSplitInProgress,
			Instance: r.URL.Path,
		},
		Split: database.ActivityValueTransitionSplit{SplitAt: split.At, NewActivityID: split.NewActivityID},
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusConflict)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

func (h *Handler) writeValueDecisionError(w http.ResponseWriter, r *http.Request, activityID string, err error) {
	var demRefused *database.DEMUnavailableError
	var inProgress *database.SplitInProgressError
	switch {
	case errors.Is(err, database.ErrValueDecisionVersion):
		vc, getErr := h.activityValueCheck(r.Context(), activityID)
		if getErr != nil {
			slog.Error("value decision: load value check failed", "activity_id", activityID, "error", getErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load value check", r.URL.Path)
			return
		}
		body := valueDecisionConflict{
			ProblemDetail: model.ProblemDetail{
				Type:     "https://skadia.io/errors/" + valueCodeVersionConflict,
				Title:    "Conflict",
				Status:   http.StatusConflict,
				Detail:   "the value decision changed since it was read; value_check holds the current state",
				Code:     valueCodeVersionConflict,
				Instance: r.URL.Path,
			},
			ValueCheck: vc,
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		if encErr := json.NewEncoder(w).Encode(body); encErr != nil {
			slog.Error("failed to encode JSON response", "error", encErr)
		}
	case errors.As(err, &inProgress):
		writeSplitInProgress(w, r, inProgress.Split)
	case errors.Is(err, database.ErrValueTransitionPending):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict",
			"the value change is still pending; only a failed one can be dismissed", valueCodeTransitionPending, r.URL.Path)
	case errors.As(err, &demRefused):
		writeDEMUnavailable(w, r, demRefused.Reason, demRefused.CoveragePct)
	case errors.Is(err, database.ErrRecordedAltitudeUnrestorable):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "No Original File",
			"no original file with recorded points is stored, so the recorded elevation cannot be restored",
			valueTransitionCodeNoOriginal, r.URL.Path)
	case errors.Is(err, database.ErrDistanceFileUnrestorable):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "No Original File",
			"the imported distance is not stored and the original file cannot be read, so it cannot be restored",
			valueTransitionCodeNoOriginal, r.URL.Path)
	case errors.Is(err, database.ErrActivityNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
	case errors.Is(err, database.ErrValueSourceUnavailable):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Source Unavailable",
			"the requested value source is not available for this activity", valueCodeSourceUnavailable, r.URL.Path)
	case errors.Is(err, database.ErrInvalidValueDecision):
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"the requested value source is not valid for this metric", valueCodeInvalidDecision, r.URL.Path)
	case errors.Is(err, database.ErrValueCheckNotApplicable):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Not Applicable",
			"a multisport activity takes its totals from its parts", valueCodeNotApplicable, r.URL.Path)
	case errors.Is(err, database.ErrValueNothingToAcknowledge):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Nothing To Acknowledge",
			"the metric has no open item", valueCodeNothingToAcknowledge, r.URL.Path)
	case errors.Is(err, database.ErrValueNothingToRevert):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Nothing To Revert",
			"the metric has no automatic correction to take back", valueCodeNothingToRevert, r.URL.Path)
	default:
		slog.Error("value decision failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store value decision", r.URL.Path)
	}
}
