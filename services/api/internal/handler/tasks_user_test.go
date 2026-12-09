package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const (
	tasksUserTestUserID     = "00000000-0000-4000-8000-0000000000b1"
	tasksUserTestScheduleID = "33333333-3333-4333-8333-333333333333"
	tasksUserTestRunID      = "44444444-4444-4444-8444-444444444444"
)

// fakeTasksUser records the calls of the handler and returns err (when set)
// from every fallible method.
type fakeTasksUser struct {
	err   error
	calls int

	userID  string
	id      string
	create  tasks.CreateScheduleInput
	patch   tasks.PatchScheduleInput
	preview tasks.Timing
	filter  tasks.RunFilter
}

func (f *fakeTasksUser) record(userID, id string) {
	f.calls++
	f.userID, f.id = userID, id
}

func (f *fakeTasksUser) ListUserTasks() []tasks.UserTaskInfo {
	f.calls++
	return []tasks.UserTaskInfo{{Key: "activities.recompute", ScheduleKinds: []string{tasks.KindOnce, tasks.KindCalendar},
		MinIntervalS: 604800, EventMinIntervalS: 86400, EventKeys: []string{"geodata.changed"}, Enabled: true}}
}

func (f *fakeTasksUser) ListUserSchedules(_ context.Context, userID string) ([]tasks.Schedule, error) {
	f.record(userID, "")
	if f.err != nil {
		return nil, f.err
	}
	return []tasks.Schedule{{ID: tasksUserTestScheduleID, TaskKey: "activities.recompute"}}, nil
}

func (f *fakeTasksUser) CreateUserSchedule(_ context.Context, userID string, in tasks.CreateScheduleInput) (tasks.Schedule, error) {
	f.record(userID, "")
	f.create = in
	if f.err != nil {
		return tasks.Schedule{}, f.err
	}
	return tasks.Schedule{ID: tasksUserTestScheduleID, TaskKey: in.TaskKey}, nil
}

func (f *fakeTasksUser) PatchUserSchedule(_ context.Context, userID, id string, in tasks.PatchScheduleInput) (tasks.Schedule, error) {
	f.record(userID, id)
	f.patch = in
	if f.err != nil {
		return tasks.Schedule{}, f.err
	}
	return tasks.Schedule{ID: id, TaskKey: "activities.recompute"}, nil
}

func (f *fakeTasksUser) DeleteUserSchedule(_ context.Context, userID, id string) error {
	f.record(userID, id)
	return f.err
}

func (f *fakeTasksUser) UserRunNow(_ context.Context, userID, id string) (tasks.RequestResult, error) {
	f.record(userID, id)
	if f.err != nil {
		return tasks.RequestResult{}, f.err
	}
	return tasks.RequestResult{Status: tasks.StatusRequested}, nil
}

func (f *fakeTasksUser) PreviewUserTiming(_ context.Context, userID string, t tasks.Timing) ([]time.Time, error) {
	f.record(userID, "")
	f.preview = t
	if f.err != nil {
		return nil, f.err
	}
	base := time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC)
	return []time.Time{base, base.Add(7 * 24 * time.Hour), base.Add(14 * 24 * time.Hour)}, nil
}

func (f *fakeTasksUser) ListUserRuns(_ context.Context, userID string, rf tasks.RunFilter) ([]tasks.Run, error) {
	f.record(userID, "")
	f.filter = rf
	if f.err != nil {
		return nil, f.err
	}
	return []tasks.Run{}, nil
}

func (f *fakeTasksUser) CancelUserRun(_ context.Context, userID, id string) error {
	f.record(userID, id)
	return f.err
}

// tasksUserTestRouter mounts the user job routes the way the live router
// does: under /api/v1 for an authenticated user (userID "" = no user).
func tasksUserTestRouter(tu *TasksUserHandler, userID string) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if userID != "" {
				req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
			}
			next.ServeHTTP(w, req)
		})
	})
	r.Route("/api/v1", tu.Routes)
	return r
}

func doTasksUser(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// tasksUserErrorBody is the machine error body of the user job API.
type tasksUserErrorBody struct {
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func decodeTasksUserError(t *testing.T, rec *httptest.ResponseRecorder) tasksUserErrorBody {
	t.Helper()
	var body tasksUserErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body
}

// tasksUserRoutes lists every route of the user job API with a valid body.
var tasksUserRoutes = []struct{ method, path, body string }{
	{http.MethodGet, "/api/v1/tasks", ""},
	{http.MethodGet, "/api/v1/task-schedules", ""},
	{http.MethodPost, "/api/v1/task-schedules", `{"task_key":"activities.recompute","timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`},
	{http.MethodPost, "/api/v1/task-schedules/preview", `{"timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`},
	{http.MethodPatch, "/api/v1/task-schedules/" + tasksUserTestScheduleID, `{"enabled":false}`},
	{http.MethodDelete, "/api/v1/task-schedules/" + tasksUserTestScheduleID, ""},
	{http.MethodPost, "/api/v1/task-schedules/" + tasksUserTestScheduleID + "/run-now", ""},
	{http.MethodGet, "/api/v1/task-runs", ""},
	{http.MethodPost, "/api/v1/task-runs/" + tasksUserTestRunID + "/cancel", ""},
}

// Every route acts for the calling user: the service receives the caller's
// id (and the id from the path), never an id from the request body.
func TestTasksUser_ActsForCaller(t *testing.T) {
	for _, rt := range tasksUserRoutes {
		fake := &fakeTasksUser{}
		h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)
		rec := doTasksUser(t, h, rt.method, rt.path, rt.body)
		if rec.Code >= 300 {
			t.Errorf("%s %s: %d %s", rt.method, rt.path, rec.Code, rec.Body.String())
			continue
		}
		if fake.calls != 1 {
			t.Errorf("%s %s: %d service calls, want 1", rt.method, rt.path, fake.calls)
		}
		if rt.path != "/api/v1/tasks" && fake.userID != tasksUserTestUserID {
			t.Errorf("%s %s: service got user %q", rt.method, rt.path, fake.userID)
		}
		switch {
		case strings.Contains(rt.path, tasksUserTestScheduleID) && fake.id != tasksUserTestScheduleID,
			strings.Contains(rt.path, tasksUserTestRunID) && fake.id != tasksUserTestRunID:
			t.Errorf("%s %s: service got id %q", rt.method, rt.path, fake.id)
		}
	}
}

func TestTasksUser_SuccessStatusesAndBodies(t *testing.T) {
	fake := &fakeTasksUser{}
	h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)

	rec := doTasksUser(t, h, http.MethodGet, "/api/v1/tasks", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("tasks: %d %s", rec.Code, rec.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("tasks body %s", rec.Body.String())
	}
	for _, k := range []string{"key", "schedule_kinds", "min_interval_s", "event_min_interval_s", "event_keys", "enabled"} {
		if _, ok := list[0][k]; !ok {
			t.Errorf("tasks entry lacks %q: %s", k, rec.Body.String())
		}
	}
	for _, k := range []string{"job_type", "resource", "requests", "disabled_reason", "param_fields"} {
		if _, ok := list[0][k]; ok {
			t.Errorf("tasks entry carries admin field %q: %s", k, rec.Body.String())
		}
	}

	rec = doTasksUser(t, h, http.MethodGet, "/api/v1/task-schedules", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"`+tasksUserTestScheduleID+`"`) {
		t.Fatalf("schedules: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"activities.recompute","label":"Monthly","params":{"sport_types":["running"]},"timing":{"kind":"calendar","frequency":"monthly","day":1,"time":"03:00"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if fake.create.TaskKey != "activities.recompute" || fake.create.Timing.Frequency != "monthly" || fake.create.Timing.Day != 1 ||
		fake.create.Label == nil || *fake.create.Label != "Monthly" || string(fake.create.Params) != `{"sport_types":["running"]}` {
		t.Fatalf("create input not passed through: %+v", fake.create)
	}

	rec = doTasksUser(t, h, http.MethodPatch, "/api/v1/task-schedules/"+tasksUserTestScheduleID,
		`{"label":"x","params":{},"timing":{"kind":"calendar","frequency":"weekly","weekday":2,"time":"04:00"},"enabled":true}`)
	if rec.Code != http.StatusOK || fake.patch.Enabled == nil || !*fake.patch.Enabled || fake.patch.Timing == nil ||
		fake.patch.Timing.Weekday != 2 || fake.patch.Label == nil || string(fake.patch.Params) != `{}` {
		t.Fatalf("patch: %d %+v", rec.Code, fake.patch)
	}

	rec = doTasksUser(t, h, http.MethodDelete, "/api/v1/task-schedules/"+tasksUserTestScheduleID, "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/"+tasksUserTestScheduleID+"/run-now", "")
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"status":"requested"}` {
		t.Fatalf("run-now: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/preview",
		`{"timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`)
	var preview struct {
		NextRuns []time.Time `json:"next_runs"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &preview) != nil || len(preview.NextRuns) != 3 {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	if fake.preview.Frequency != "weekly" || fake.preview.Weekday != 1 || fake.preview.Timezone != "" {
		t.Fatalf("preview timing not passed through: %+v", fake.preview)
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-runs/"+tasksUserTestRunID+"/cancel", "")
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"status":"cancel_requested"}` {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body.String())
	}
}

// previewNil returns no run times; the handler still answers a list.
type previewNil struct{ fakeTasksUser }

func (p *previewNil) PreviewUserTiming(context.Context, string, tasks.Timing) ([]time.Time, error) {
	return nil, nil
}

func TestTasksUser_PreviewWithoutRunsIsEmptyList(t *testing.T) {
	h := tasksUserTestRouter(&TasksUserHandler{Service: &previewNil{}}, tasksUserTestUserID)
	rec := doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/preview", `{"timing":{"kind":"once"}}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"next_runs":[]}` {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksUser_ListRunsQuery(t *testing.T) {
	fake := &fakeTasksUser{}
	h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)
	cursor := "2026-01-05T03:00:00.123456Z," + tasksUserTestRunID

	rec := doTasksUser(t, h, http.MethodGet, "/api/v1/task-runs?schedule_id="+tasksUserTestScheduleID+
		"&status=failed&limit=25&before="+strings.ReplaceAll(cursor, ":", "%3A")+
		"&task_key=osm.update&include_hidden=false&scope=system", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("runs: %d %s", rec.Code, rec.Body.String())
	}
	// task_key, include_hidden and scope are admin filters: the user list
	// ignores them (the service limits it to the caller anyway).
	want := tasks.RunFilter{ScheduleID: tasksUserTestScheduleID, Status: "failed", Limit: 25, Before: cursor}
	if fake.filter != want {
		t.Fatalf("filter %+v, want %+v", fake.filter, want)
	}

	rec = doTasksUser(t, h, http.MethodGet, "/api/v1/task-runs", "")
	if rec.Code != http.StatusOK || fake.filter != (tasks.RunFilter{}) {
		t.Fatalf("runs default: %d %+v", rec.Code, fake.filter)
	}

	for _, q := range []string{"limit=abc", "limit=0", "limit=-3"} {
		fake.calls = 0
		rec = doTasksUser(t, h, http.MethodGet, "/api/v1/task-runs?"+q, "")
		if rec.Code != http.StatusBadRequest || decodeTasksUserError(t, rec).Error != tasks.ErrCodeInvalidRequest || fake.calls != 0 {
			t.Errorf("%s: %d %s calls=%d", q, rec.Code, rec.Body.String(), fake.calls)
		}
	}
}

// Every error code of the user service reaches the client with its status,
// its message and its details.
func TestTasksUser_ErrorMapping(t *testing.T) {
	cases := []struct {
		name    string
		err     *tasks.Error
		status  int
		details map[string]any
	}{
		{"invalid_timing", &tasks.Error{Class: tasks.ClassInvalid, Code: tasks.ErrCodeInvalidTiming, Message: "bad"}, http.StatusBadRequest, nil},
		{"invalid_params", &tasks.Error{Class: tasks.ClassInvalid, Code: tasks.ErrCodeInvalidParams, Message: "bad"}, http.StatusBadRequest, nil},
		{"invalid_request", &tasks.Error{Class: tasks.ClassInvalid, Code: tasks.ErrCodeInvalidRequest, Message: "bad"}, http.StatusBadRequest, nil},
		{"run_at_in_past", &tasks.Error{Class: tasks.ClassInvalid, Code: tasks.ErrCodeOncePast, Message: "past"}, http.StatusBadRequest, nil},
		{"unknown_task", &tasks.Error{Class: tasks.ClassNotFound, Code: tasks.ErrCodeUnknownTask}, http.StatusNotFound, nil},
		{"not_found", &tasks.Error{Class: tasks.ClassNotFound, Code: tasks.ErrCodeNotFound}, http.StatusNotFound, nil},
		{"schedule_limit", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeScheduleLimit, Message: "limit",
			Details: map[string]any{"limit": tasks.UserScheduleLimit}}, http.StatusConflict, map[string]any{"limit": float64(10)}},
		{"event_schedule_exists", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeEventScheduleExists, Message: "exists"}, http.StatusConflict, nil},
		{"disabled", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeDisabled, Message: "off"}, http.StatusConflict, nil},
		{"task_disabled", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeTaskDisabled, Message: "off"}, http.StatusConflict, nil},
		{"retired", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeRetired, Message: "retired"}, http.StatusConflict, nil},
		{"not_running", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeNotRunning, Message: "done"}, http.StatusConflict, nil},
		{"not_cancellable", &tasks.Error{Class: tasks.ClassConflict, Code: tasks.ErrCodeNotCancellable, Message: "no"}, http.StatusConflict, nil},
		{"rate_limited", &tasks.Error{Class: tasks.ClassTooManyRequests, Code: tasks.ErrCodeTooSoon, Message: "soon"}, http.StatusTooManyRequests, nil},
		{"schedule_kind_not_offered", &tasks.Error{Class: tasks.ClassUnprocessable, Code: tasks.ErrCodeKindNotOffered, Message: "kind"}, http.StatusUnprocessableEntity, nil},
		{"interval_below_minimum", &tasks.Error{Class: tasks.ClassUnprocessable, Code: tasks.ErrCodeIntervalBelowMinimum, Message: "often",
			Details: map[string]any{"min_interval_s": int64(604800)}}, http.StatusUnprocessableEntity, map[string]any{"min_interval_s": float64(604800)}},
		{"once_too_close", &tasks.Error{Class: tasks.ClassUnprocessable, Code: tasks.ErrCodeOnceTooClose, Message: "close",
			Details: map[string]any{"min_gap_s": int64(151200), "conflict": "pending_once"}}, http.StatusUnprocessableEntity,
			map[string]any{"min_gap_s": float64(151200), "conflict": "pending_once"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, rt := range tasksUserRoutes {
				if rt.path == "/api/v1/tasks" {
					continue // the catalogue cannot fail
				}
				fake := &fakeTasksUser{err: tc.err}
				h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)
				rec := doTasksUser(t, h, rt.method, rt.path, rt.body)
				if rec.Code != tc.status {
					t.Errorf("%s %s: status %d, want %d", rt.method, rt.path, rec.Code, tc.status)
					continue
				}
				body := decodeTasksUserError(t, rec)
				if body.Error != tc.err.Code || body.Message != tc.err.Message {
					t.Errorf("%s %s: body %s", rt.method, rt.path, rec.Body.String())
				}
				if len(body.Details) != len(tc.details) {
					t.Errorf("%s %s: details %v, want %v", rt.method, rt.path, body.Details, tc.details)
				}
				for k, v := range tc.details {
					if body.Details[k] != v {
						t.Errorf("%s %s: details[%s] = %v, want %v", rt.method, rt.path, k, body.Details[k], v)
					}
				}
				if tc.details == nil && strings.Contains(rec.Body.String(), `"details"`) {
					t.Errorf("%s %s: unexpected details in %s", rt.method, rt.path, rec.Body.String())
				}
			}
		})
	}
}

// A path id that is not a UUID is not found, without asking the service.
func TestTasksUser_MalformedIDIsNotFound(t *testing.T) {
	fake := &fakeTasksUser{}
	h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodPatch, "/api/v1/task-schedules/not-a-uuid", `{"enabled":false}`},
		{http.MethodDelete, "/api/v1/task-schedules/not-a-uuid", ""},
		{http.MethodDelete, "/api/v1/task-schedules/preview", ""},
		{http.MethodPost, "/api/v1/task-schedules/not-a-uuid/run-now", ""},
		{http.MethodPost, "/api/v1/task-runs/job-1/cancel", ""},
	} {
		rec := doTasksUser(t, h, rt.method, rt.path, rt.body)
		if rec.Code != http.StatusNotFound || decodeTasksUserError(t, rec).Error != tasks.ErrCodeNotFound {
			t.Errorf("%s %s: %d %s", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
	if fake.calls != 0 {
		t.Fatalf("service called %d times for malformed ids", fake.calls)
	}
}

func TestTasksUser_InvalidBodies(t *testing.T) {
	fake := &fakeTasksUser{}
	h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/task-schedules", `{"task_key":"x","timing":{"kind":"once"},"user_id":"` + tasksUserTestRunID + `"}`},
		{http.MethodPost, "/api/v1/task-schedules", `{"task_key":"x","timing":{"kind":"once","bogus":1}}`},
		{http.MethodPost, "/api/v1/task-schedules", ``},
		{http.MethodPost, "/api/v1/task-schedules", `{"task_key":"x"} {}`},
		{http.MethodPatch, "/api/v1/task-schedules/" + tasksUserTestScheduleID, `{"enabled":false,"scope":"system"}`},
		{http.MethodPost, "/api/v1/task-schedules/preview", `{"timing":{"kind":"once"},"zone":"UTC"}`},
	} {
		rec := doTasksUser(t, h, rt.method, rt.path, rt.body)
		if rec.Code != http.StatusBadRequest || decodeTasksUserError(t, rec).Error != tasks.ErrCodeInvalidRequest {
			t.Errorf("%s %s %q: %d %s", rt.method, rt.path, rt.body, rec.Code, rec.Body.String())
		}
	}
	if fake.calls != 0 {
		t.Fatalf("service called %d times for invalid bodies", fake.calls)
	}

	big := `{"task_key":"` + strings.Repeat("a", tasksAdminMaxBody) + `"}`
	rec := doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", big)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("big body: status %d, want 413", rec.Code)
	}
}

func TestTasksUser_WithoutUserIsUnauthorized(t *testing.T) {
	fake := &fakeTasksUser{}
	h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, "")
	for _, rt := range tasksUserRoutes {
		rec := doTasksUser(t, h, rt.method, rt.path, rt.body)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status %d, want 401", rt.method, rt.path, rec.Code)
		}
	}
	if fake.calls != 0 {
		t.Fatalf("service called %d times without a user", fake.calls)
	}
}

func TestTasksUser_EngineUnavailable(t *testing.T) {
	if tasks.Default() != nil {
		t.Skip("a process-wide engine is set")
	}
	h := tasksUserTestRouter(&TasksUserHandler{}, tasksUserTestUserID)
	for _, rt := range tasksUserRoutes {
		rec := doTasksUser(t, h, rt.method, rt.path, rt.body)
		if rec.Code != http.StatusServiceUnavailable || decodeTasksUserError(t, rec).Error != tasksErrEngineUnavailable {
			t.Errorf("%s %s: %d %s", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}

func TestTasksUser_UntypedErrorIs500(t *testing.T) {
	fake := &fakeTasksUser{err: errors.New("connection reset by 10.0.0.1")}
	h := tasksUserTestRouter(&TasksUserHandler{Service: fake}, tasksUserTestUserID)
	rec := doTasksUser(t, h, http.MethodGet, "/api/v1/task-schedules", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "connection reset") {
		t.Fatalf("internal error leaked: %s", rec.Body.String())
	}
}
