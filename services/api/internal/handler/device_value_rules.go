package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Device value rules: the user's policy per metric for one recording
// device.
//
//	GET    /api/v1/hardware/{id}/value-rules                → 200 {rules}
//	PUT    /api/v1/hardware/{id}/value-rules/{metric}       {policy} → 200 rule
//	DELETE /api/v1/hardware/{id}/value-rules/{metric}       → 204, 404 without a rule
//	POST   /api/v1/hardware/{id}/value-rules/apply          {dry_run} → 202 {job_id, activities}
//
// Storing a rule changes no decision by itself: it is an input of the
// value plan, so the device's activities report value_check.stale until
// they are re-checked. Removing a rule queues a re-check of the activities
// with a device_rule decision of it; the rule's other effects
// (a trust rule's suppressed hints) wait for a re-check like a stored
// rule. The user decides whether to apply a rule; apply
// starts a value_check job over the device's activities (a dry run counts
// what would change, including removed device_rule decisions, and writes
// nothing). Rules exist for recording devices only (422 for a sensor),
// because decisions follow the activity's recording device.

// Problem codes of the device value rules API (invalid_value_metric is
// shared with the value decision API).
const (
	valueCodeInvalidPolicy      = "invalid_value_policy"
	valueCodeRulesRecorderOnly  = "value_rules_recorder_only"
	valueCodeValueCheckRunning  = "already_running"
	valueCodeInvalidApplyParams = "invalid_value_apply"
)

// deviceValuePolicies are the policies the API accepts.
var deviceValuePolicies = map[string]valuecheck.DevicePolicy{
	string(valuecheck.PolicyStrict): valuecheck.PolicyStrict,
	string(valuecheck.PolicyTrust):  valuecheck.PolicyTrust,
}

type deviceValueRulesResponse struct {
	Rules []database.DeviceValueRule `json:"rules"`
}

type putDeviceValueRuleRequest struct {
	Policy string `json:"policy"`
}

type applyDeviceValueRulesRequest struct {
	DryRun *bool `json:"dry_run"`
}

type applyDeviceValueRulesResponse struct {
	JobID      string `json:"job_id"`
	Activities int    `json:"activities"`
}

// valueCheckBeforeRunningLookup is a test seam: it runs after an insert
// found a running value_check job and before that job's id is read.
var valueCheckBeforeRunningLookup func()

// valueRulesDevice resolves {id} to the user's recording device. It writes
// 404 for a malformed id, an unknown device or another user's device, and
// 422 for a sensor.
func (h *Handler) valueRulesDevice(w http.ResponseWriter, r *http.Request) (userID string, device *model.Device, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", nil, false
	}
	id := chi.URLParam(r, "id")
	if _, err := uuid.Parse(id); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "hardware device not found", r.URL.Path)
		return "", nil, false
	}
	device, err := h.DB.GetHWDevice(r.Context(), id)
	if err != nil {
		slog.Error("get hardware device failed", "error", err, "id", id)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get hardware device", r.URL.Path)
		return "", nil, false
	}
	if device == nil || device.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "hardware device not found", r.URL.Path)
		return "", nil, false
	}
	if device.Type != "recorder" {
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Unprocessable Entity",
			"value rules exist for recording devices only", valueCodeRulesRecorderOnly, r.URL.Path)
		return "", nil, false
	}
	return userID, device, true
}

// valueRulesMetric reads {metric}; 400 invalid_value_metric otherwise.
func valueRulesMetric(w http.ResponseWriter, r *http.Request) (valuecheck.Metric, bool) {
	m, ok := valueDecisionMetrics[chi.URLParam(r, "metric")]
	if !ok {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"metric must be distance, elevation or moving_time", valueCodeInvalidMetric, r.URL.Path)
	}
	return m, ok
}

// ListDeviceValueRules handles GET /api/v1/hardware/{id}/value-rules.
func (h *Handler) ListDeviceValueRules(w http.ResponseWriter, r *http.Request) {
	userID, device, ok := h.valueRulesDevice(w, r)
	if !ok {
		return
	}
	rules, err := h.DB.ListDeviceValueRules(r.Context(), userID, device.ID)
	if err != nil {
		slog.Error("list device value rules failed", "error", err, "device_id", device.ID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list value rules", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, deviceValueRulesResponse{Rules: rules})
}

// PutDeviceValueRule handles PUT /api/v1/hardware/{id}/value-rules/{metric}.
func (h *Handler) PutDeviceValueRule(w http.ResponseWriter, r *http.Request) {
	userID, device, ok := h.valueRulesDevice(w, r)
	if !ok {
		return
	}
	m, ok := valueRulesMetric(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[putDeviceValueRuleRequest](w, r)
	if !ok {
		return
	}
	policy, ok := deviceValuePolicies[req.Policy]
	if !ok {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"policy must be strict or trust", valueCodeInvalidPolicy, r.URL.Path)
		return
	}
	rule, err := h.DB.PutDeviceValueRule(r.Context(), userID, device.ID, m, policy)
	if errors.Is(err, database.ErrNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "hardware device not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("put device value rule failed", "error", err, "device_id", device.ID, "metric", m)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store value rule", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, rule)
}

// DeleteDeviceValueRule handles DELETE /api/v1/hardware/{id}/value-rules/{metric}.
func (h *Handler) DeleteDeviceValueRule(w http.ResponseWriter, r *http.Request) {
	userID, device, ok := h.valueRulesDevice(w, r)
	if !ok {
		return
	}
	m, ok := valueRulesMetric(w, r)
	if !ok {
		return
	}
	deleted, err := h.DB.DeleteDeviceValueRule(r.Context(), userID, device.ID, m)
	if err != nil {
		slog.Error("delete device value rule failed", "error", err, "device_id", device.ID, "metric", m)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete value rule", r.URL.Path)
		return
	}
	if !deleted {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "value rule not found", r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ApplyDeviceValueRules handles POST /api/v1/hardware/{id}/value-rules/apply.
//
// It starts a value_check job over the device's activities: 202 {job_id,
// activities}. A device without activities starts no job (an empty id list
// would mean every activity of the user): 200 {job_id: "", activities: 0}.
// A running value_check job of the user: 409 already_running with its
// job_id.
func (h *Handler) ApplyDeviceValueRules(w http.ResponseWriter, r *http.Request) {
	userID, device, ok := h.valueRulesDevice(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[applyDeviceValueRulesRequest](w, r)
	if !ok {
		return
	}
	if req.DryRun == nil {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"dry_run is required", valueCodeInvalidApplyParams, r.URL.Path)
		return
	}
	ids, err := h.DB.ListDeviceActivityIDs(r.Context(), userID, device.ID)
	if err != nil {
		slog.Error("list device activities failed", "error", err, "device_id", device.ID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list device activities", r.URL.Path)
		return
	}
	if len(ids) == 0 {
		httputil.WriteJSON(w, http.StatusOK, applyDeviceValueRulesResponse{JobID: "", Activities: 0})
		return
	}
	jobID, started, err := h.startValueCheck(r.Context(), userID, database.ValueCheckJobParams{
		Origin: database.ValueCheckOriginDeviceRule, DeviceID: device.ID, ActivityIDs: ids, DryRun: *req.DryRun,
	})
	if err != nil {
		slog.Error("start value check job failed", "error", err, "device_id", device.ID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to start value check", r.URL.Path)
		return
	}
	if !started {
		httputil.WriteProblemWithJob(w, http.StatusConflict, "Conflict",
			"a value check is already running", valueCodeValueCheckRunning, jobID, r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, applyDeviceValueRulesResponse{JobID: jobID, Activities: len(ids)})
}

// startValueCheck inserts the user's value_check job with params p; the
// device value rules apply and the re-check of a selection both start it
// here, and they share the user's one running value_check job. When a job
// is already running it returns that job's id with started = false; a
// running job that completes between the insert and the lookup leaves no
// id, so the insert is tried once more.
func (h *Handler) startValueCheck(ctx context.Context, userID string, p database.ValueCheckJobParams) (jobID string, started bool, err error) {
	for range 2 {
		jobID, started, err = h.EnqueueValueCheckJob(ctx, userID, p)
		if err != nil || started {
			return jobID, started, err
		}
		if hook := valueCheckBeforeRunningLookup; hook != nil {
			hook()
		}
		running, err := h.DB.GetRunningBackgroundJobID(ctx, userID, database.JobTypeValueCheck)
		if err != nil {
			return "", false, err
		}
		if running != "" {
			return running, false, nil
		}
	}
	return "", false, errors.New("value check job neither started nor running")
}
