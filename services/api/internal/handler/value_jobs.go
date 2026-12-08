package handler

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// valueJobTypes are the job types GET /value-jobs/{id} serves.
var valueJobTypes = []string{database.JobTypeValueCheck, database.JobTypeValueBulk}

// valueJobResponse is the status of a value job. ValueCheck and ValueBulk
// carry the counts a value_check or value_bulk job stores after every
// batch (absent before the first batch); the job's raw metadata is never
// returned.
type valueJobResponse struct {
	ID              string                        `json:"id"`
	JobType         string                        `json:"job_type"`
	Status          string                        `json:"status"`
	ProgressCurrent int64                         `json:"progress_current"`
	ProgressTotal   int64                         `json:"progress_total"`
	Error           *string                       `json:"error"`
	ValueCheck      *database.ValueCheckJobCounts `json:"value_check,omitempty"`
	ValueBulk       *database.ValueBulkJobCounts  `json:"value_bulk,omitempty"`
}

// GetValueJob returns the status of one of the user's value jobs.
// GET /api/v1/value-jobs/{id}
//
// 404 for an id that is not a job id, a job of another user, or a job of
// another type. The status is running until the job ends with completed,
// completed_with_errors, failed or cancelled.
func (h *Handler) GetValueJob(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	jobID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(jobID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "job not found", r.URL.Path)
		return
	}
	var job *database.BackgroundJob
	for _, jt := range valueJobTypes {
		j, err := h.DB.GetBackgroundJobByType(r.Context(), userID, jt, jobID)
		if err != nil {
			slog.Error("value job read failed", "job_id", jobID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load job", r.URL.Path)
			return
		}
		if j != nil {
			job = j
			break
		}
	}
	if job == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "job not found", r.URL.Path)
		return
	}
	out := valueJobResponse{
		ID: job.ID, JobType: job.JobType, Status: job.Status,
		ProgressCurrent: job.ProgressCurrent, ProgressTotal: job.ProgressTotal, Error: job.Error,
	}
	if job.JobType == database.JobTypeValueCheck {
		counts, ok, err := database.ValueCheckCountsFromMetadata(job.Metadata)
		switch {
		case err != nil:
			slog.Error("value job: read value check counts failed", "job_id", job.ID, "error", err)
		case ok:
			out.ValueCheck = &counts
		}
	}
	if job.JobType == database.JobTypeValueBulk {
		counts, ok, err := database.ValueBulkCountsFromMetadata(job.Metadata)
		switch {
		case err != nil:
			slog.Error("value job: read value bulk counts failed", "job_id", job.ID, "error", err)
		case ok:
			out.ValueBulk = &counts
		}
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}
