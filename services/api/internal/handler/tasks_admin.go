package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// TasksAdminService is the part of the background job engine the admin API
// uses. *tasks.Engine implements it; tests substitute a fake.
type TasksAdminService interface {
	ListTasks() []tasks.TaskInfo
	ListSchedules(ctx context.Context, scope string) ([]tasks.Schedule, error)
	CreateSchedule(ctx context.Context, in tasks.CreateScheduleInput) (tasks.Schedule, error)
	PatchSchedule(ctx context.Context, id string, in tasks.PatchScheduleInput) (tasks.Schedule, error)
	DeleteSchedule(ctx context.Context, id string) error
	AdminRunNow(ctx context.Context, id, adminID string) (tasks.RequestResult, error)
	PreviewTiming(t tasks.Timing) ([]time.Time, error)
	ListRuns(ctx context.Context, f tasks.RunFilter) ([]tasks.Run, error)
	CancelRun(ctx context.Context, id string) error
	ListWorkers(ctx context.Context) ([]tasks.Worker, error)
	GetSettings() tasks.Settings
	PutSettings(ctx context.Context, in tasks.SettingsInput, adminID string) (tasks.Settings, error)
}

var _ TasksAdminService = (*tasks.Engine)(nil)

// TasksAdminDBJobs lists the database-internal background jobs.
// *database.DB implements it.
type TasksAdminDBJobs interface {
	ListTimescaleJobs(ctx context.Context) ([]database.TimescaleJob, error)
}

var _ TasksAdminDBJobs = (*database.DB)(nil)

// TasksAdminHandler serves the admin API of the background job engine under
// /api/v1/admin. Service nil means the process-wide engine (tasks.Default()),
// looked up per request because the engine is set up after the router.
type TasksAdminHandler struct {
	Service TasksAdminService
	// DBJobs serves GET /task-db-jobs; nil answers 503.
	DBJobs TasksAdminDBJobs
}

// tasksAdminMaxBody bounds request bodies of the admin job API.
const tasksAdminMaxBody = 1 << 20

// Error codes the handler itself returns (the engine's codes come from
// tasks.Error).
const (
	tasksErrEngineUnavailable = "engine_unavailable"
	tasksErrDBJobsUnavailable = "db_jobs_unavailable"
)

// Routes registers the routes on r, the router of /api/v1/admin (the
// caller applies RequireAdmin).
func (t *TasksAdminHandler) Routes(r chi.Router) {
	r.Get("/tasks", t.ListTasks)
	r.Get("/task-schedules", t.ListSchedules)
	r.Post("/task-schedules", t.CreateSchedule)
	r.Post("/task-schedules/preview", t.PreviewSchedule)
	r.Patch("/task-schedules/{id}", t.PatchSchedule)
	r.Delete("/task-schedules/{id}", t.DeleteSchedule)
	r.Post("/task-schedules/{id}/run-now", t.RunScheduleNow)
	r.Get("/task-runs", t.ListRuns)
	r.Post("/task-runs/{id}/cancel", t.CancelRun)
	r.Get("/task-db-jobs", t.ListDBJobs)
	r.Get("/task-workers", t.ListWorkers)
	r.Get("/task-settings", t.GetSettings)
	r.Put("/task-settings", t.PutSettings)
}

// service returns the engine, or writes 503 and returns nil when no engine
// runs in this process.
func (t *TasksAdminHandler) service(w http.ResponseWriter) TasksAdminService {
	if t != nil && t.Service != nil {
		return t.Service
	}
	if e := tasks.Default(); e != nil {
		return e
	}
	httputil.WriteMachineError(w, http.StatusServiceUnavailable, tasksErrEngineUnavailable,
		"the background job engine is not running", nil)
	return nil
}

// writeTasksError maps a typed engine error to its status, code and
// details (e.g. {"limit": 10} for schedule_limit), which a client needs to
// explain a refused request; any other error is logged and answered with
// 500. The admin and the user API share it.
func writeTasksError(w http.ResponseWriter, r *http.Request, err error) {
	if te, ok := tasks.AsError(err); ok {
		httputil.WriteMachineError(w, te.HTTPStatus(), te.Code, te.Message, te.Details)
		return
	}
	slog.Error("tasks: request failed", "error", err, "method", r.Method, "path", r.URL.Path)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "internal error", r.URL.Path)
}

func writeTasksInvalid(w http.ResponseWriter, msg string) {
	httputil.WriteMachineError(w, http.StatusBadRequest, tasks.ErrCodeInvalidRequest, msg, nil)
}

// tasksPathID returns the {id} path parameter, or writes 404 when it is not
// a UUID.
func tasksPathID(w http.ResponseWriter, r *http.Request, param string) (string, bool) {
	id := chi.URLParam(r, param)
	if _, err := uuid.Parse(id); err != nil {
		httputil.WriteMachineError(w, http.StatusNotFound, tasks.ErrCodeNotFound, "", nil)
		return "", false
	}
	return id, true
}

// decodeTasksBody decodes the single JSON object of a job API request
// (decodeJSONObjectBody); an empty body is refused.
func decodeTasksBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONObjectBody(w, r, v, tasksAdminMaxBody, false)
}

// ListTasks returns the catalogue.
// GET /api/v1/admin/tasks
func (t *TasksAdminHandler) ListTasks(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, svc.ListTasks())
}

// ListSchedules returns the schedules, optionally of one scope.
// GET /api/v1/admin/task-schedules?scope=system|user
func (t *TasksAdminHandler) ListSchedules(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	out, err := svc.ListSchedules(r.Context(), r.URL.Query().Get("scope"))
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// CreateSchedule creates a system-scope schedule.
// POST /api/v1/admin/task-schedules
func (t *TasksAdminHandler) CreateSchedule(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	var in tasks.CreateScheduleInput
	if !decodeTasksBody(w, r, &in) {
		return
	}
	out, err := svc.CreateSchedule(r.Context(), in)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, out)
}

// PatchSchedule edits a schedule.
// PATCH /api/v1/admin/task-schedules/{id}
func (t *TasksAdminHandler) PatchSchedule(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	id, ok := tasksPathID(w, r, "id")
	if !ok {
		return
	}
	var in tasks.PatchScheduleInput
	if !decodeTasksBody(w, r, &in) {
		return
	}
	out, err := svc.PatchSchedule(r.Context(), id, in)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// DeleteSchedule deletes an admin-created system schedule.
// DELETE /api/v1/admin/task-schedules/{id}
func (t *TasksAdminHandler) DeleteSchedule(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	id, ok := tasksPathID(w, r, "id")
	if !ok {
		return
	}
	if err := svc.DeleteSchedule(r.Context(), id); err != nil {
		writeTasksError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RunScheduleNow requests a manual run of a system-scope schedule on behalf
// of the calling admin.
// POST /api/v1/admin/task-schedules/{id}/run-now
func (t *TasksAdminHandler) RunScheduleNow(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	adminID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id, ok := tasksPathID(w, r, "id")
	if !ok {
		return
	}
	res, err := svc.AdminRunNow(r.Context(), id, adminID)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, res)
}

// tasksPreviewRequest is the body of POST /task-schedules/preview.
type tasksPreviewRequest struct {
	Timing tasks.Timing `json:"timing"`
}

// tasksPreviewResponse lists the next run times of a timing.
type tasksPreviewResponse struct {
	NextRuns []time.Time `json:"next_runs"`
}

// PreviewSchedule returns the next three run times of a timing.
// POST /api/v1/admin/task-schedules/preview
func (t *TasksAdminHandler) PreviewSchedule(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	var in tasksPreviewRequest
	if !decodeTasksBody(w, r, &in) {
		return
	}
	runs, err := svc.PreviewTiming(in.Timing)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	if runs == nil {
		runs = []time.Time{}
	}
	httputil.WriteJSON(w, http.StatusOK, tasksPreviewResponse{NextRuns: runs})
}

// ListRuns returns engine runs newest first.
// scope=system (default) lists runs of system schedules, scope=user the runs
// of all users; each user run carries its owner. The default keeps the
// history free of the users' own runs. With schedule_id and no scope the
// runs of that schedule are listed, whoever owns it.
// GET /api/v1/admin/task-runs?task_key=&schedule_id=&status=&scope=&include_hidden=&limit=&before=
func (t *TasksAdminHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	q := r.URL.Query()
	f := tasks.RunFilter{
		TaskKey:    q.Get("task_key"),
		ScheduleID: q.Get("schedule_id"),
		Status:     q.Get("status"),
		Before:     q.Get("before"),
	}
	if f.ScheduleID == "" {
		f.Scope = tasks.ScopeSystem
	}
	if v := q.Get("scope"); v != "" {
		if v != tasks.ScopeSystem && v != tasks.ScopeUser {
			writeTasksInvalid(w, "scope must be system or user")
			return
		}
		f.Scope = v
	}
	if v := q.Get("include_hidden"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeTasksInvalid(w, "include_hidden must be true or false")
			return
		}
		f.IncludeHidden = b
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeTasksInvalid(w, "limit must be a positive integer")
			return
		}
		f.Limit = n
	}
	out, err := svc.ListRuns(r.Context(), f)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// tasksCancelResponse is the body of an accepted cancellation.
type tasksCancelResponse struct {
	Status string `json:"status"`
}

// CancelRun requests the cancellation of a running job.
// POST /api/v1/admin/task-runs/{id}/cancel
func (t *TasksAdminHandler) CancelRun(w http.ResponseWriter, r *http.Request) {
	t.cancel(w, r, "id")
}

func (t *TasksAdminHandler) cancel(w http.ResponseWriter, r *http.Request, param string) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	id, ok := tasksPathID(w, r, param)
	if !ok {
		return
	}
	if err := svc.CancelRun(r.Context(), id); err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, tasksCancelResponse{Status: "cancel_requested"})
}

// dbJobsErrorLogged makes the first failed read of the database jobs a
// warning; later ones are logged at debug level.
var dbJobsErrorLogged atomic.Bool

// ListDBJobs returns the database-internal background jobs (read-only); an
// empty list when the database has no TimescaleDB job views, and also when
// reading them fails (for example when another extension version names a
// column differently): the overview is informational, so the failure is
// logged instead of failing the admin view.
// GET /api/v1/admin/task-db-jobs
func (t *TasksAdminHandler) ListDBJobs(w http.ResponseWriter, r *http.Request) {
	if t == nil || t.DBJobs == nil {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, tasksErrDBJobsUnavailable,
			"the database job overview is not available", nil)
		return
	}
	out, err := t.DBJobs.ListTimescaleJobs(r.Context())
	if err != nil {
		if r.Context().Err() == nil {
			if dbJobsErrorLogged.CompareAndSwap(false, true) {
				slog.Warn("tasks: database job overview unavailable, answering an empty list", "error", err)
			} else {
				slog.Debug("tasks: database job overview unavailable", "error", err)
			}
		}
		out = nil
	}
	if out == nil {
		out = []database.TimescaleJob{}
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// ListWorkers returns the registered API processes.
// GET /api/v1/admin/task-workers
func (t *TasksAdminHandler) ListWorkers(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	out, err := svc.ListWorkers(r.Context())
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// GetSettings returns the effective tasks.* settings.
// GET /api/v1/admin/task-settings
func (t *TasksAdminHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, svc.GetSettings())
}

// PutSettings stores the full tasks.* settings object.
// PUT /api/v1/admin/task-settings
func (t *TasksAdminHandler) PutSettings(w http.ResponseWriter, r *http.Request) {
	svc := t.service(w)
	if svc == nil {
		return
	}
	adminID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	var in tasks.SettingsInput
	if !decodeTasksBody(w, r, &in) {
		return
	}
	out, err := svc.PutSettings(r.Context(), in, adminID)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}
