package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// recomputeStatusResponse is the answer of RecomputeStatus for a run.
type recomputeStatusResponse struct {
	Status        string           `json:"status"` // running | completed | failed | skipped
	JobID         string           `json:"job_id"`
	ScheduleID    *string          `json:"schedule_id"`
	Processed     int64            `json:"processed"`
	Partial       int64            `json:"partial,omitempty"`
	SkippedStages map[string]int64 `json:"skipped_stages,omitempty"`
	// SkippedScopes are the parts a run of everything left out because this
	// server cannot serve them.
	SkippedScopes []string   `json:"skipped_scopes,omitempty"`
	Errors        int64      `json:"errors"`
	Total         int64      `json:"total"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	MessageCode   *string    `json:"message_code,omitempty"`
}

// recomputeWaitingResponse is the answer of RecomputeStatus while a
// schedule of the caller waits for its run. WaitReason is retry while a
// failed attempt waits for its retry at DueAt, else queued (not run yet,
// requested again, or started again after a server restart); DueAt is when
// the run became or becomes due. A start that waits long past DueAt waits
// for a task worker that can take it; the owner may withdraw it with
// DELETE /api/v1/task-schedules/{schedule_id}.
type recomputeWaitingResponse struct {
	Status     string     `json:"status"` // waiting
	ScheduleID string     `json:"schedule_id"`
	DueAt      *time.Time `json:"due_at,omitempty"`
	WaitReason string     `json:"wait_reason"` // queued | retry
}

// Wait reasons of recomputeWaitingResponse.
const (
	recomputeWaitQueued = "queued"
	recomputeWaitRetry  = "retry"
)

// recomputeEngineFailureCodes are the error codes the scheduler stores for a
// run it ended itself; for such a run the code is its message, not the
// progress message the run set before (as in the scheduler's run list).
var recomputeEngineFailureCodes = []string{
	tasks.CodeCancelled, tasks.CodeTimeout, tasks.CodeDiskLow, tasks.CodeInterrupted, tasks.CodeShutdown, tasks.CodePanic,
}

// recomputeRequeueTriggers are the next_trigger values of a schedule whose
// run the scheduler starts again by itself: a retry after a failed attempt,
// a restart after an orderly shutdown (start, or manual for a requested
// run), a run requested again.
var recomputeRequeueTriggers = []string{tasks.TriggerRetry, tasks.TriggerStart, tasks.TriggerManual}

// RecomputeStatus reports the caller's bulk recompute from background_jobs.
//
// With ?schedule_id= it reports that schedule of the caller (404 for a
// schedule that is not the caller's): its running run; waiting while it has
// no run yet, or while the scheduler starts it again by itself (a retry, a
// restart after a shutdown, a direct start or run-now requested again);
// else its latest run, or idle.
//
// Without it: the caller's running recompute; a direct start that waits for
// its run; else the latest recompute, reported as waiting when its schedule
// is started again by itself; else idle.
//
// A run that ended without work (a final skip, e.g. a map update in an area
// without activities) is reported as skipped with the skip reason as
// message_code.
//
// GET /api/v1/activities/recompute-status
func (h *Handler) RecomputeStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	scheduleID := r.URL.Query().Get("schedule_id")
	if scheduleID != "" {
		if _, err := uuid.Parse(scheduleID); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "schedule_id must be a UUID", r.URL.Path)
			return
		}
		run, err := h.latestRecomputeRun(ctx, userID, scheduleID, false)
		if err != nil {
			h.writeRecomputeStatusError(w, r, userID, err)
			return
		}
		if run != nil && run.Status == "running" {
			httputil.WriteJSON(w, http.StatusOK, run)
			return
		}
		waiting, found, err := h.recomputeScheduleWaiting(ctx, userID, scheduleID, run == nil)
		switch {
		case err != nil:
			h.writeRecomputeStatusError(w, r, userID, err)
		case !found:
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "schedule not found", r.URL.Path)
		case waiting != nil:
			httputil.WriteJSON(w, http.StatusOK, waiting)
		case run != nil:
			httputil.WriteJSON(w, http.StatusOK, run)
		default:
			httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "idle"})
		}
		return
	}

	run, err := h.latestRecomputeRun(ctx, userID, "", true)
	if err != nil {
		h.writeRecomputeStatusError(w, r, userID, err)
		return
	}
	if run != nil {
		httputil.WriteJSON(w, http.StatusOK, run)
		return
	}
	// A direct start that waits: not run yet, waiting for its retry, or
	// started again after a shutdown. A finished one is disabled.
	var (
		waitingID   string
		dueAt       *time.Time
		nextTrigger *string
	)
	err = h.DB.Pool.QueryRow(ctx, `
		SELECT id::text, next_run_at, next_trigger FROM task_schedules
		 WHERE scope = 'user' AND user_id = $1::uuid AND task_key = $2
		   AND interactive AND enabled AND NOT retired AND next_run_at IS NOT NULL
		 ORDER BY created_at LIMIT 1`, userID, RecomputeTaskKey).Scan(&waitingID, &dueAt, &nextTrigger)
	switch {
	case err == nil:
		httputil.WriteJSON(w, http.StatusOK, newRecomputeWaiting(waitingID, dueAt, nextTrigger))
		return
	case !errors.Is(err, pgx.ErrNoRows):
		h.writeRecomputeStatusError(w, r, userID, err)
		return
	}
	run, err = h.latestRecomputeRun(ctx, userID, "", false)
	if err != nil {
		h.writeRecomputeStatusError(w, r, userID, err)
		return
	}
	if run == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "idle"})
		return
	}
	if run.ScheduleID != nil {
		waiting, _, err := h.recomputeScheduleWaiting(ctx, userID, *run.ScheduleID, false)
		if err != nil {
			h.writeRecomputeStatusError(w, r, userID, err)
			return
		}
		if waiting != nil {
			httputil.WriteJSON(w, http.StatusOK, waiting)
			return
		}
	}
	httputil.WriteJSON(w, http.StatusOK, run)
}

func newRecomputeWaiting(scheduleID string, dueAt *time.Time, nextTrigger *string) recomputeWaitingResponse {
	reason := recomputeWaitQueued
	if nextTrigger != nil && *nextTrigger == tasks.TriggerRetry {
		reason = recomputeWaitRetry
	}
	return recomputeWaitingResponse{Status: "waiting", ScheduleID: scheduleID, DueAt: dueAt, WaitReason: reason}
}

// recomputeScheduleWaiting reports whether the caller's bulk recompute
// schedule scheduleID waits for a run that no run row shows yet (found is
// false for a schedule that is not the caller's). It waits for a manual request while disabled, or when it is
// enabled and either has no run yet (neverRan) or is due again by itself: a
// direct start that is due (only a once run that has not ended for good
// keeps it enabled), or a schedule whose run the scheduler starts again
// (recomputeRequeueTriggers). The caller has checked that no run of it
// runs.
func (h *Handler) recomputeScheduleWaiting(ctx context.Context, userID, scheduleID string, neverRan bool) (*recomputeWaitingResponse, bool, error) {
	var (
		waits       bool
		dueAt       *time.Time
		nextTrigger *string
	)
	err := h.DB.Pool.QueryRow(ctx, `
		SELECT NOT retired AND CASE WHEN enabled THEN
		        $4 OR (next_run_at IS NOT NULL AND (interactive OR COALESCE(next_trigger = ANY($5::text[]), false)))
		       ELSE disabled_run_requested_at IS NOT NULL END,
		       CASE WHEN enabled THEN next_run_at ELSE disabled_run_requested_at END,
		       CASE WHEN enabled THEN next_trigger ELSE 'manual' END
		  FROM task_schedules
		 WHERE id = $1::uuid AND scope = 'user' AND user_id = $2::uuid AND task_key = $3`,
		scheduleID, userID, RecomputeTaskKey, neverRan, recomputeRequeueTriggers).Scan(&waits, &dueAt, &nextTrigger)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read recompute schedule: %w", err)
	}
	if !waits {
		return nil, true, nil
	}
	out := newRecomputeWaiting(scheduleID, dueAt, nextTrigger)
	return &out, true, nil
}

func (h *Handler) writeRecomputeStatusError(w http.ResponseWriter, r *http.Request, userID string, err error) {
	slog.Error("reprocess-all: status failed", "user_id", userID, "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read recompute status", r.URL.Path)
}

// latestRecomputeRun returns the caller's latest bulk recompute run (of the
// schedule scheduleID when it is set; only a running one when runningOnly),
// or nil. Single-activity rows that older versions wrote with the bulk job
// type carry an entity and are left out. A run that ended without work is
// reported as skipped with its skip reason as message code.
func (h *Handler) latestRecomputeRun(ctx context.Context, userID, scheduleID string, runningOnly bool) (*recomputeStatusResponse, error) {
	var (
		out        recomputeStatusResponse
		current    int64
		errText    *string
		msgCode    *string
		rawParams  []byte
		skipped    bool
		skipReason *string
	)
	err := h.DB.Pool.QueryRow(ctx, `
		SELECT id::text, schedule_id::text, status, progress_current, progress_total, started_at, finished_at,
		       error, metadata->>'message_code', metadata->'params',
		       COALESCE(metadata->'skipped' = 'true'::jsonb, false), metadata->>'skip_reason'
		  FROM background_jobs
		 WHERE user_id = $1 AND job_type = $2 AND entity_id IS NULL
		   AND ($3 = '' OR schedule_id = NULLIF($3, '')::uuid)
		   AND (NOT $4 OR status = 'running')
		 ORDER BY started_at DESC, id DESC
		 LIMIT 1`, userID, recomputeAllJobType, scheduleID, runningOnly).Scan(
		&out.JobID, &out.ScheduleID, &out.Status, &current, &out.Total, &out.StartedAt, &out.FinishedAt,
		&errText, &msgCode, &rawParams, &skipped, &skipReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read recompute run: %w", err)
	}
	if out.Status != "running" && out.Status != "completed" {
		out.Status = "failed"
	}
	out.MessageCode = msgCode
	if out.Status == "failed" && errText != nil && slices.Contains(recomputeEngineFailureCodes, *errText) {
		out.MessageCode = errText
	}
	if out.Status == "completed" && skipped {
		out.Status = "skipped"
		out.MessageCode = skipReason
	}
	// The run keeps {processed, failed, total} in its message params; rows
	// without them (written before runs reported them) count every handled
	// activity as processed.
	out.Processed = current
	var params struct {
		Partial       int64            `json:"partial"`
		SkippedStages map[string]int64 `json:"skipped_stages"`
		SkippedScopes []string         `json:"skipped_scopes"`
		Processed     *int64           `json:"processed"`
		Failed        *int64           `json:"failed"`
	}
	if len(rawParams) > 0 && json.Unmarshal(rawParams, &params) == nil {
		out.Partial, out.SkippedStages, out.SkippedScopes = params.Partial, params.SkippedStages, params.SkippedScopes
		if params.Processed != nil && params.Failed != nil {
			out.Processed, out.Errors = *params.Processed, *params.Failed
		}
	}
	return &out, nil
}
