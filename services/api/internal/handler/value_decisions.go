package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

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
//
// All three take an optional If-Match with the metric's version from
// value_check (0 when the metric has no decision row yet): 3, "3" or
// W/"3". A mismatch returns 409 with the current value_check. Success
// returns 200 with the resulting value_check and the metric's version as
// ETag; a request that first has to re-read the original file returns 202
// {job_id, status}.

// Problem codes of the value decision API.
const (
	valueCodeInvalidMetric        = "invalid_value_metric"
	valueCodeInvalidSource        = "invalid_value_source"
	valueCodeInvalidDecision      = "invalid_value_decision"
	valueCodeSourceUnavailable    = "value_source_unavailable"
	valueCodeVersionConflict      = "value_decision_version_conflict"
	valueCodeDEMTransition        = "dem_transition_unsupported"
	valueCodeNotApplicable        = "value_check_not_applicable"
	valueCodeNothingToAcknowledge = "nothing_to_acknowledge"
	valueCodeInvalidIfMatch       = "invalid_if_match"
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
// Body: {"source": "file"|"gps"|"recording"|"group", "source_activity_id": "<uuid>"}
// (source_activity_id with group only). An elevation dem request, and any
// elevation change while the stored elevation decision is dem, return 422
// dem_transition_unsupported (the elevation correction endpoints handle
// DEM). file for a distance whose imported value is not stored returns 202
// and re-reads the original file first.
func (h *Handler) PutActivityValueDecision(w http.ResponseWriter, r *http.Request) {
	userID, activity, m, ifVersion, ok := h.valueDecisionTarget(w, r)
	if !ok {
		return
	}
	var req putValueDecisionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	src, known := valueDecisionSources[req.Source]
	if !known {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"source must be file, gps, recording or group", valueCodeInvalidSource, r.URL.Path)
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
	if m == valuecheck.MetricDistance && src == valuecheck.SourceFile {
		h.requestDistanceDecision(w, r, userID, activity.ID, ud)
		return
	}
	h.applyValueDecision(w, r, userID, activity.ID, ud)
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
	if m == valuecheck.MetricDistance {
		// Without a decision the file distance applies, so it must be known.
		h.requestDistanceDecision(w, r, userID, activity.ID,
			database.UserDecision{Metric: m, Clear: true, IfVersion: ifVersion})
		return
	}
	h.applyValueDecision(w, r, userID, activity.ID, database.UserDecision{Metric: m, Clear: true, IfVersion: ifVersion})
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

// requestDistanceDecision records a distance decision (file, gps or clear)
// through the value transitions and writes the response: 202 with the
// user's value_transition job when the decision needs background work (gps
// always, file or clear while the stored file distance is unknown), else
// 200 with the value check after the decision was stored at once. 409 on a
// version mismatch, 422 no_original_file when the unknown file distance
// cannot be restored because no original file is readable.
func (h *Handler) requestDistanceDecision(w http.ResponseWriter, r *http.Request, userID, activityID string, ud database.UserDecision) {
	restorable := true
	if ud.Source != valuecheck.SourceGPS {
		unknown, err := h.DB.ValueFileUnknown(r.Context(), activityID, valuecheck.MetricDistance)
		if err == nil && unknown {
			restorable, err = h.originalFileReadable(r.Context(), activityID)
		}
		if err != nil {
			slog.Error("value decision: read file value failed", "activity_id", activityID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
			return
		}
	}
	queued, ch, err := h.DB.RequestDistanceTransition(r.Context(), activityID, userID, ud, restorable)
	switch {
	case err == nil:
	case ch.ActivityID != "":
		// Committed; only a follow-up step (AfterTotalsChange) failed.
		slog.Error("value decision: follow-up after totals change failed", "activity_id", activityID, "error", err)
	case errors.Is(err, database.ErrDistanceFileUnrestorable):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "No Original File",
			"the imported distance is not stored and the original file cannot be read, so it cannot be restored",
			valueTransitionCodeNoOriginal, r.URL.Path)
		return
	default:
		h.writeValueDecisionError(w, r, activityID, err)
		return
	}
	if !queued {
		h.refreshActivityMetaCompanion(r.Context(), userID, activityID)
		h.writeValueCheckState(w, r, activityID, valuecheck.MetricDistance)
		return
	}
	jobID, err := h.startValueTransitionJob(r.Context(), userID)
	if err != nil {
		// The transition is committed; the runner's sweep starts the job.
		slog.Error("value decision: start value transition job failed", "activity_id", activityID, "error", err)
	}
	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID, "status": "started"})
}

// applyValueDecision runs the decision through the write path, refreshes
// the .meta companion and writes the resulting state.
func (h *Handler) applyValueDecision(w http.ResponseWriter, r *http.Request, userID, activityID string, ud database.UserDecision) {
	ch, err := h.DB.SetActivityValueDecision(r.Context(), activityID, ud)
	if err != nil && ch.ActivityID != "" {
		// The decision is committed; only a follow-up step
		// (AfterTotalsChange) failed.
		slog.Error("value decision: follow-up after totals change failed", "activity_id", activityID, "error", err)
		err = nil
	}
	if err != nil {
		h.writeValueDecisionError(w, r, activityID, err)
		return
	}
	h.refreshActivityMetaCompanion(r.Context(), userID, activityID)
	h.writeValueCheckState(w, r, activityID, ud.Metric)
}

// writeValueCheckState writes 200 with the activity's value_check and the
// metric's version as ETag.
func (h *Handler) writeValueCheckState(w http.ResponseWriter, r *http.Request, activityID string, m valuecheck.Metric) {
	vc, err := h.DB.GetActivityValueCheck(r.Context(), activityID)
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
func (h *Handler) writeValueDecisionError(w http.ResponseWriter, r *http.Request, activityID string, err error) {
	switch {
	case errors.Is(err, database.ErrValueDecisionVersion):
		vc, getErr := h.DB.GetActivityValueCheck(r.Context(), activityID)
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
	case errors.Is(err, database.ErrValueDEMTransition):
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "DEM Transition Unsupported",
			"the elevation model is applied and removed through the elevation correction actions", valueCodeDEMTransition, r.URL.Path)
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
	default:
		slog.Error("value decision failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store value decision", r.URL.Path)
	}
}
