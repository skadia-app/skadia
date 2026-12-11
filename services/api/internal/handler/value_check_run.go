package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// Re-check of the value plausibility of stored activities, started by the
// user over a selection of their activities:
//
//	POST /api/v1/activities/value-check
//	{"dry_run": true,                                  // required
//	 "activity_ids": ["<uuid>", …],                    // optional, at most 5000 of the user's activities
//	 "filter": {"sport_types": […], "format": "fit",
//	            "before": "<time>", "after": "<time>"}, // optional, as the reprocess filter
//	 "from_job": "<preview job id>"}                   // optional, real run only
//
// It starts the user's value_check job with origin workshop. A dry run
// (preview) counts what would change and writes no decision; the real
// run that confirms a preview names it in from_job, and the server copies
// the preview's selection, so the run covers what the user saw even when
// the page's filters changed since. The device value rules apply starts
// the same job type; the user has one running value_check job at a time.

// valueCodeInvalidValueCheckSelection: the selection of a re-check request
// is not valid.
const valueCodeInvalidValueCheckSelection = "invalid_value_check_selection"

// valueCheckRunMaxBody caps the request body (5000 ids fit easily).
const valueCheckRunMaxBody = 1 << 20

type valueCheckRunRequest struct {
	DryRun      *bool                      `json:"dry_run"`
	ActivityIDs *[]string                  `json:"activity_ids"`
	Filter      *database.ValueCheckFilter `json:"filter"`
	FromJob     *string                    `json:"from_job"`
}

type valueCheckRunResponse struct {
	JobID      string `json:"job_id"`
	Activities int64  `json:"activities"`
}

// StartValueCheckRun starts a re-check of the user's activities.
//
// POST /api/v1/activities/value-check
//
// Without activity_ids and filter every activity of the user is selected;
// ids and filter exclude each other. 400 invalid_value_apply without
// dry_run; 400 invalid_value_check_selection for ids together with a
// filter, ids that are empty, malformed, more than 5000 or not all the
// user's, and for a from_job that is not the user's completed Workshop
// dry run or that comes with dry_run true, ids or a filter. No selected
// activity → 200 {"job_id": "", "activities": 0} without a job; else 202
// {"job_id", "activities": n} with n the activities selected now; 409
// already_running with job_id while a value_check job of the user runs
// (also a device rule apply). Progress and counts: GET /value-jobs/{id}.
func (h *Handler) StartValueCheckRun(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var req valueCheckRunRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, valueCheckRunMaxBody)).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.DryRun == nil {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"dry_run is required", valueCodeInvalidApplyParams, r.URL.Path)
		return
	}
	invalid := func(msg string) {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", msg, valueCodeInvalidValueCheckSelection, r.URL.Path)
	}

	p := database.ValueCheckJobParams{Origin: database.ValueCheckOriginWorkshop, DryRun: *req.DryRun}
	switch {
	case req.FromJob != nil:
		if *req.DryRun || req.ActivityIDs != nil || req.Filter != nil {
			invalid("from_job confirms a preview: it takes dry_run false and no activity_ids or filter")
			return
		}
		sel, msg, err := h.valueCheckPreviewSelection(r, userID, *req.FromJob)
		if err != nil {
			slog.Error("value check: read preview job failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load preview", r.URL.Path)
			return
		}
		if msg != "" {
			invalid(msg)
			return
		}
		p.ActivityIDs, p.Filter = sel.ActivityIDs, sel.Filter
	case req.ActivityIDs != nil && req.Filter != nil:
		invalid("activity_ids and filter exclude each other")
		return
	case req.ActivityIDs != nil:
		ids, msg := valueBulkActivityIDs(*req.ActivityIDs)
		if msg == "" {
			n, err := h.DB.CountOwnedActivities(r.Context(), userID, ids)
			if err != nil {
				slog.Error("value check: check activity ids failed", "error", err)
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check activities", r.URL.Path)
				return
			}
			if n != len(ids) {
				msg = "activity_ids must be ids of your activities"
			}
		}
		if msg != "" {
			invalid(msg)
			return
		}
		// Sorted like the job walks them (id order).
		slices.Sort(ids)
		p.ActivityIDs = ids
	case req.Filter != nil:
		p.Filter = valueCheckFilterOrNil(*req.Filter)
	}

	n, err := h.DB.CountValueCheckSelection(r.Context(), userID, p)
	if errors.Is(err, database.ErrInvalidValueCheckParams) {
		invalid("the selection is not valid")
		return
	}
	if err != nil {
		slog.Error("value check: count selection failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count activities", r.URL.Path)
		return
	}
	if n == 0 {
		httputil.WriteJSON(w, http.StatusOK, valueCheckRunResponse{JobID: "", Activities: 0})
		return
	}
	jobID, started, err := h.startValueCheck(r.Context(), userID, p)
	if err != nil {
		slog.Error("value check: start job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to start value check", r.URL.Path)
		return
	}
	if !started {
		httputil.WriteProblemWithJob(w, http.StatusConflict, "Conflict",
			"a value check is already running", valueCodeValueCheckRunning, jobID, r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, valueCheckRunResponse{JobID: jobID, Activities: n})
}

// valueCheckPreviewSelection reads the selection of the preview a real
// run confirms: the user's completed value_check dry run started from the
// Workshop. msg is the reason the job does not qualify.
func (h *Handler) valueCheckPreviewSelection(r *http.Request, userID, jobID string) (sel database.ValueCheckJobParams, msg string, err error) {
	const notPreview = "from_job must be a completed preview of yours"
	if _, err := uuid.Parse(jobID); err != nil {
		return sel, notPreview, nil
	}
	job, err := h.DB.GetBackgroundJobByType(r.Context(), userID, database.JobTypeValueCheck, jobID)
	if err != nil {
		return sel, "", err
	}
	if job == nil || job.Status != "completed" {
		return sel, notPreview, nil
	}
	p, err := database.ParseValueCheckJobParams(userID, job.RunParams)
	if err != nil || p.Origin != database.ValueCheckOriginWorkshop || !p.DryRun {
		return sel, notPreview, nil
	}
	return p, "", nil
}

// valueCheckFilterOrNil returns nil for a filter without a set field (it
// selects every activity, like no filter).
func valueCheckFilterOrNil(f database.ValueCheckFilter) *database.ValueCheckFilter {
	if len(f.SportTypes) == 0 && f.Format == "" && f.Before == nil && f.After == nil {
		return nil
	}
	return &f
}
