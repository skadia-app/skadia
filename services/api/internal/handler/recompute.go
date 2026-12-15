package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/strava"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// segCollector accumulates segment IDs that need rank updates across concurrent
// reprocessActivity calls. When non-nil it is passed to reprocessActivity to
// defer ranking until after all workers complete.
type segCollector struct {
	m sync.Map // key: segmentID (string) → struct{}
}

// add records a segment ID for deferred ranking.
func (c *segCollector) add(segID string) { c.m.Store(segID, struct{}{}) }

// forEach iterates over all collected segment IDs.
func (c *segCollector) forEach(fn func(segID string)) {
	c.m.Range(func(k, _ any) bool {
		fn(k.(string))
		return true
	})
}

// RecomputeActivity re-downloads the original file from S3, parses it again,
// and replaces all derived data (streams, track, sensors, metrics). User-defined
// fields (title, description, tags, visibility) are preserved.
//
// POST /api/v1/activities/{id}/recompute
func (h *Handler) RecomputeActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	id := chi.URLParam(r, "id")

	// Verify ownership.
	activity, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("reprocess: get activity failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	if activity.ImportPendingHash != nil {
		httputil.WriteError(w, http.StatusConflict, "Conflict", errReprocessPending.Error(), r.URL.Path)
		return
	}

	// Parse optional scope from query string: ?scope=speed_smooth&scope=streams
	scope, scopeErr := parseRecomputeScopeValues(r.URL.Query()["scope"])
	if scopeErr != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", scopeErr.Error(), r.URL.Path)
		return
	}
	scopeFlags := buildRecomputeScopeFlags(scope)
	if key, reason := h.recomputeScopeUnavailableReason(r.Context(), scope); key != "" {
		writeFeatureUnavailable(w, r, key, reason)
		return
	}

	// Multisport parent: reprocess all children asynchronously via background job.
	if activity.SportType == "multisport" {
		children, err := h.DB.GetChildActivities(r.Context(), id)
		if err != nil {
			slog.Error("reprocess multisport: get children failed", "id", id, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get child activities", r.URL.Path)
			return
		}
		parentID := id
		parentName := activity.Title
		if parentName == nil {
			auto := "Multisport"
			parentName = &auto
		}
		jobID, err := h.DB.InsertBackgroundJob(r.Context(), userID, "recompute_multisport", &parentID, parentName, int64(len(children)+1))
		if err != nil {
			slog.Error("reprocess multisport: create job failed", "id", id, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create background job", r.URL.Path)
			return
		}

		go func() {
			ctx := context.Background()
			failures := 0
			defer func() {
				message := ""
				if failures > 0 {
					message = "multisport_recompute_failed"
					h.setBackgroundJobI18nMetadata(ctx, jobID, adminJobI18n{
						MessageCode: "jobs.multisportFailed", StatusCode: "failed",
						Params: map[string]any{"count": failures},
					})
				}
				if err := h.DB.CompleteBackgroundJob(ctx, jobID, failures > 0, message); err != nil {
					slog.Error("complete multisport recompute", "error", err)
				}
			}()
			if scopeFlags.autoTitleOnly() {
				_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, "Multisport")
				if err := enrichment.RunAutoTitle(ctx, h.DB, userID, parentID); err != nil {
					failures++
					slog.Error("reprocess multisport: parent auto title failed", "parent_id", parentID, "error", err)
				} else {
					h.refreshActivityFilePathBestEffort(ctx, userID, parentID, "")
				}
				_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)
				for i, child := range children {
					_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, fmt.Sprintf("Disziplin %d/%d", i+1, len(children)))
					if err := enrichment.RunAutoTitle(ctx, h.DB, child.UserID, child.ID); err != nil {
						failures++
						slog.Error("reprocess multisport: child auto title failed", "parent_id", parentID, "child_id", child.ID, "error", err)
					} else {
						h.refreshActivityFilePathBestEffort(ctx, child.UserID, child.ID, "")
					}
					_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(i+2))
				}
				slog.Info("reprocess multisport: auto title done", "id", parentID, "children", len(children))
				return
			}
			for i, child := range children {
				_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, fmt.Sprintf("Disziplin %d/%d", i+1, len(children)))
				_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(i))
				if err := h.reprocessActivity(ctx, child.ID, child.UserID, scope, 0, false, nil); err != nil {
					failures++
					slog.Error("reprocess multisport: child failed", "parent_id", parentID, "child_id", child.ID, "error", err)
					// Continue with remaining children — one failure must not abort the whole job.
				}
			}
			if len(scope) == 1 && scope["devices"] {
				_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(len(children)+1))
				return
			}
			_ = h.DB.UpdateBackgroundJobPhase(ctx, jobID, "Zusammenfassen")
			_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(len(children)))
			if aggrErr := h.DB.AggregateParentMetrics(ctx, parentID); aggrErr != nil {
				failures++
				slog.Warn("reprocess multisport: aggregate failed", "id", parentID, "error", aggrErr)
			}
			if scopeFlags.doAutoTitle {
				if err := enrichment.RunAutoTitle(ctx, h.DB, userID, parentID); err != nil {
					failures++
					slog.Error("reprocess multisport: parent auto title failed", "parent_id", parentID, "error", err)
				} else {
					h.refreshActivityFilePathBestEffort(ctx, userID, parentID, "")
				}
			}
			slog.Info("reprocess multisport: done", "id", parentID, "children", len(children))
		}()

		httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
		return
	}

	// Parse optional smooth_window as half-radius (1-3, default 2).
	// Total window = 2*smooth_window + 1 (always odd for clean median).
	smoothWindow := activityutil.DefaultSpeedSmoothingWindow
	if w := r.URL.Query().Get("smooth_window"); w != "" {
		if wn, err := strconv.Atoi(w); err == nil && wn >= 1 && wn <= 3 {
			smoothWindow = wn
		}
	}

	// Run in background goroutine with context.Background — client disconnect
	// must NOT cancel the work. Returns 202 immediately with job_id for polling.
	activityName := activity.Title
	if activityName == nil {
		auto := activity.SportType
		activityName = &auto
	}
	jobID, jobErr := h.DB.InsertBackgroundJob(r.Context(), userID, "activity_recompute", &id, activityName, 1)
	if jobErr != nil {
		slog.Warn("reprocess: failed to insert background job", "id", id, "error", jobErr)
		// Use a random ID so the client always gets a non-empty job_id to reference,
		// even if the background_jobs row could not be created (e.g. DB connectivity issue).
		jobID = uuid.New().String()
	}

	go func() {
		ctx := context.Background()
		if err := h.reprocessActivity(ctx, id, userID, scope, smoothWindow, false, nil); err != nil {
			slog.Error("reprocess: failed", "id", id, "error", err)
			if jobErr == nil {
				if errors.Is(err, database.ErrRecorderConfigured) {
					h.setBackgroundJobI18nMetadata(ctx, jobID, adminJobI18n{
						MessageCode: "jobs.recorderConfigured", StatusCode: "failed",
					})
				}
				_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, "recompute failed")
			}
			return
		}
		slog.Info("reprocess: activity updated", "id", id)
		if jobErr == nil {
			_ = h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)
			_ = h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
		}
	}()

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status": "running",
		"job_id": jobID,
	})
}

// RecomputeAllActivities starts a recompute of the caller's activities as a
// run of the scheduled job activities.recompute (RecomputeTaskDefinition).
// The optional body is a database.ReprocessFilter; it becomes the run's
// params. The run starts with the next claim pass of a task worker, so the
// answer carries the schedule that holds it: 202 {"status":"requested",
// "schedule_id"}. While a recompute of the caller waits or runs, nothing is
// started: 200 {"status":"already_running", "schedule_id"?, "job_id"?}.
//
// POST /api/v1/activities/recompute-all
func (h *Handler) RecomputeAllActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, recomputeMaxBodyBytes+1))
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid filter: cannot read body", r.URL.Path)
			return
		}
		if len(body) > recomputeMaxBodyBytes {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid filter: body too large", r.URL.Path)
			return
		}
	}
	filter, err := parseRecomputeParams(body)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	// Named scopes are checked again when the run starts; refusing here
	// gives the caller the reason right away. A filter without scopes
	// recomputes every scope the server can serve then.
	if scope, _ := parseRecomputeScopeValues(filter.Scope); len(scope) > 0 {
		if key, reason := h.recomputeScopeUnavailableReason(r.Context(), scope); key != "" {
			writeFeatureUnavailable(w, r, key, reason)
			return
		}
	}
	params, err := json.Marshal(filter)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to encode filter", r.URL.Path)
		return
	}

	res, err := tasks.StartUserRun(r.Context(), userID, RecomputeTaskKey, params)
	if err != nil {
		writeRecomputeStartError(w, r, userID, err)
		return
	}
	status := http.StatusAccepted
	if res.Status == tasks.StatusAlreadyRunning {
		status = http.StatusOK
	}
	slog.Info("reprocess-all: start requested", "user_id", userID, "status", res.Status, "schedule_id", res.ScheduleID, "job_id", res.JobID)
	httputil.WriteJSON(w, status, res)
}

func writeRecomputeStartError(w http.ResponseWriter, r *http.Request, userID string, err error) {
	if errors.Is(err, tasks.ErrNoEngine) {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, "engine_unavailable", "background jobs are not available", nil)
		return
	}
	if te, ok := tasks.AsError(err); ok {
		httputil.WriteMachineError(w, te.HTTPStatus(), te.Code, te.Message, te.Details)
		return
	}
	slog.Error("reprocess-all: start failed", "user_id", userID, "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to start recompute", r.URL.Path)
}

// recomputeStatusResponse is the answer of RecomputeStatus for a run.
type recomputeStatusResponse struct {
	Status      string     `json:"status"` // running | completed | failed | skipped
	JobID       string     `json:"job_id"`
	ScheduleID  *string    `json:"schedule_id"`
	Processed   int64      `json:"processed"`
	Errors      int64      `json:"errors"`
	Total       int64      `json:"total"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	MessageCode *string    `json:"message_code,omitempty"`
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
// false for a schedule that is not the caller's). It waits when it is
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
		SELECT enabled AND NOT retired
		       AND ($4 OR (next_run_at IS NOT NULL AND (interactive OR COALESCE(next_trigger = ANY($5::text[]), false)))),
		       next_run_at, next_trigger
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
	var params map[string]any
	if len(rawParams) > 0 && json.Unmarshal(rawParams, &params) == nil {
		p, okP := params["processed"].(float64)
		f, okF := params["failed"].(float64)
		if okP && okF {
			out.Processed, out.Errors = int64(p), int64(f)
		}
	}
	return &out, nil
}

// runBulkRecompute recomputes the activities of userID that filter selects,
// with scope (nil = all), on RECOMPUTE_WORKERS workers. It reports the total
// and the progress (processed + failed) to r and keeps the message
// workshopOperations.reprocess.run.done {processed, failed, total} current,
// so that the status of a running recompute can be read on every instance.
// Segment ranks are updated once per affected segment after the workers
// finished, and one analytics invalidation is published.
//
// err is the cause of a cancelled ctx (the run stops dispatching and waits
// for the activities in work), an error listing the activities, or, when
// more than 10 % of the activities failed, a tasks.PermanentError with the
// first failures (message …run.tooManyFailures). Without activities nothing
// is reported but the total 0.
func (h *Handler) runBulkRecompute(ctx context.Context, userID string, filter database.ReprocessFilter, scope map[string]bool, r tasks.Reporter) (processed, failed int, err error) {
	ids, err := h.DB.ListActivityIDsFiltered(ctx, userID, &filter)
	if err != nil {
		return 0, 0, fmt.Errorf("list activities: %w", err)
	}
	if len(scope) == 1 && scope["devices"] && len(ids) != 0 {
		ids, err = h.DB.RecorderActivityIDs(ctx, userID, ids)
		if err != nil {
			return 0, 0, fmt.Errorf("list recording activities: %w", err)
		}
	}
	total := len(ids)
	r.SetTotal(int64(total))
	if total == 0 {
		return 0, 0, nil
	}

	workers := recomputeWorkerCount()
	started := time.Now()
	const (
		maxErrTexts  = 5
		messageEvery = 2 * time.Second
	)
	var (
		mu          sync.Mutex // guards the counts, errTexts and lastMessage
		reportMu    sync.Mutex // one progress write at a time, outside mu
		errTexts    []string
		lastMessage time.Time
	)
	counts := func() map[string]any {
		return map[string]any{"processed": processed, "failed": failed, "total": total}
	}

	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var coll segCollector
dispatch:
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-sem }()
			rerr := h.reprocessActivity(ctx, id, userID, scope, 0, true, &coll)
			if rerr != nil {
				slog.Error("reprocess-all: activity failed", "id", id, "error", rerr)
			}
			mu.Lock()
			if rerr != nil {
				failed++
				if len(errTexts) < maxErrTexts {
					errTexts = append(errTexts, fmt.Sprintf("%s: %v", id, rerr))
				}
			} else {
				processed++
			}
			mu.Unlock()
			// The reporter writes to the database: write outside mu, so the
			// other workers do not wait for it. A worker that finds a write
			// in progress leaves the report to the next one; the counts are
			// read under reportMu, so the writes never go back.
			if !reportMu.TryLock() {
				return
			}
			defer reportMu.Unlock()
			mu.Lock()
			done := int64(processed + failed)
			var msg map[string]any
			if now := time.Now(); now.Sub(lastMessage) >= messageEvery {
				lastMessage = now
				msg = counts()
			}
			mu.Unlock()
			r.SetProgress(done)
			if msg != nil {
				r.SetMessage(recomputeMsgDone, msg)
			}
		})
	}
	wg.Wait()
	r.SetProgress(int64(processed + failed))

	// One analytics invalidation for the whole run (per activity it was
	// suppressed with skipAnalyticsEvent).
	if h.AnalyticsInvalidator != nil {
		if perr := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); perr != nil {
			slog.Warn("analytics invalidate failed", "user_id", userID, "error", perr)
		}
	}
	if ctx.Err() != nil {
		slog.Info("reprocess-all: stopped", "user_id", userID, "total", total, "processed", processed,
			"failed", failed, "cause", context.Cause(ctx))
		return processed, failed, context.Cause(ctx)
	}

	// Deferred segment ranking: rank each affected segment exactly once,
	// regardless of how many activities matched it.
	coll.forEach(func(segID string) {
		if rerr := h.DB.UpdateSegmentEffortRanks(ctx, segID); rerr != nil {
			slog.Warn("reprocess-all: deferred segment ranking failed", "segment_id", segID, "error", rerr)
		}
		if _, err := h.DB.RebuildTargetObservationsFromSegmentEfforts(ctx, segID, 1000); err != nil {
			slog.Warn("reprocess-all: rebuild target observations failed", "segment_id", segID, "error", err)
		}
	})

	slog.Info("reprocess-all: finished", "user_id", userID, "total", total, "processed", processed,
		"failed", failed, "workers", workers, "duration", time.Since(started).Round(time.Second))

	if tooManyRecomputeFailures(failed, total) {
		r.SetMessage(recomputeMsgTooManyFailures, counts())
		summary := fmt.Sprintf("%d of %d activities failed: %s", failed, total, strings.Join(errTexts, "; "))
		if rest := failed - len(errTexts); rest > 0 {
			summary += fmt.Sprintf(" … and %d more", rest)
		}
		return processed, failed, tasks.PermanentError(errors.New(summary))
	}
	r.SetMessage(recomputeMsgDone, counts())
	return processed, failed, nil
}

// errReprocessParse marks the failure to parse the stored original.
var errReprocessParse = errors.New("original file could not be parsed")

var errReprocessPending = errors.New("activity import is still pending")
var errReprocessChanged = errors.New("original changed during recompute")

// errNoOriginalFile reports that an activity has no stored original file.
var errNoOriginalFile = errors.New("no original file stored")

// errMultisportParentOriginal reports that an activity is a multisport
// parent. Its stored original holds every session; re-parsing it as one
// activity would overwrite the parent with whole-file data, so it is only
// reprocessed through its children.
var errMultisportParentOriginal = errors.New("multisport parent original is not re-parsed as one activity")

// loadOriginalActivityFile returns the reprocess info of an activity and the
// bytes of its original file, read from ShadowFS under the activity owner's
// user ID. errNoOriginalFile is wrapped when the activity has no file_id,
// errMultisportParentOriginal when it is a multisport parent.
func (h *Handler) loadOriginalActivityFile(ctx context.Context, activityID string) (*database.ReprocessInfo, []byte, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return nil, nil, fmt.Errorf("load reprocess info: %w", err)
	}
	if info != nil && info.ImportPending {
		return nil, nil, errReprocessPending
	}
	if info == nil || info.FileID == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, activityID)
	}
	if info.SportType == "multisport" {
		return nil, nil, fmt.Errorf("%w (activity %s)", errMultisportParentOriginal, activityID)
	}
	if h.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available; cannot reprocess activity %s", activityID)
	}
	rc, err := h.ShadowFS.Get(ctx, info.UserID, info.FileID)
	if err != nil {
		return nil, nil, fmt.Errorf("ShadowFS.Get failed for activity %s (file_id=%s): %w", activityID, info.FileID, err)
	}
	fileBytes, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("read ShadowFS entry %s: %w", info.FileID, err)
	}
	// The stored label can disagree with the stored bytes (older imports
	// relabeled activities without replacing their original). Parse what the
	// file actually is.
	if resolved, corrected := importutil.ResolveStoredFileFormat(info.FileFormat, fileBytes); corrected {
		slog.Warn("reprocess: stored file format label does not match file content",
			"activity_id", activityID, "label", info.FileFormat, "content", resolved)
		info.FileFormat = resolved
	}
	return info, fileBytes, nil
}

// loadMultisportLeg reads the parent original without ever exposing it as
// the child's file. A missing or changed session identity is a hard failure
// before any stored streams, metrics or laps are replaced.
func (h *Handler) loadMultisportLeg(ctx context.Context, userID, childID string) (*database.ReprocessInfo, *model.ActivityData, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, childID)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve multisport original: %w", err)
	}
	if info == nil || info.UserID != userID || info.FileID != "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, childID)
	}
	if info.ImportPending {
		return nil, nil, errReprocessPending
	}
	if info.ParentFileID == "" || info.ParentFileHash == "" || info.FileHash == "" {
		return nil, nil, fmt.Errorf("%w for activity %s", errNoOriginalFile, childID)
	}
	if h.ShadowFS == nil {
		return nil, nil, fmt.Errorf("no storage available for multisport original")
	}
	rc, err := h.ShadowFS.Get(ctx, userID, info.ParentFileID)
	if err != nil {
		return nil, nil, fmt.Errorf("open multisport original: %w", err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("read multisport original: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != info.ParentFileHash {
		return nil, nil, fmt.Errorf("%w: multisport original hash mismatch", errReprocessParse)
	}
	legs, err := fitimport.ParseMultiSessionFIT(raw, info.ParentFilename)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: parse multisport original: %w", errReprocessParse, err)
	}
	if len(legs) >= 2 {
		for i, leg := range legs {
			if importer.MultisportSessionHash(info.ParentFileHash, i) == info.FileHash {
				info.FileFormat = "fit"
				leg.FileHash = info.FileHash
				return info, leg, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("%w: no matching multisport session", errReprocessParse)
}

// reprocessActivity is the shared core logic: download -> parse -> selectively replace data.
// scope controls which categories to reprocess (nil = all):
//
//   - "streams":      streams + track. Needs file re-parse. Triggers RunStage1
//     (track geometry feeds start_city / is_commute).
//   - "devices":      recording device from the original, without rewriting sensors or tags.
//   - "sensors":      sensor records and developer apps. Needs file re-parse.
//     Triggers RunStage1 because re-parse rewrites activity metadata.
//   - "details":      laps, splits, split summaries, lengths, climb pro events. Needs
//     file re-parse. Triggers RunStage1 for the same reason.
//   - "metrics":      all computed metrics (times, distances, HR, power, etc.). Needs
//     file re-parse. Triggers RunStage1.
//   - "sport_type":   sport_type + sub_type (only if not manually set). Triggers
//     RunStage1 because sport labels depend on sport type.
//   - "tags":         re-evaluate autotag rules and update tags. Triggers RunStage1
//     (Stage 1 writes base tags like "Commute", "Indoor").
//   - "geo":          Legacy aggregate for geo enrichment (summits, settlements,
//     forests, water, borders, surfaces, lifts) plus stops for backwards compat.
//   - "segments":     segment efforts + lap detection. Works purely on streams +
//     activity metadata that already exists — does NOT trigger
//     RunStage1 (no dependency on start_city / tags).
//   - "best_efforts": recompute best effort records for this activity. Works on the
//     stream only. Does NOT trigger RunStage1.
//   - "running_form": compute duty factor, vertical ratio, GCT asymmetry + fatigue
//     indices for canonical running subtypes with running-dynamics streams.
//     Works on the stream only.
//     Does NOT trigger RunStage1.
//   - "speed_smooth": opt-in median filter on speed_ms. Never part of "all". Does
//     NOT trigger RunStage1 (stream-only; see comment in block 8.).
//   - "auto_title":   recompute title_auto from persisted enrichment state. Selected
//     alone, it does not re-parse the original activity file.
//
// skipAnalyticsEvent suppresses PublishAnalyticsInvalidate when true (used in bulk recompute
// to avoid flooding — the caller publishes a single invalidation after all workers complete).
//
// segColl, when non-nil, causes segment ranking to be deferred: affected segment
// IDs are collected into segColl instead of ranked immediately. The caller is
// responsible for ranking them after all workers complete.
func (h *Handler) reprocessActivity(ctx context.Context, activityID, userID string, scope map[string]bool, smoothWindow int, skipAnalyticsEvent bool, segColl *segCollector) error {
	scopeFlags := buildRecomputeScopeFlags(scope)
	if key, reason := h.recomputeScopeUnavailableReason(ctx, scope); key != "" {
		return fmt.Errorf("feature %s unavailable: %s", key, reason)
	}
	allScope := scopeFlags.allScope // nil/empty = reprocess everything
	doStreams := scopeFlags.doStreams
	doSensors := scopeFlags.doSensors
	doMetrics := scopeFlags.doMetrics
	doSportType := scopeFlags.doSportType
	doTags := scopeFlags.doTags
	doDetails := scopeFlags.doDetails
	doSegments := scopeFlags.doSegments
	doBestEfforts := scopeFlags.doBestEfforts
	doRunningForm := scopeFlags.doRunningForm
	doSpeedSmooth := scopeFlags.doSpeedSmooth

	doSummits := scopeFlags.doSummits
	doSettlements := scopeFlags.doSettlements
	doForests := scopeFlags.doForests
	doWater := scopeFlags.doWater
	doBorders := scopeFlags.doBorders
	doSurfaces := scopeFlags.doSurfaces
	doLifts := scopeFlags.doLifts
	doGeo := scopeFlags.doGeo

	doStops := scopeFlags.doStops
	doAscents := scopeFlags.doAscents
	doIntervals := scopeFlags.doIntervals
	doStreamEnrichment := scopeFlags.doStreamEnrichment

	if scopeFlags.autoTitleOnly() {
		info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
		if err != nil {
			return err
		}
		if info == nil || info.UserID != userID {
			return pgx.ErrNoRows
		}
		if info.ImportPending {
			return errReprocessPending
		}
		if err := enrichment.RunAutoTitle(ctx, h.DB, userID, activityID); err != nil {
			return fmt.Errorf("auto title recompute: %w", err)
		}
		h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
		return nil
	}

	// 1.+2. Load reprocess info (format, manual sport flag, file_id) and the
	// original file via ShadowFS.
	var data *model.ActivityData
	info, fileBytes, err := h.loadOriginalActivityFile(ctx, activityID)
	devicesOnly := len(scope) == 1 && scope["devices"]
	if errors.Is(err, errNoOriginalFile) {
		info, data, err = h.loadMultisportLeg(ctx, userID, activityID)
	}
	if err != nil {
		return err
	}

	// 3. Re-parse a standalone original. The shared FIT has already
	// been resolved to one leg.
	var mf *sidecar.ManualActivityFile
	switch info.FileFormat {
	case "fit", "gpx", "tcx":
		if data == nil {
			data, err = parseOriginalStreams(info, fileBytes)
		}
	case "manual", "strava_csv":
		var parseErr error
		mf, parseErr = sidecar.ParseManualActivityFile(fileBytes)
		if parseErr != nil {
			return fmt.Errorf("%w: parse %s JSON: %w", errReprocessParse, info.FileFormat, parseErr)
		}
		strava.RecoverSidecarTotalsFromSourceFields(mf)
		data = activityDataFromManualSidecar(mf)
	default:
		return fmt.Errorf("unknown format %q for activity %s", info.FileFormat, activityID)
	}
	if err != nil {
		return fmt.Errorf("%w: parse %s: %w", errReprocessParse, info.FileFormat, err)
	}

	// The importer may finish a replacement while the file is downloaded or
	// parsed. Recheck both identities under the child writer lock before any
	// rewrite, including the sidecar and metadata shared by selective scopes.
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if lockErr != nil {
		return fmt.Errorf("acquire postprocess lock: %w", lockErr)
	}
	defer unlockPostProcess()
	current, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return fmt.Errorf("recheck original: %w", err)
	}
	if current == nil || current.UserID != userID || current.ReprocessOriginal != info.ReprocessOriginal {
		return errReprocessChanged
	}
	if current.ImportPending {
		return errReprocessPending
	}

	// A tags-only run consumes the stored snapshot. Re-parsing is still
	// required for the identity checks above, but must not refresh weather,
	// light, sessions, or any other unselected inputs.
	doStage1 := doStreams || doMetrics || doSportType || doSensors || doDetails || doGeo
	doGeoData := doSummits || doSettlements || doForests || doWater || doBorders || doSurfaces
	doTotals := doMetrics || doSportType || ((doStreams || doSensors || doDetails) && mf == nil) || doSpeedSmooth
	var pending []string
	if doStage1 {
		pending = append(pending, "stage1", "light")
	}
	if doTotals {
		pending = append(pending, "totals")
	}
	if doSensors && mf == nil {
		pending = append(pending, "sensors")
	}
	if doStops {
		pending = append(pending, "stops")
	}
	if doAscents {
		pending = append(pending, "ascents")
	}
	if doIntervals {
		pending = append(pending, "intervals")
	}
	if doSummits {
		pending = append(pending, "summits")
	}
	if doBorders {
		pending = append(pending, "borders")
	}
	if doSurfaces {
		pending = append(pending, "surfaces")
	}
	if doLifts {
		pending = append(pending, "lift")
	}
	if doGeoData {
		pending = append(pending, "geo")
	}
	if doSegments {
		pending = append(pending, "segments", "laps")
	}
	if allScope {
		pending = append(pending, "load", "weather")
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, pending...); err != nil {
		return err
	}
	ready := func(sources ...string) error {
		return h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, false, sources...)
	}

	// Do this before rewriting any other category. An explicit device-only
	// run reports a protected association for review. A broader run keeps it
	// in place and can still refresh the other data.
	if d := data.RecordingDevice; scopeFlags.doDevices && d != nil && mf == nil {
		// An unidentified exporter provides no evidence for a new assignment.
		if !model.IsExportedRecorder(d.Type, d.ManufacturerID, d.ProductID) || data.SourceDevice != "" {
			if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "recorder"); err != nil {
				return err
			}
			d.UserID, d.SeenAt = userID, data.StartedAt
			if err := h.DB.ReprocessRecordingDevice(ctx, activityID, *d, skipAnalyticsEvent); err != nil {
				if devicesOnly || !errors.Is(err, database.ErrRecorderConfigured) {
					return fmt.Errorf("reprocess recording device: %w", err)
				}
				slog.Warn("reprocess: kept configured recording device", "activity_id", activityID)
			} else if err := ready("recorder"); err != nil {
				return err
			}
		}
	}
	if devicesOnly {
		return nil
	}

	// A sidecar carries no streams, sensors or laps, so replacing the stored
	// child rows from it would only delete them.
	fromSidecar := mf != nil
	if fromSidecar {
		doStreams, doSensors, doDetails = false, false, false
		if doStage1 {
			existing, getErr := h.DB.GetActivity(ctx, activityID)
			if getErr != nil {
				return getErr
			}
			if existing == nil || existing.UserID != userID {
				return pgx.ErrNoRows
			}
			enrichFields := manualSidecarEnrichmentFields(mf, existing)
			if len(enrichFields) > 0 {
				if eErr := h.DB.UpdateEnrichmentFields(ctx, activityID, enrichFields); eErr != nil {
					slog.Error("reprocess: update title/description failed", "id", activityID, "error", eErr)
				}
			}
		}

	}
	// Sport columns are rewritten from the file only when the sport_type scope
	// is requested and the user has not set the sport by hand.
	skipSport := info.SportTypeIsManual || !doSportType

	// 3b. Reconcile the parsed sport with the stored one (a file without a
	// sport keeps the stored sport) and derive moving time with the tuple
	// the activity carries after this reprocess.
	activitySport, activitySubType := prepareReprocessSport(data, info, !skipSport, doMetrics || doSportType)

	// 3c. Keep the window the user trimmed or split the activity to: the
	// parse covers the whole original file, while the metric columns, the
	// heatmap start time, Stage 1 and the .meta companion must see the edited
	// activity (heatmap lines and track stay whole, like the stored streams).
	// A sidecar carries no streams to window; its values are the entered
	// totals.
	if !fromSidecar {
		if err := h.keepStoredEditWindow(ctx, activityID, info.UserID, data, activitySport, activitySubType); err != nil {
			return fmt.Errorf("keep edit window: %w", err)
		}
	}

	// 4. Replace streams and track together: one transaction under the
	// activity's stream lock, so a failure keeps both as stored. While the
	// elevation decision is dem, the elevation model is re-applied to the
	// re-parsed altitude before it is stored, and the totals are
	// re-evaluated in the same transaction: when the model does not cover
	// every GPS point or corrects none, the recorded altitude is stored and
	// the decision falls back to the file value (dem_unavailable).
	if doStreams {
		var demTotals database.TotalsChange
		err := h.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
			demStream, _, err := h.DB.ReapplyDEMToParsedStreamsTx(ctx, tx, activityID, data.Streams)
			if err != nil {
				return err
			}
			if err := h.replaceStreamsAndTrackTx(ctx, tx, activityID, userID, data); err != nil {
				return err
			}
			if demStream != database.DEMStreamUnchanged {
				ch, err := h.DB.ApplyActivityTotalsTx(ctx, tx, activityID, database.TotalsOptions{
					DEMStream:         demStream,
					AltitudeRewritten: true,
				})
				if err != nil {
					return fmt.Errorf("apply totals after DEM: %w", err)
				}
				demTotals = ch
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := h.DB.AfterTotalsChange(ctx, demTotals); err != nil {
			return fmt.Errorf("after totals change: %w", err)
		}
		if len(data.RRIntervals) > 0 {
			if err := h.DB.InsertRRIntervals(ctx, activityID, data.RRIntervals); err != nil {
				slog.Error("reprocess: insert rr intervals failed", "id", activityID, "error", err)
			}
		}

	}
	// 5. Delete + re-insert sensors.
	if doSensors {
		if err := h.DB.DeleteSensors(ctx, activityID); err != nil {
			return fmt.Errorf("delete sensors: %w", err)
		}
		if err := h.DB.InsertSensors(ctx, activityID, data.Sensors); err != nil {
			return fmt.Errorf("insert sensors: %w", err)
		}

		sensorsOK := true
		// Register Sensor Device FKs.
		for _, sensor := range data.Sensors {
			if sensor.DeviceUpsert == nil {
				sensorsOK = false
			} else {
				sensor.DeviceUpsert.UserID = userID
				sensor.DeviceUpsert.SeenAt = data.StartedAt
				deviceID, err := h.DB.UpsertHWDevice(ctx, *sensor.DeviceUpsert)
				if err != nil {
					sensorsOK = false
					slog.Error("recompute: upsert sensor device failed", "error", err)
					continue
				}
				if deviceID == "" {
					sensorsOK = false
				} else {
					if err := h.DB.SetSensorDeviceID(ctx, activityID, sensor, deviceID); err != nil {
						sensorsOK = false
						slog.Error("recompute: set sensor device id failed", "error", err)
					}
				}
			}
		}

		// Delete + re-insert developer apps.
		if err := h.DB.DeleteDeveloperApps(ctx, activityID); err != nil {
			return fmt.Errorf("delete developer apps: %w", err)
		}
		if err := h.DB.InsertDeveloperApps(ctx, activityID, data.DeveloperApps); err != nil {
			return fmt.Errorf("insert developer apps: %w", err)
		}

		// Register Developer App Device FKs.
		for _, app := range data.DeveloperApps {
			deviceID, err := h.DB.UpsertHWDevice(ctx, model.DeviceUpsert{
				UserID:      userID,
				Type:        "sensor",
				ProductName: app.AppName,
				SeenAt:      data.StartedAt,
			})
			if err != nil {
				sensorsOK = false
				slog.Error("recompute: upsert developer app device failed", "error", err)
				continue
			}
			if deviceID == "" {
				sensorsOK = false
			} else {
				if err := h.DB.SetDeveloperAppDeviceID(ctx, activityID, app.ApplicationID, deviceID); err != nil {
					sensorsOK = false
				}
			}
		}
		if sensorsOK {
			if err := ready("sensors"); err != nil {
				return err
			}
		}
	}
	// 5b. Delete + re-insert activity details (laps, splits, lengths, climb pro, events, sets, jumps, hr data, segment laps, time-in-zone).
	if doDetails {
		// Batch all 10 deletes in one round-trip (laps are deleted inside InsertLaps).
		detailBatch := &pgx.Batch{}
		detailBatch.Queue("DELETE FROM activity_splits WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_split_summaries WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_lengths WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_climb_pro_events WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_events WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_sets WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_jumps WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_hr_data WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_segment_laps WHERE activity_id = $1", activityID)
		detailBatch.Queue("DELETE FROM activity_time_in_zone WHERE activity_id = $1", activityID)
		br := h.DB.Pool.SendBatch(ctx, detailBatch)
		for range 10 {
			if _, err := br.Exec(); err != nil {
				br.Close()
				return fmt.Errorf("batch delete details: %w", err)
			}
		}
		br.Close()

		// Parallel inserts via errgroup.
		g, gCtx := errgroup.WithContext(ctx)
		g.Go(func() error { return h.DB.InsertLaps(gCtx, activityID, data.Laps) })
		g.Go(func() error { return h.DB.InsertSplits(gCtx, activityID, data.Splits) })
		g.Go(func() error { return h.DB.InsertSplitSummaries(gCtx, activityID, data.SplitSummaries) })
		g.Go(func() error { return h.DB.InsertLengths(gCtx, activityID, data.Lengths) })
		g.Go(func() error { return h.DB.InsertClimbProEvents(gCtx, activityID, data.ClimbProEvents) })
		g.Go(func() error { return h.DB.InsertActivityEvents(gCtx, activityID, data.Events) })
		g.Go(func() error { return h.DB.InsertActivitySets(gCtx, activityID, data.Sets) })
		g.Go(func() error { return h.DB.InsertActivityJumps(gCtx, activityID, data.Jumps) })
		g.Go(func() error { return h.DB.InsertActivityHrData(gCtx, activityID, data.HrData) })
		g.Go(func() error { return h.DB.InsertActivitySegmentLaps(gCtx, activityID, data.SegmentLaps) })
		if err := g.Wait(); err != nil {
			return fmt.Errorf("insert details: %w", err)
		}

		// Session-level time-in-zone (after inserts since activity_time_in_zone was deleted above)
		if len(data.TimeInZoneData) > 0 {
			if err := h.DB.SaveTimeInZones(ctx, activityID, nil, nil, data.TimeInZoneData); err != nil {
				slog.Warn("reprocess: save time-in-zone failed", "id", activityID, "error", err)
			}
		}
		for lapID, zones := range data.LapTimeInZones {
			id := lapID
			if err := h.DB.SaveTimeInZones(ctx, activityID, &id, nil, zones); err != nil {
				slog.Warn("reprocess: save lap time-in-zone", "err", err, "lap_id", id)
			}
		}
		for slID, zones := range data.SegmentLapTimeInZones {
			id := slID
			if err := h.DB.SaveTimeInZones(ctx, activityID, nil, &id, zones); err != nil {
				slog.Warn("reprocess: save segment-lap time-in-zone", "err", err, "segment_lap_id", id)
			}
		}

		// Developer field definitions (idempotent upsert)
		if len(data.DeveloperFieldDefs) > 0 {
			if err := h.DB.UpsertDeveloperFieldDefs(ctx, data.DeveloperFieldDefs); err != nil {
				slog.Warn("reprocess: upsert developer field defs failed", "id", activityID, "error", err)
			}
		}

		// Workout + link to activity
		if data.Workout != nil {
			workoutID, err := h.DB.UpsertWorkout(ctx, userID, *data.Workout, data.WorkoutSteps)
			if err != nil {
				slog.Warn("reprocess: upsert workout failed", "id", activityID, "error", err)
			} else if workoutID != "" {
				if err := h.DB.SetActivityWorkoutID(ctx, activityID, workoutID); err != nil {
					slog.Warn("reprocess: set activity workout id failed", "id", activityID, "error", err)
				}
			}
		}
	}

	// 6. Update metrics in one of two explicit modes:
	//   - parser-metrics-only when sport_type is user-managed (manual override) or
	//     the caller did not request the sport_type scope. This path skips the
	//     sport columns and the four system modifier flags entirely so the
	//     BEFORE UPDATE trigger has zero Direction-B/C/D work to do.
	//   - sport-and-modifier refresh otherwise. The DB method routes this through
	//     WithSystemModifierTagSyncSuspended so the per-row trigger does not rewrite
	//     denormalized tag state for the row; resync repairs once at commit.
	if doMetrics || doSportType {
		var metricsErr error
		if fromSidecar {
			metricsErr = h.DB.UpdateSidecarActivityMetrics(ctx, activityID, data, database.SidecarMetricsOptions{
				IncludeSportAndModifiers: !skipSport,
				ManualEntry:              info.FileFormat == "manual",
			})
		} else if skipSport {
			metricsErr = h.DB.UpdateActivityParserMetrics(ctx, activityID, data)
		} else {
			metricsErr = h.DB.UpdateActivityMetricsWithSportAndModifiers(ctx, activityID, data)
		}
		if metricsErr != nil {
			return fmt.Errorf("update metrics: %w", metricsErr)
		}
	} else if doStreams || doDetails || doSensors {
		// The check reads the stream, the timer events and the sensors;
		// re-evaluate the stored file values on the rewritten inputs.
		if _, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{}); err != nil {
			return fmt.Errorf("apply totals: %w", err)
		}
	}

	// Stage 1, the surface gate and the .meta companion see the activity's
	// final sport, not the parsed reference tuple.
	finalData := reprocessFinalActivityData(data, info, !skipSport, activitySport, activitySubType)

	reload := func() (*model.Activity, error) {
		a, err := h.DB.GetActivity(ctx, activityID)
		if err != nil {
			return nil, err
		}
		if a == nil || a.UserID != userID {
			return nil, pgx.ErrNoRows
		}
		return a, nil
	}
	if fromSidecar {
		activity, err := reload()
		if err != nil {
			return err
		}
		keepStoredTotalsAbsentFromSidecar(finalData, activity)
	}
	// 7d. Geo data cleanup (summits, settlements, forests, water, lifts, track analysis, borders).
	// Deletes are per-submodule so only selected data is cleared.
	if doGeo {
		geoBatch := &pgx.Batch{}
		n := 0 // track queued statements for the result loop
		if doSummits {
			geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category IN ('summit', 'pass')", activityID)
			n++
		}
		if doForests {
			geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'forest'", activityID)
			n++
		}
		if doWater {
			geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category IN ('still_water', 'flowing_water')", activityID)
			n++
		}
		if doBorders {
			geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'border'", activityID)
			n++
		}
		if doSettlements {
			geoBatch.Queue("DELETE FROM activity_geo_tags WHERE activity_id = $1 AND category = 'settlement'", activityID)
			n++
		}
		if doLifts {
			// Phase 4d: preserve rejected rows across re-enrichment (user-authored audit traces).
			// Defence-in-depth: EXISTS guard ties the delete to the owning user.
			geoBatch.Queue(`DELETE FROM activity_lift_candidates
				WHERE activity_id = $1 AND NOT rejected_by_user
				AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $2)`,
				activityID, userID)
			n++
			// Null out the segment_effort_id pointer on rejected rows before deleting
			// the referenced segment_efforts rows, so no dangling UUID reference is left
			// on user-authored audit traces.
			geoBatch.Queue(`UPDATE activity_lift_candidates
				SET segment_effort_id = NULL
				WHERE activity_id = $1 AND rejected_by_user = true
				AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $2)`,
				activityID, userID)
			n++
			// Retire active lift segment_efforts so ghost lift counts cannot
			// accumulate across reprocess runs while historical effort rows remain
			// auditable.
			geoBatch.Queue(`UPDATE segment_efforts
				SET superseded_at = NOW(),
				    superseded_reason = 'admin_correction',
				    superseded_by_effort_id = NULL
				WHERE activity_id = $1
				AND superseded_at IS NULL
				AND segment_id IN (SELECT id FROM segments WHERE segment_type = 'lift')
				AND EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $2)`,
				activityID, userID)
			n++
		}
		// Surfaces: the worker (enrichTrackAnalysisSQL / _graph) handles its own
		// DELETE+INSERT atomically inside its own Tx — no outer DELETE needed.
		// A pre-worker outer DELETE created a data-loss window: a worker crash
		// between this DELETE and its own commit would leave the activity with
		// zero enrichment rows. doSurfaces is intentionally NOT queued here.
		if n > 0 {
			if err := h.DB.Pool.SendBatch(ctx, geoBatch).Close(); err != nil {
				return fmt.Errorf("clear selected geo data: %w", err)
			}
		}
	}
	// Apply speed smoothing before calculations and rule evaluation. — opt-in only (not part of "all").
	// Loads existing streams, applies a median filter to speed_ms, and writes
	// the smoothed values back. Does not re-parse the original file.
	if doSpeedSmooth {
		w := smoothWindow
		if w <= 0 {
			w = activityutil.DefaultSpeedSmoothingWindow
		}
		streamPts, sErr := h.DB.GetStreamPoints(ctx, activityID)
		if sErr != nil {
			return sErr
		} else if len(streamPts) >= 3 {
			streamPts = activityutil.SmoothSpeed(streamPts, w)
			if err := h.DB.UpdateStreamSpeeds(ctx, activityID, streamPts); err != nil {
				return err
			} else {
				slog.Info("reprocess: speed smoothing applied", "activity_id", activityID, "window", smoothWindow)
				// The stored speed is a check input; the decisions must
				// match the rewritten stream.
				if _, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{ExistingOnly: true, Bulk: skipAnalyticsEvent}); err != nil {
					return err
				}
			}
		}
	}

	if doStage1 {
		if err := enrichment.RunImportStage1(ctx, h.DB, userID, activityID, finalData, h.Stage1Deps); err != nil {
			slog.Warn("reprocess scalar enrichment", "activity_id", activityID, "error", err)
		} else if err := ready("stage1", "light"); err != nil {
			return err
		}
	}
	if doTotals {
		if _, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{ExistingOnly: true, Bulk: skipAnalyticsEvent}); err != nil {
			return err
		}
		if err := ready("totals"); err != nil {
			return err
		}
	}
	var gr routing.GraphReader
	if h.GraphManager != nil {
		gr = h.GraphManager.Reader()
	}
	if doStreamEnrichment && data.HasGPS {
		stream := enrichment.StreamEnrichmentSettings{EnableStopDetection: doStops, EnableAscentDetection: doAscents, EnableIntervalDetection: doIntervals, EnableLiftDetection: doLifts}
		if allScope {
			settings, err := h.DB.GetEnrichmentSettings(ctx, userID)
			if err != nil {
				return err
			}
			stream = enrichment.StreamSettingsFromModel(settings)
		}
		stream.ForceDisableOSMSnap = h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != ""
		stream.FailOnModuleError = true
		stream.PublishRuleSources = true
		stream.Bulk = skipAnalyticsEvent
		if err := enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, stream); err != nil {
			slog.Warn("reprocess stream enrichment failed", "activity_id", activityID, "error", err)
		}
	}
	if doGeoData {
		if err := enrichment.RefreshImportLocations(ctx, h.DB, userID, activityID, finalData, h.Stage1Deps); err != nil {
			slog.Warn("reprocess location failed", "activity_id", activityID, "error", err)
		} else if err := ready("geo"); err != nil {
			return err
		}
	}
	if doGeoData && data.HasGPS && allScope {
		if err := enrichment.RunImportGeo(ctx, h.DB, userID, activityID, activitySport, finalData.IsVirtual, gr); err != nil {
			slog.Warn("reprocess geo enrichment failed", "activity_id", activityID, "error", err)
		}
	}
	if doGeoData && data.HasGPS && !allScope {
		// Build GeoEnrichmentSettings from selected submodule flags.
		// User-configured radius is preserved by loading enrichment settings.
		geoSettings := enrichment.GeoEnrichmentSettings{
			EnableSummitDetection:     doSummits,
			EnableSettlementDetection: doSettlements,
			EnableForestDetection:     doForests,
			EnableWaterDetection:      doWater,
			EnableBorderDetection:     doBorders,
			EnableSurfaceDetection:    doSurfaces,
			SummitDetectionRadiusM:    80.0, // default; overridden below if user settings exist
		}
		userSettings, err := h.DB.GetEnrichmentSettings(ctx, userID)
		if err != nil {
			return err
		}
		geoSettings.SummitDetectionRadiusM = userSettings.SummitDetectionRadiusM
		if !finalData.IsVirtual {
			geoSettings.RuleUserID = userID
		}
		if err := enrichment.RunGeoEnrichment(ctx, h.DB, activityID, geoSettings); err != nil {
			slog.Warn("reprocess: per-submodule geo enrichment failed (non-fatal)", "id", activityID, "error", err)
		}

		// Surfaces enrichment — only for GPS, non-virtual, non-water activities.
		// Gate logic is shared via enrichment.ShouldEnrichSurfacesData (enrichment/gates.go).
		if doSurfaces && enrichment.ShouldEnrichSurfacesData(finalData) {
			var surfStream []enrichment.EnrichmentStreamPoint
			if gr != nil {
				surfStream, err = enrichment.GetEnrichmentStream(ctx, h.DB, activityID)
				if err != nil {
					return err
				}
			}
			// Load user settings for track analysis config. The "surfaces" submodule
			// in the merged surfaces+scales toggle UX is a single user-visible
			// concept — we force BOTH gates to true regardless of stored preference.
			// A legacy stored state of (surface=true, scales=false) would otherwise
			// produce a partial recompute that omits sac/mtb/vf scales even though
			// the user has no UI to set scales independently anymore. Mirrors the
			// re_enrich.go path for the same reason.
			surfSettings := userSettings
			surfSettings.EnableSurfaceDetection = true
			surfSettings.EnableDifficultyScales = true
			if err := enrichment.EnrichTrackAnalysis(ctx, h.DB, activityID, surfSettings, gr, surfStream); err != nil {
				slog.Warn("reprocess: surfaces enrichment failed (non-fatal)", "id", activityID, "error", err)
			} else if err := ready("surfaces"); err != nil {
				return err
			}
		}

	}

	// Lift detection above rewrote the lift segments the check reads;
	// RunStreamEnrichment re-evaluated the totals right after it, before the
	// automation rules below read them.

	if doStage1 || doGeo {
		if err := h.DB.RefreshActivityVisitedCountries(ctx, activityID); err != nil {
			slog.Warn("reprocess: refresh visited countries failed (non-fatal)", "id", activityID, "error", err)
		}
	}

	if scopeFlags.doAutoTitle {
		if err := enrichment.RunAutoTitle(ctx, h.DB, userID, activityID); err != nil {
			slog.Warn("reprocess: auto title failed", "activity_id", activityID, "error", err)
		} else {
			h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
		}
	}

	if allScope {
		if err := enrichment.RefreshImportWeather(ctx, h.DB, userID, activityID, finalData, h.Stage1Deps); err != nil {
			slog.Warn("reprocess weather failed", "activity_id", activityID, "error", err)
		} else if err := ready("weather"); err != nil {
			return err
		}
		if _, err := h.recomputeActivityTSS(ctx, userID, activityID); err != nil {
			slog.Warn("reprocess training load failed", "activity_id", activityID, "error", err)
		}
	}
	activity, err := reload()
	if err != nil {
		return err
	}
	if doSegments {
		matchCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		sportType, subType := segmentMatchSportTupleForReprocess(nil, activity)
		segmentErr := matchActivitySegments(matchCtx, h.DB, activityID, userID, sportType, subType, activity.GearID, activity.StartedAt, segColl)
		lapErr := DetectAndStoreLaps(matchCtx, h.DB, activityID, userID)
		cancel()
		if err := errors.Join(segmentErr, lapErr); err != nil {
			slog.Warn("reprocess matching failed", "activity_id", activityID, "error", err)
		}
	}
	var (
		beforeTags    *model.Activity
		changes       database.RuleChanges
		reconcileErrs []error
	)
	if doTags {
		beforeTags = activity
		tagsChanged, tagsErr := h.reprocessTags(ctx, activityID, userID, &changes)
		if tagsErr != nil {
			if !tagsChanged {
				return fmt.Errorf("recompute rules: %w", tagsErr)
			}
			reconcileErrs = append(reconcileErrs, fmt.Errorf("recompute rules: %w", tagsErr))
		}
		activity, err = reload()
		if err != nil {
			reconcileErrs = append(reconcileErrs, err)
			return errors.Join(reconcileErrs...)
		}
		if changes.Totals || activitysync.ValueCheckInputChanged(beforeTags, activity) {
			if _, reErr := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{}); reErr != nil {
				slog.Warn("reprocess tags: apply activity totals failed", "activity_id", activityID, "error", reErr)
				reconcileErrs = append(reconcileErrs, fmt.Errorf("apply activity totals: %w", reErr))
			}
			// Always reload after ApplyActivityTotals when a value-check input
			// changed so downstream steps never observe stale totals.
			if refreshed, rErr := reload(); rErr != nil {
				reconcileErrs = append(reconcileErrs, fmt.Errorf("reload activity after totals: %w", rErr))
			} else {
				activity = refreshed
			}
		}
	}
	activitySport, activitySubType = segmentMatchSportTupleForReprocess(nil, activity)
	finalData.SportType, finalData.SubType = activitySport, activitySubType
	finalData.IsIndoor, finalData.IsElectric, finalData.IsVirtual, finalData.IsCommute = activity.IsIndoor, activity.IsElectric, activity.IsVirtual, activity.IsCommute
	if activity.DistanceM != nil {
		finalData.DistanceM = *activity.DistanceM
	}
	if activity.ElevationGainM != nil {
		finalData.ElevationGainM = *activity.ElevationGainM
	}
	if doStreams || doTags || doSportType {
		if err := h.DB.RebuildActivityHeatmapAtomic(ctx, userID, activityID); err != nil {
			reconcileErrs = append(reconcileErrs, fmt.Errorf("rebuild activity heatmap: %w", err))
		}
	}
	if h.ShadowFS != nil && activity.FileID != nil && *activity.FileID != "" {
		if err := sidecar.WriteMetaCompanionErr(ctx, h.ShadowFS, h.DB, userID, activityID, *activity.FileID, finalData, activity); err != nil {
			slog.Warn("reprocess: write .meta sidecar failed", "activity_id", activityID, "file_id", *activity.FileID, "error", err)
			reconcileErrs = append(reconcileErrs, fmt.Errorf("write .meta sidecar: %w", err))
		}
	}
	// 8d+8e. Shared stream load for Best Efforts and Running Form.
	// Also recompute when rules in doTags altered grouping inputs or toggled running sport.
	ruleChangedGrouping := beforeTags != nil && activitysync.BestEffortInputChanged(beforeTags, activity)
	ruleChangedRunning := beforeTags != nil && activitysync.RunningFormInputChanged(beforeTags, activity)
	runBestEfforts := doBestEfforts || changes.BestEfforts || ruleChangedGrouping
	runRunningForm := doRunningForm || changes.RunningForm || ruleChangedRunning
	if (runBestEfforts && h.BestEfforts != nil) || runRunningForm {
		if err := h.recomputeBestEffortsAndRunningForm(ctx, userID, activityID, activitySport, runBestEfforts, runRunningForm); err != nil {
			reconcileErrs = append(reconcileErrs, err)
		}
	}

	if doStage1 || doMetrics || doSportType || doDetails || doStreams || doSensors || doTags || doGeo {
		if err := h.refreshActivityFilePath(ctx, userID, activityID, ""); err != nil {
			slog.Warn("reprocess: refresh activity file path failed", "activity_id", activityID, "error", err)
			reconcileErrs = append(reconcileErrs, fmt.Errorf("refresh activity file path: %w", err))
		}
	}
	if err := errors.Join(reconcileErrs...); err != nil {
		return err
	}

	// 9. Publish NATS event (triggers PMC recalculation).
	// A bulk recompute (skipAnalyticsEvent=true) suppresses every event:
	// PublishActivityUploaded triggers a full PMC recalculation, which would
	// overload the database for hundreds of activities in parallel. The caller
	// (runBulkRecompute) publishes one PublishAnalyticsInvalidate at the end.
	if h.ActivityUploadedPublisher != nil && !skipAnalyticsEvent {
		evt := event.ActivityUploadedEvent{
			ActivityID: activityID,
			UserID:     userID,
			SportType:  activitySport,
			HasGPS:     activity.HasGPS,
		}
		if err := h.ActivityUploadedPublisher.PublishActivityUploaded(evt); err != nil {
			slog.Error("reprocess: event publish failed", "id", activityID, "error", err)
		}
		if h.AnalyticsInvalidator != nil {
			if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
				slog.Warn("reprocess: analytics invalidate failed", "user_id", userID, "error", err)
			}
		}
	}

	return nil
}

// parseFITForReprocess keeps the totals of previously merged activities,
// including legacy same-sport files with several profiles. For a file
// spanning multiple sports, retain the existing single-session fallback.
func parseFITForReprocess(raw []byte, filename string) (*model.ActivityData, error) {
	if activities, err := fitimport.ParseMultiSessionFITForReprocess(raw, filename); err == nil && len(activities) == 1 {
		return activities[0], nil
	}
	return fitimport.ParseFIT(bytes.NewReader(raw), filename)
}

func segmentMatchSportTupleForReprocess(data *model.ActivityData, activity *model.Activity) (string, string) {
	if activity != nil && activity.SportType != "" {
		subType := ""
		if activity.SubType != nil {
			subType = *activity.SubType
		}
		return activity.SportType, subType
	}
	if data == nil {
		return "", ""
	}
	return data.SportType, data.SubType
}

// sportCarriesNoInformation reports whether a parsed sport type is the
// placeholder for a file without a usable activity type.
func sportCarriesNoInformation(sportType string) bool {
	switch sport.CanonicalSportTypeID(sportType) {
	case "", sport.GenericSportType, sport.UnknownSportType:
		return true
	}
	return false
}

// prepareReprocessSport reconciles the re-parsed sport with the stored sport
// state and returns the sport tuple the activity carries after the reprocess.
//
// A file without a usable activity type (an importer may have applied a
// platform sport after parsing, which the file does not record) carries no
// sport information. The re-parse then keeps the stored system sport instead
// of resetting it to unknown: the parsed reference tuple, or the stored tuple
// when the reference holds no sport and the sport was not set by hand. The
// stored electric, indoor, virtual and commute flags are kept along with it.
// data's tuple is written to parsed_sport_type/parsed_sub_type, and to
// sport_type/sub_type when rewritesSport is true. A file with a sport is used
// as parsed. A manually set sport is never used as the system reference.
//
// The kept tuple also goes to parsed_sport_type on purpose. That column is the
// reference a later sport edit is compared with (sport_type_is_manual = edited
// tuple != reference), and the system sport of an imported activity is the
// tuple after importer mapping (a platform sport included), not the raw file
// sport. Writing the file's empty sport there instead would flag a later user
// choice of the activity's own system sport as manual, which then blocks every
// following sport reprocess. When the kept tuple is the stored reference, the
// write is a no-op. When the reference held
// no sport (lost by an earlier reprocess), the stored non-manual sport is the
// only system sport left, whether the importer, a rule or a resolved conflict
// set it, so it becomes the reference again.
//
// When recomputeMovingTime is true, moving time is recomputed with the
// returned tuple (the parser used its own sport's threshold): from the
// streams for GPX, bounded by the device timer for FIT and TCX.
func prepareReprocessSport(data *model.ActivityData, info *database.ReprocessInfo, rewritesSport, recomputeMovingTime bool) (string, string) {
	if info != nil && sportCarriesNoInformation(data.SportType) {
		sportType, subType := info.ParsedSportType, info.ParsedSubType
		if sportCarriesNoInformation(sportType) && !info.SportTypeIsManual {
			sportType, subType = info.SportType, info.SubType
		}
		if !sportCarriesNoInformation(sportType) {
			data.SportType, data.SubType = sportType, subType
			data.IsElectric = data.IsElectric || info.IsElectric
			data.IsIndoor = data.IsIndoor || info.IsIndoor
			data.IsVirtual = data.IsVirtual || info.IsVirtual
			data.IsCommute = data.IsCommute || info.IsCommute
		}
	}

	sportType, subType := data.SportType, data.SubType
	if !rewritesSport && info != nil && info.SportType != "" {
		sportType, subType = info.SportType, info.SubType
	}

	if recomputeMovingTime {
		activityutil.RecomputeMovingTimeForSport(data, sportType, subType)
	}
	return sportType, subType
}

// reprocessFinalActivityData returns a copy of data that carries the sport
// tuple and modifiers the activity has after the reprocess. data itself holds
// the parsed reference tuple; consumers that derive output from the
// activity's sport (Stage 1 labels and tags, the surface gate, the .meta
// companion) need the final state, which differs from it when the sport is
// manual or the sport_type scope was not requested. Without a sport rewrite
// the stored modifiers stay in place, so they are the final ones.
func reprocessFinalActivityData(data *model.ActivityData, info *database.ReprocessInfo, rewritesSport bool, sportType, subType string) *model.ActivityData {
	final := *data
	final.SportType, final.SubType = sportType, subType
	if !rewritesSport && info != nil {
		final.IsElectric = info.IsElectric
		final.IsIndoor = info.IsIndoor
		final.IsVirtual = info.IsVirtual
		final.IsCommute = info.IsCommute
	}
	return &final
}

func activityDataFromManualSidecar(mf *sidecar.ManualActivityFile) *model.ActivityData {
	data := &model.ActivityData{
		FileFormat:      mf.FileFormat,
		Source:          mf.Source,
		SportType:       mf.SportType,
		SubType:         mf.SubType,
		StartedAt:       mf.StartedAt,
		ElapsedTimeS:    int(mf.ElapsedTimeS),
		MovingTimeS:     int(mf.MovingTimeS),
		DistanceM:       mf.DistanceM,
		ElevationGainM:  mf.ElevationGainM,
		ElevationLossM:  mf.ElevationLossM,
		AvgSpeedMS:      mf.AvgSpeedMS,
		MaxSpeedMS:      mf.MaxSpeedMS,
		MaxElevationM:   mf.MaxElevationM,
		MinElevationM:   mf.MinElevationM,
		AvgHeartRate:    mf.AvgHeartRate,
		MaxHeartRate:    mf.MaxHeartRate,
		AvgCadence:      mf.AvgCadence,
		TotalCalories:   mf.TotalCalories,
		AvgTemperatureC: mf.AvgTempC,
		IsElectric:      mf.IsElectric,
		IsIndoor:        mf.IsIndoor,
		IsVirtual:       mf.IsVirtual,
		IsCommute:       mf.IsCommute,
		TotalsOrigins: model.TotalsOrigins{
			Distance:   model.OriginParserDerived,
			Elevation:  model.OriginParserDerived,
			MovingTime: model.OriginParserDerived,
		},
	}
	if mf.ElapsedTimeS > 0 {
		data.EndedAt = mf.StartedAt.Add(time.Duration(mf.ElapsedTimeS) * time.Second)
	}
	return data
}

// keepStoredTotalsAbsentFromSidecar fills totals the sidecar does not carry
// from the activity row, so the .meta companion shows the same values the
// metrics rewrite left in the columns (UpdateSidecarActivityMetrics keeps them:
// in SQL for its own columns, as kept file values for the governed totals).
//
// A zero value in the sidecar means "absent", not "zero": sidecar numbers are
// written with omitempty, and older sidecars omit fields added later. A
// reprocess therefore resets only the totals the sidecar carries and cannot
// reset an omitted total to a legitimate zero.
func keepStoredTotalsAbsentFromSidecar(data *model.ActivityData, existing *model.Activity) {
	if data == nil || existing == nil {
		return
	}
	if data.ElapsedTimeS == 0 && existing.ElapsedTimeS != nil {
		data.ElapsedTimeS = *existing.ElapsedTimeS
	}
	if data.MovingTimeS == 0 && existing.MovingTimeS != nil {
		data.MovingTimeS = *existing.MovingTimeS
	}
	if data.DistanceM == 0 && existing.DistanceM != nil {
		data.DistanceM = *existing.DistanceM
	}
	if data.ElevationGainM == 0 && existing.ElevationGainM != nil {
		data.ElevationGainM = *existing.ElevationGainM
	}
	if data.ElevationLossM == 0 && existing.ElevationLossM != nil {
		data.ElevationLossM = *existing.ElevationLossM
	}
	if data.AvgSpeedMS == 0 && existing.AvgSpeedMS != nil {
		data.AvgSpeedMS = *existing.AvgSpeedMS
	}
	if data.MaxSpeedMS == 0 && existing.MaxSpeedMS != nil {
		data.MaxSpeedMS = *existing.MaxSpeedMS
	}
	if data.MaxElevationM == 0 && existing.MaxElevationM != nil {
		data.MaxElevationM = *existing.MaxElevationM
	}
	if data.MinElevationM == 0 && existing.MinElevationM != nil {
		data.MinElevationM = *existing.MinElevationM
	}
	if data.AvgHeartRate == 0 && existing.AvgHeartRate != nil {
		data.AvgHeartRate = *existing.AvgHeartRate
	}
	if data.MaxHeartRate == 0 && existing.MaxHeartRate != nil {
		data.MaxHeartRate = *existing.MaxHeartRate
	}
	if data.AvgCadence == 0 && existing.AvgCadence != nil {
		data.AvgCadence = *existing.AvgCadence
	}
	if data.TotalCalories == 0 && existing.TotalCalories != nil {
		data.TotalCalories = *existing.TotalCalories
	}
	if data.AvgTemperatureC == 0 && existing.AvgTemperatureC != nil {
		data.AvgTemperatureC = *existing.AvgTemperatureC
	}
}

func manualSidecarEnrichmentFields(mf *sidecar.ManualActivityFile, existing *model.Activity) map[string]any {
	enrichFields := make(map[string]any)
	if mf.Title != "" && (existing == nil || !existing.TitleIsManual) {
		enrichFields["title"] = mf.Title
	}
	if mf.Description != "" {
		enrichFields["description"] = mf.Description
	}
	return enrichFields
}

// reprocessTags re-evaluates automation rules for an activity directly because
// reprocessActivity owns the bundled heatmap/sidecar/best-efforts end phase.
// Returns changed=true whenever at least one rule action mutated the activity,
// including when a later action fails.
func (h *Handler) reprocessTags(ctx context.Context, activityID, userID string, changes *database.RuleChanges) (bool, error) {
	allRules, err := h.DB.ListRules(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("list rules: %w", err)
	}
	changed, err := automation.ApplyRulesToActivityWithOptions(ctx, h.DB, activityID, userID, allRules, automation.Recompute, automation.ApplyOptions{Changes: changes})
	if err != nil {
		if errors.Is(err, automation.ErrRulesEnginePaused) {
			slog.Warn("reprocess tags skipped because rules engine is paused", "activity_id", activityID, "error", err)
			return false, nil
		}
		return changed, err
	}
	return changed, nil
}

// RecomputeAllTSS starts an async background job that recomputes TSS for all
// activities of the authenticated user, then recalculates the PMC.
// Returns 202 Accepted with {"status":"started","job_id":"..."} immediately, or
// 200 OK with {"status":"already_running"} when a job is already in progress.
//
// POST /api/v1/admin/recompute-tss
func (h *Handler) RecomputeAllTSS(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	if h.PMC == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "PMC service not configured", r.URL.Path)
		return
	}

	entityName := "TSS-Neuberechnung"
	jobID, created, err := h.DB.InsertBackgroundJobGuarded(r.Context(), userID,
		"recompute_all_tss", nil, &entityName, 0)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Job creation failed", err.Error(), r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	pmcSvc := h.PMC
	shutdown.Go(jobID, func(ctx context.Context) {
		if err := pmcSvc.RecomputeAllTSS(ctx, userID); err != nil {
			slog.Error("RecomputeAllTSS failed", "user", userID, "job_id", jobID, "err", err)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, true, err.Error())
		} else {
			if h.AnalyticsInvalidator != nil {
				if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
					slog.Warn("RecomputeAllTSS: analytics invalidate failed", "user_id", userID, "err", err)
				}
			}
			slog.Info("RecomputeAllTSS completed", "user", userID, "job_id", jobID)
			_ = h.DB.CompleteBackgroundJob(context.Background(), jobID, false, "")
		}
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status": "started",
		"job_id": jobID,
	})
}

// recomputeWorkerCount liest RECOMPUTE_WORKERS aus der Umgebung (Default: 4).
// Gültige Werte: 1–32.
func recomputeWorkerCount() int {
	if s := os.Getenv("RECOMPUTE_WORKERS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 32 {
			return n
		}
	}
	return 4
}

// recomputeBestEffortsAndRunningForm delegates to the shared reconciler so
// eligibility checks, lock-safe cleanup, best-effort replacement, and running
// form transitions stay identical across recompute and mutation paths.
func (h *Handler) recomputeBestEffortsAndRunningForm(
	ctx context.Context,
	userID, activityID, sportType string,
	doBestEfforts, doRunningForm bool,
) error {
	return h.activitySync().ReconcileBestEffortsAndRunningForm(ctx, userID, activityID, sportType, doBestEfforts, doRunningForm)
}

// recomputeDerivedFromStoredStreams recomputes only the derived consumers that
// read directly from activity_streams (Best Efforts, GPS Stream Enrichment,
// and Running Form). It intentionally does NOT recalculate session summary
// metrics from the stream (the governed totals are re-evaluated only through
// the lift step of RunStreamEnrichment; callers that rewrote the stream
// re-evaluate them before) and does NOT rebuild activity_tracks or heatmap
// data.
//
// Callers MUST invoke this outside WithActivityStreamsLock so no nested
// transaction or lock re-entry occurs.
func (h *Handler) recomputeDerivedFromStoredStreams(ctx context.Context, activityID, userID, sportType string, hasGPS bool) error {
	var errs []error
	// Stream enrichment first: its lift detection re-evaluates the totals,
	// which the best efforts below read through the effective stream.
	if hasGPS {
		streamSettings := enrichment.AllStreamEnabled()
		if userSettings, err := h.DB.GetEnrichmentSettings(ctx, userID); err == nil && userSettings != nil {
			streamSettings = enrichment.StreamSettingsFromModel(userSettings)
		}
		streamSettings.SkipGearRefresh = true
		// The stream dedup job runs over many activities.
		streamSettings.Bulk = true
		streamSettings.ForceDisableOSMSnap = h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyOSMLiftSnap) != ""
		if err := enrichment.RunStreamEnrichment(ctx, h.DB, userID, activityID, streamSettings); err != nil {
			slog.Warn("stream dedup: stream enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
			errs = append(errs, fmt.Errorf("stream enrichment: %w", err))
		}
	}

	if err := h.recomputeBestEffortsAndRunningForm(ctx, userID, activityID, sportType, true, true); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
