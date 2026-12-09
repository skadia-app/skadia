package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// TasksUserService is the owner-scoped part of the background job engine
// the user API uses. Every method acts for userID only: schedules and runs
// of other users and of the system are not found. *tasks.Engine
// implements it; tests substitute a fake.
type TasksUserService interface {
	ListUserTasks() []tasks.UserTaskInfo
	ListUserSchedules(ctx context.Context, userID string) ([]tasks.Schedule, error)
	CreateUserSchedule(ctx context.Context, userID string, in tasks.CreateScheduleInput) (tasks.Schedule, error)
	PatchUserSchedule(ctx context.Context, userID, id string, in tasks.PatchScheduleInput) (tasks.Schedule, error)
	DeleteUserSchedule(ctx context.Context, userID, id string) error
	UserRunNow(ctx context.Context, userID, id string) (tasks.RequestResult, error)
	PreviewUserTiming(ctx context.Context, userID string, t tasks.Timing) ([]time.Time, error)
	ListUserRuns(ctx context.Context, userID string, f tasks.RunFilter) ([]tasks.Run, error)
	CancelUserRun(ctx context.Context, userID, id string) error
}

var _ TasksUserService = (*tasks.Engine)(nil)

// TasksUserHandler serves the user API of the background job engine under
// /api/v1: the tasks a user may schedule, the caller's own schedules and
// the caller's own runs. The routes are for sessions only; API keys do not
// reach them. Service nil means the process-wide engine (tasks.Default()),
// looked up per request because the engine is set up after the router.
type TasksUserHandler struct {
	Service TasksUserService
}

// Routes registers the routes on r, the authenticated router of /api/v1.
func (t *TasksUserHandler) Routes(r chi.Router) {
	r.Get("/tasks", t.ListTasks)
	r.Get("/task-schedules", t.ListSchedules)
	r.Post("/task-schedules", t.CreateSchedule)
	r.Post("/task-schedules/preview", t.PreviewSchedule)
	r.Patch("/task-schedules/{id}", t.PatchSchedule)
	r.Delete("/task-schedules/{id}", t.DeleteSchedule)
	r.Post("/task-schedules/{id}/run-now", t.RunScheduleNow)
	r.Get("/task-runs", t.ListRuns)
	r.Post("/task-runs/{id}/cancel", t.CancelRun)
}

// begin returns the engine and the calling user, or writes the error
// response (503 without an engine, 401 without a user) and returns false.
func (t *TasksUserHandler) begin(w http.ResponseWriter, r *http.Request) (TasksUserService, string, bool) {
	var svc TasksUserService
	if t != nil && t.Service != nil {
		svc = t.Service
	} else if e := tasks.Default(); e != nil {
		svc = e
	} else {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, tasksErrEngineUnavailable,
			"the background job engine is not running", nil)
		return nil, "", false
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return nil, "", false
	}
	return svc, userID, true
}

// writeUserTasksError maps a typed engine error to its status, code and
// details (e.g. {"limit": 10} for schedule_limit), which the client needs
// to explain a refused schedule; any other error is logged and answered
// with 500.
func writeUserTasksError(w http.ResponseWriter, r *http.Request, err error) {
	if te, ok := tasks.AsError(err); ok {
		httputil.WriteMachineError(w, te.HTTPStatus(), te.Code, te.Message, te.Details)
		return
	}
	slog.Error("tasks user: request failed", "error", err, "method", r.Method, "path", r.URL.Path)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "internal error", r.URL.Path)
}

// ListTasks returns the tasks users may schedule.
// GET /api/v1/tasks
func (t *TasksUserHandler) ListTasks(w http.ResponseWriter, r *http.Request) {
	svc, _, ok := t.begin(w, r)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, svc.ListUserTasks())
}

// ListSchedules returns the caller's own schedules.
// GET /api/v1/task-schedules
func (t *TasksUserHandler) ListSchedules(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	out, err := svc.ListUserSchedules(r.Context(), userID)
	if err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// CreateSchedule creates a schedule of the caller.
// POST /api/v1/task-schedules
func (t *TasksUserHandler) CreateSchedule(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	var in tasks.CreateScheduleInput
	if !decodeTasksBody(w, r, &in) {
		return
	}
	out, err := svc.CreateUserSchedule(r.Context(), userID, in)
	if err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, out)
}

// PatchSchedule edits a schedule of the caller.
// PATCH /api/v1/task-schedules/{id}
func (t *TasksUserHandler) PatchSchedule(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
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
	out, err := svc.PatchUserSchedule(r.Context(), userID, id, in)
	if err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// DeleteSchedule deletes a schedule of the caller.
// DELETE /api/v1/task-schedules/{id}
func (t *TasksUserHandler) DeleteSchedule(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	id, ok := tasksPathID(w, r, "id")
	if !ok {
		return
	}
	if err := svc.DeleteUserSchedule(r.Context(), userID, id); err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RunScheduleNow requests a run of a schedule of the caller now.
// POST /api/v1/task-schedules/{id}/run-now
func (t *TasksUserHandler) RunScheduleNow(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	id, ok := tasksPathID(w, r, "id")
	if !ok {
		return
	}
	res, err := svc.UserRunNow(r.Context(), userID, id)
	if err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, res)
}

// PreviewSchedule returns the next three run times of a timing; a calendar
// timing without a zone uses the caller's zone.
// POST /api/v1/task-schedules/preview
func (t *TasksUserHandler) PreviewSchedule(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	var in tasksPreviewRequest
	if !decodeTasksBody(w, r, &in) {
		return
	}
	runs, err := svc.PreviewUserTiming(r.Context(), userID, in.Timing)
	if err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	if runs == nil {
		runs = []time.Time{}
	}
	httputil.WriteJSON(w, http.StatusOK, tasksPreviewResponse{NextRuns: runs})
}

// ListRuns returns the caller's own runs newest first, runs of hidden tasks
// included.
// GET /api/v1/task-runs?schedule_id=&status=&limit=&before=
func (t *TasksUserHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := tasks.RunFilter{
		ScheduleID: q.Get("schedule_id"),
		Status:     q.Get("status"),
		Before:     q.Get("before"),
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeTasksInvalid(w, "limit must be a positive integer")
			return
		}
		f.Limit = n
	}
	out, err := svc.ListUserRuns(r.Context(), userID, f)
	if err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// CancelRun requests the cancellation of one of the caller's running jobs.
// POST /api/v1/task-runs/{id}/cancel
func (t *TasksUserHandler) CancelRun(w http.ResponseWriter, r *http.Request) {
	svc, userID, ok := t.begin(w, r)
	if !ok {
		return
	}
	id, ok := tasksPathID(w, r, "id")
	if !ok {
		return
	}
	if err := svc.CancelUserRun(r.Context(), userID, id); err != nil {
		writeUserTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, tasksCancelResponse{Status: "cancel_requested"})
}
