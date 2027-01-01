package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// RecomputeActivity starts a background job for one activity or the children
// of a multisport recording. The requested scope selects what to refresh.
// Without one everything this server can serve is refreshed; skipped_scopes
// of the answer names the parts left out. A scope asked for by name is
// refused with 503 when the server cannot serve it.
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
		httputil.WriteError(w, http.StatusConflict, "Conflict", activityedit.ErrImportPending.Error(), r.URL.Path)
		return
	}

	// Parse optional scope from query string: ?scope=speed_smooth&scope=streams
	scope, scopeErr := parseRecomputeScopeValues(r.URL.Query()["scope"])
	if scopeErr != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", scopeErr.Error(), r.URL.Path)
		return
	}
	plan, err := h.planRecompute(r.Context(), scope)
	if err != nil {
		writeRecomputePlanError(w, r, err)
		return
	}
	if activity.SportType == "multisport" {
		h.startMultisportRecompute(w, r, id, userID, activity.Title, plan)
		return
	}

	// smooth_window is the half-width of the median filter.
	smoothWindow, err := strconv.Atoi(r.URL.Query().Get("smooth_window"))
	if err != nil || smoothWindow < 1 || smoothWindow > 3 {
		smoothWindow = activityutil.DefaultSpeedSmoothingWindow
	}

	activityName := activity.Title
	if activityName == nil {
		activityName = &activity.SportType
	}
	jobID, err := h.registerJob(r.Context(), userID, "activity_recompute", &id, activityName, 1)
	if err != nil {
		writeRecomputeJobInsertError(w, r, err)
		return
	}

	// A client disconnect must not cancel the job.
	h.goDetachedJob(r.Context(), jobID, "activity_recompute", userID, func(ctx context.Context) {
		jobs := dbaccount.System(ctx, dbaccount.Jobs)
		run := activityRecompute{h: h, activityID: id, userID: userID}
		if err := run.execute(ctx, plan, smoothWindow); err != nil {
			slog.Error("reprocess: failed", "id", id, "error", err)
			if errors.Is(err, database.ErrRecorderConfigured) {
				h.setBackgroundJobI18nMetadata(ctx, jobID, adminJobI18n{
					MessageCode: "jobs.recorderConfigured", StatusCode: "failed",
				})
			}
			_ = h.DB.CompleteBackgroundJob(jobs, jobID, true, "recompute failed")
			return
		}
		if len(run.skipped) > 0 {
			params := map[string]any{}
			var partial partialRecomputes
			partial.add(run.skipped)
			partial.addTo(params)
			h.setBackgroundJobI18nMetadata(ctx, jobID, adminJobI18n{Params: params})
		}
		slog.Info("reprocess: activity updated", "id", id)
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, 1)
		_ = h.DB.CompleteBackgroundJob(jobs, jobID, false, "")
	})

	httputil.WriteJSON(w, http.StatusAccepted, recomputeStartedResponse{
		Status: "running", JobID: jobID, SkippedScopes: plan.leftOutFor(activity.HasGPS),
	})
}

// recomputeStartedResponse is the answer of RecomputeActivity.
type recomputeStartedResponse struct {
	Status        string   `json:"status,omitempty"`
	JobID         string   `json:"job_id"`
	SkippedScopes []string `json:"skipped_scopes,omitempty"`
}

// partialRecomputes counts the activities of a run whose recompute skipped
// stages because their original recording is unavailable.
type partialRecomputes struct {
	count  int
	stages map[string]int
}

func (p *partialRecomputes) add(skipped []string) {
	if len(skipped) == 0 {
		return
	}
	p.count++
	if p.stages == nil {
		p.stages = make(map[string]int)
	}
	for _, stage := range skipped {
		p.stages[stage]++
	}
}

// addTo adds the counts to the job parameters. Clients read the same keys for
// a single activity, a multisport activity and a bulk run.
func (p *partialRecomputes) addTo(params map[string]any) {
	if p.count > 0 {
		params["partial"] = p.count
		params["skipped_stages"] = maps.Clone(p.stages)
	}
}

func writeRecomputeJobInsertError(w http.ResponseWriter, r *http.Request, err error) {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr != nil &&
		pgErr.Code == "23505" && pgErr.ConstraintName == "idx_bg_jobs_one_running" {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "activity recompute already running", r.URL.Path)
		return
	}
	slog.Error("reprocess: failed to insert background job", "id", chi.URLParam(r, "id"), "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create background job", r.URL.Path)
}

func (h *Handler) startMultisportRecompute(w http.ResponseWriter, r *http.Request, id, userID string, parentName *string, plan recomputePlan) {
	children, err := h.DB.GetChildActivities(r.Context(), id)
	if err != nil {
		slog.Error("reprocess multisport: get children failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get child activities", r.URL.Path)
		return
	}
	if parentName == nil {
		parentName = new("Multisport")
	}
	jobID, err := h.registerJob(r.Context(), userID, "recompute_multisport", &id, parentName, int64(len(children)+1))
	if err != nil {
		slog.Error("reprocess multisport: create job failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create background job", r.URL.Path)
		return
	}

	h.goDetachedJob(r.Context(), jobID, "recompute_multisport", userID, func(ctx context.Context) {
		h.runMultisportRecompute(ctx, jobID, id, userID, children, plan)
	})
	hasGPS := slices.ContainsFunc(children, func(leg model.Activity) bool { return leg.HasGPS })
	httputil.WriteJSON(w, http.StatusAccepted, recomputeStartedResponse{
		JobID: jobID, SkippedScopes: plan.leftOutFor(hasGPS),
	})
}

func (h *Handler) runMultisportRecompute(ctx context.Context, jobID, parentID, userID string, children []model.Activity, plan recomputePlan) {
	jobs := dbaccount.System(ctx, dbaccount.Jobs)
	failures := 0
	var partial partialRecomputes
	defer func() {
		meta := adminJobI18n{Params: map[string]any{}}
		message := ""
		if failures > 0 {
			message = "multisport_recompute_failed"
			meta.MessageCode, meta.StatusCode = "jobs.multisportFailed", "failed"
			meta.Params["count"] = failures
		}
		partial.addTo(meta.Params)
		if len(meta.Params) > 0 {
			h.setBackgroundJobI18nMetadata(ctx, jobID, meta)
		}
		if err := h.DB.CompleteBackgroundJob(jobs, jobID, failures > 0, message); err != nil {
			slog.Error("complete multisport recompute", "error", err)
		}
	}()

	refreshParentTitle := func() {
		if err := h.refreshRecomputeTitle(ctx, userID, parentID); err != nil {
			failures++
			slog.Error("reprocess multisport: parent auto title failed", "parent_id", parentID, "error", err)
		}
	}
	flags := plan.flags
	titlesOnly := flags.autoTitleOnly()
	if titlesOnly {
		_ = h.DB.UpdateBackgroundJobPhase(jobs, jobID, "Multisport")
		refreshParentTitle()
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, 1)
	}

	// Count failures independently so a failed leg never skips later ones.
	for i := range children {
		child := &children[i]
		_ = h.DB.UpdateBackgroundJobPhase(jobs, jobID, fmt.Sprintf("Disziplin %d/%d", i+1, len(children)))
		if titlesOnly {
			if err := h.renewTitle(ctx, plan, child.UserID, child.ID); err != nil {
				failures++
				slog.Error("reprocess multisport: child auto title failed", "parent_id", parentID, "child_id", child.ID, "error", err)
			}
			_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, int64(i+2))
			continue
		}
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, int64(i))
		run := activityRecompute{h: h, activityID: child.ID, userID: child.UserID}
		if err := run.execute(ctx, plan, 0); err != nil {
			failures++
			slog.Error("reprocess multisport: child failed", "parent_id", parentID, "child_id", child.ID, "error", err)
		} else {
			partial.add(run.skipped)
		}
	}
	if titlesOnly {
		slog.Info("reprocess multisport: auto title done", "id", parentID, "children", len(children))
		return
	}
	if recomputeDevicesOnly(plan.scope) {
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, int64(len(children)+1))
		return
	}
	_ = h.DB.UpdateBackgroundJobPhase(jobs, jobID, "Zusammenfassen")
	_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, int64(len(children)))
	aggregated, aggrErr := h.DB.AggregateParentMetrics(ctx, parentID)
	if aggrErr == nil && !aggregated && flags.doMetrics {
		// A manual entry without legs only carries its own values.
		run := activityRecompute{h: h, activityID: parentID, userID: userID, scope: flags}
		parentScope := expandRecomputeScopeLeaves(plan.scope)
		// The parent title is refreshed below, once, after its values.
		delete(parentScope, "auto_title")
		aggrErr = run.replayStored(ctx, plan, parentScope)
		if aggrErr == nil {
			partial.add(run.skipped)
		}
	}
	if aggrErr != nil {
		failures++
		slog.Warn("reprocess multisport: aggregate failed", "id", parentID, "error", aggrErr)
	}
	if flags.doAutoTitle {
		refreshParentTitle()
	}
	slog.Info("reprocess multisport: done", "id", parentID, "children", len(children))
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
	scope, _ := parseRecomputeScopeValues(filter.Scope)
	if _, err := h.planRecompute(r.Context(), scope); err != nil {
		writeRecomputePlanError(w, r, err)
		return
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

// A manual request keeps the existing already-running response. Only an
// actual change of inputs asks an active worker for another pass.
func (h *Handler) startLoadRecompute(ctx context.Context, userID string) (string, bool, error) {
	ctx, cancel := jobInsertContext(ctx)
	defer cancel()
	params, err := json.Marshal(database.UserLeaseJobParams{UserID: userID})
	if err != nil {
		return "", false, err
	}
	id, started, err := h.DB.InsertLeaseJob(ctx, userID, database.JobTypeLoadRecompute, params)
	if started {
		h.wakeLeaseJobs()
	}
	return id, started, err
}

func (h *Handler) runLoadRecompute(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	run, err := h.startUserLeaseRun(dbaccount.As(ctx, job.UserID), job, workerID, ttl)
	if run == nil {
		return err
	}
	defer run.Close()
	// Imports can write several sets of zones and fill the profile last.
	// Free the slot. After the backoff the next wake or minute tick can retry.
	importing, err := h.DB.LoadInputsPending(run.Ctx(), job.UserID)
	if err != nil {
		return err
	}
	if importing {
		return run.RetryLater(10 * time.Second)
	}
	if job.Crashed() {
		err = errors.New(database.LeaseItemCrashedError())
	} else {
		err = database.RecoverLeaseItem(job, "training load", func() error {
			return h.PMC.RecomputeAllTSS(run.Ctx(), job.UserID)
		})
	}
	if run.Ctx().Err() != nil {
		return run.Stopped()
	}
	// Individual activities can fail while others have their new load.
	if h.AnalyticsInvalidator != nil {
		if publishErr := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(job.UserID); publishErr != nil {
			slog.Warn("recompute training load: analytics invalidate failed", "user_id", job.UserID, "error", publishErr)
		}
	}
	completion := database.LeaseJobCompletion{IfParams: job.Params}
	completion.Notify.SuppressSuccessNotification = job.AutomaticLoadRecompute()
	if err != nil {
		completion.Failed = true
		completion.Error = "training load recalculation failed"
		slog.Error("recompute training load failed", "user_id", job.UserID, "job_id", job.ID, "error", err)
	}
	return run.Complete(completion)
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

	jobID, created, err := h.startLoadRecompute(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Job creation failed", publicerr.Text(err), r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status": "started",
		"job_id": jobID,
	})
}
