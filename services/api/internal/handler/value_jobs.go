package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// valueJobTypes are the job types GET /value-jobs/{id} serves. A
// value_transition job (the id of a 202 from the value decision and split
// routes) is served with its status and progress only: it is the user's
// shared worker for every pending transition, so its end says nothing about
// one request; GET …/value-check/status reports each transition.
var valueJobTypes = []string{database.JobTypeValueCheck, database.JobTypeValueBulk, database.JobTypeValueTransition}

// valueJobResponse is the status of a value job. ValueCheck and ValueBulk
// carry the counts a value_check or value_bulk job stores after every
// batch (absent before the first batch). DryRun, Origin, Selection and
// DeviceID (value_check) and Action (value_bulk) describe the run from
// its insert on, so a client can show what runs before the first batch;
// the job's raw metadata and run_params (with their id lists) are never
// returned.
type valueJobResponse struct {
	ID              string                        `json:"id"`
	JobType         string                        `json:"job_type"`
	Status          string                        `json:"status"`
	ProgressCurrent int64                         `json:"progress_current"`
	ProgressTotal   int64                         `json:"progress_total"`
	Error           *string                       `json:"error"`
	DryRun          *bool                         `json:"dry_run,omitempty"`
	Origin          string                        `json:"origin,omitempty"`
	Selection       *valueJobSelection            `json:"selection,omitempty"`
	DeviceID        string                        `json:"device_id,omitempty"`
	Action          string                        `json:"action,omitempty"`
	CancelRequested bool                          `json:"cancel_requested,omitempty"`
	ValueCheck      *database.ValueCheckJobCounts `json:"value_check,omitempty"`
	ValueBulk       *database.ValueBulkJobCounts  `json:"value_bulk,omitempty"`
}

// valueJobSelection describes which activities a value_check job covers:
// kind ids (with the number of ids), filter (with the filter) or all.
type valueJobSelection struct {
	Kind       string                     `json:"kind"`
	Activities *int                       `json:"activities,omitempty"`
	Filter     *database.ValueCheckFilter `json:"filter,omitempty"`
}

// Problem codes of a cancel request: a value job that no longer runs, and a
// value job of a type that cannot be cancelled (value_bulk,
// value_transition).
const (
	valueCodeValueJobNotRunning     = "value_job_not_running"
	valueCodeValueJobNotCancellable = "value_job_not_cancellable"
)

// valueJobNotRunningProblem is the 409 body of such a request: the problem
// with the job's id and its status (job_status; status is the HTTP status
// of the problem).
type valueJobNotRunningProblem struct {
	model.ProblemDetail
	JobStatus string `json:"job_status"`
}

// valueJobByID resolves {id} to one of the user's value jobs; it writes 404
// for an id that is not a job id, a job of another user or a job of
// another type, and 500 on a read failure.
func (h *Handler) valueJobByID(w http.ResponseWriter, r *http.Request, userID string, types ...string) (*database.BackgroundJob, bool) {
	jobID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(jobID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "job not found", r.URL.Path)
		return nil, false
	}
	for _, jt := range types {
		j, err := h.DB.GetBackgroundJobByType(r.Context(), userID, jt, jobID)
		if err != nil {
			slog.Error("value job read failed", "job_id", jobID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load job", r.URL.Path)
			return nil, false
		}
		if j != nil {
			return j, true
		}
	}
	httputil.WriteError(w, http.StatusNotFound, "Not Found", "job not found", r.URL.Path)
	return nil, false
}

// GetValueJob returns the status of one of the user's value jobs.
// GET /api/v1/value-jobs/{id}
//
// 404 for an id that is not a job id, a job of another user, or a job of
// another type. The status is running until the job ends with completed,
// failed or cancelled (per-activity errors of a completed value_check or
// value_bulk job are counted in its counts).
//
// The counts in the metadata are a progress report, counted at most once:
// they are stored with the job's cursor, and a worker that takes over the
// job after a crash or restart repeats the activities after the stored
// cursor. Work those activities committed before the takeover is then not
// counted again (value_check: such an activity counts as unchanged;
// value_bulk: its item no longer matches or counts as skipped), so the
// counts can be lower than the work done; the end state is complete.
func (h *Handler) GetValueJob(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	job, ok := h.valueJobByID(w, r, userID, valueJobTypes...)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, valueJobBody(job))
}

// CancelValueJob asks the user's running value_check job to stop.
// POST /api/v1/value-jobs/{id}/cancel
//
// A job no worker holds is cancelled at once (200, status cancelled). A
// job a worker runs gets the request and stays running until the worker
// has finished the activities in progress (up to four at once) and ends
// the job as cancelled with its final counts (200, status running,
// cancel_requested true); a request that reaches the worker after its
// last activity ends as completed. 404
// for an id that is not a job id, another user's job or a job of another
// type; 409 value_job_not_cancellable with job_id for the user's value_bulk
// or value_transition job (it is never cancelled); 409
// value_job_not_running with job_id and job_status for the user's
// value_check job that no longer runs.
func (h *Handler) CancelValueJob(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	jobID := chi.URLParam(r, "id")
	res, err := h.DB.RequestLeaseJobCancel(r.Context(), userID, database.JobTypeValueCheck, jobID)
	if err != nil {
		slog.Error("value job cancel failed", "job_id", jobID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to cancel job", r.URL.Path)
		return
	}
	// Read after the request so the body shows its effect.
	job, ok := h.valueJobByID(w, r, userID, valueJobTypes...)
	if !ok {
		return
	}
	if job.JobType != database.JobTypeValueCheck {
		httputil.WriteProblemWithJob(w, http.StatusConflict, "Conflict",
			"this value job cannot be cancelled", valueCodeValueJobNotCancellable, job.ID, r.URL.Path)
		return
	}
	if res == "" {
		writeValueJobNotRunning(w, r, job)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, valueJobBody(job))
}

func writeValueJobNotRunning(w http.ResponseWriter, r *http.Request, job *database.BackgroundJob) {
	body := valueJobNotRunningProblem{
		ProblemDetail: model.ProblemDetail{
			Type:     "https://skadia.io/errors/" + valueCodeValueJobNotRunning,
			Title:    "Conflict",
			Status:   http.StatusConflict,
			Detail:   "the value check is no longer running",
			Code:     valueCodeValueJobNotRunning,
			Instance: r.URL.Path,
			JobID:    job.ID,
		},
		JobStatus: job.Status,
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusConflict)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

// valueJobBody builds the response of a value job.
func valueJobBody(job *database.BackgroundJob) valueJobResponse {
	out := valueJobResponse{
		ID: job.ID, JobType: job.JobType, Status: job.Status,
		ProgressCurrent: job.ProgressCurrent, ProgressTotal: job.ProgressTotal, Error: job.Error,
	}
	if len(job.RunParams) > 0 {
		var flags struct {
			CancelRequested bool `json:"cancel_requested"`
		}
		if err := json.Unmarshal(job.RunParams, &flags); err == nil {
			out.CancelRequested = flags.CancelRequested && job.Status == "running"
		}
	}
	switch job.JobType {
	case database.JobTypeValueCheck:
		if p, err := database.ParseValueCheckJobParams(job.UserID, job.RunParams); err != nil {
			// A job with params it refuses ends as failed; the status says so.
			slog.Warn("value job: read value check params failed", "job_id", job.ID, "error", err)
		} else {
			out.DryRun = new(p.DryRun)
			out.Origin = p.Origin
			out.Selection = valueCheckSelectionOf(p)
			if p.Origin == database.ValueCheckOriginDeviceRule {
				out.DeviceID = p.DeviceID
			}
		}
		counts, ok, err := database.ValueCheckCountsFromMetadata(job.Metadata)
		switch {
		case err != nil:
			slog.Error("value job: read value check counts failed", "job_id", job.ID, "error", err)
		case ok:
			out.ValueCheck = &counts
		}
	case database.JobTypeValueBulk:
		var p database.ValueBulkJobParams
		if err := json.Unmarshal(job.RunParams, &p); err != nil {
			slog.Warn("value job: read value bulk params failed", "job_id", job.ID, "error", err)
		} else {
			out.Action = string(p.Action)
		}
		counts, ok, err := database.ValueBulkCountsFromMetadata(job.Metadata)
		switch {
		case err != nil:
			slog.Error("value job: read value bulk counts failed", "job_id", job.ID, "error", err)
		case ok:
			out.ValueBulk = &counts
		}
	}
	return out
}

// valueCheckSelectionOf describes the selection of a value_check job
// without its id list.
func valueCheckSelectionOf(p database.ValueCheckJobParams) *valueJobSelection {
	switch {
	case len(p.ActivityIDs) > 0:
		return &valueJobSelection{Kind: "ids", Activities: new(len(p.ActivityIDs))}
	case p.Filter != nil:
		return &valueJobSelection{Kind: "filter", Filter: p.Filter}
	default:
		return &valueJobSelection{Kind: "all"}
	}
}
