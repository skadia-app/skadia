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

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const (
	tasksTestAdminID    = "00000000-0000-4000-8000-0000000000a1"
	tasksTestScheduleID = "11111111-1111-4111-8111-111111111111"
	tasksTestRunID      = "22222222-2222-4222-8222-222222222222"
)

// fakeTasksAdmin records the calls of the handler and returns err (when
// set) from every fallible method.
type fakeTasksAdmin struct {
	err error

	scope      string
	create     tasks.CreateScheduleInput
	patchID    string
	patch      tasks.PatchScheduleInput
	deleteID   string
	runNowID   string
	runNowBy   string
	preview    tasks.Timing
	filter     tasks.RunFilter
	cancelID   string
	settingsIn tasks.SettingsInput
	settingsBy string
}

func (f *fakeTasksAdmin) ListTasks() []tasks.TaskInfo {
	return []tasks.TaskInfo{{Key: "osm.update", Scope: tasks.ScopeSystem, Requests: []string{}, ParamFields: []tasks.ParamField{}}}
}

func (f *fakeTasksAdmin) ListSchedules(_ context.Context, scope string) ([]tasks.Schedule, error) {
	f.scope = scope
	if f.err != nil {
		return nil, f.err
	}
	return []tasks.Schedule{{ID: tasksTestScheduleID, TaskKey: "osm.update"}}, nil
}

func (f *fakeTasksAdmin) CreateSchedule(_ context.Context, in tasks.CreateScheduleInput) (tasks.Schedule, error) {
	f.create = in
	if f.err != nil {
		return tasks.Schedule{}, f.err
	}
	return tasks.Schedule{ID: tasksTestScheduleID, TaskKey: in.TaskKey}, nil
}

func (f *fakeTasksAdmin) PatchSchedule(_ context.Context, id string, in tasks.PatchScheduleInput) (tasks.Schedule, error) {
	f.patchID, f.patch = id, in
	if f.err != nil {
		return tasks.Schedule{}, f.err
	}
	return tasks.Schedule{ID: id, TaskKey: "osm.update"}, nil
}

func (f *fakeTasksAdmin) DeleteSchedule(_ context.Context, id string) error {
	f.deleteID = id
	return f.err
}

func (f *fakeTasksAdmin) AdminRunNow(_ context.Context, id, adminID string) (tasks.RequestResult, error) {
	f.runNowID, f.runNowBy = id, adminID
	if f.err != nil {
		return tasks.RequestResult{}, f.err
	}
	return tasks.RequestResult{Status: tasks.StatusQueuedAfterCurrent}, nil
}

func (f *fakeTasksAdmin) PreviewTiming(t tasks.Timing) ([]time.Time, error) {
	f.preview = t
	if f.err != nil {
		return nil, f.err
	}
	base := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC)
	return []time.Time{base, base.Add(24 * time.Hour), base.Add(48 * time.Hour)}, nil
}

func (f *fakeTasksAdmin) ListRuns(_ context.Context, rf tasks.RunFilter) ([]tasks.Run, error) {
	f.filter = rf
	if f.err != nil {
		return nil, f.err
	}
	return []tasks.Run{}, nil
}

func (f *fakeTasksAdmin) CancelRun(_ context.Context, id string) error {
	f.cancelID = id
	return f.err
}

func (f *fakeTasksAdmin) ListWorkers(context.Context) ([]tasks.Worker, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []tasks.Worker{{WorkerID: "w1", Volumes: []string{}}}, nil
}

func (f *fakeTasksAdmin) GetSettings() tasks.Settings {
	return tasks.Settings{Timezone: "UTC", MaintenanceWindow: settings.MaintenanceWindow{Start: "01:00", End: "05:00"}}
}

func (f *fakeTasksAdmin) PutSettings(_ context.Context, in tasks.SettingsInput, adminID string) (tasks.Settings, error) {
	f.settingsIn, f.settingsBy = in, adminID
	if f.err != nil {
		return tasks.Settings{}, f.err
	}
	return f.GetSettings(), nil
}

// tasksAdminTestRouter mounts the admin job routes the way the live router
// does: under /api/v1/admin behind RequireAdmin.
func tasksAdminTestRouter(ta *TasksAdminHandler, isAdmin bool) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(withUserAndAdmin(req.Context(), tasksTestAdminID, isAdmin)))
		})
	})
	r.Route("/api/v1/admin", func(r chi.Router) {
		r.Use(middleware.RequireAdmin())
		ta.Routes(r)
	})
	return r
}

func doTasksAdmin(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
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

func tasksErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

func engineErr(class tasks.ErrorClass, code string) error {
	return &tasks.Error{Class: class, Code: code, Message: "test"}
}

func TestTasksAdmin_NonAdminForbidden(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, false)
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/admin/tasks"},
		{http.MethodGet, "/api/v1/admin/task-schedules"},
		{http.MethodPost, "/api/v1/admin/task-schedules"},
		{http.MethodPost, "/api/v1/admin/task-schedules/preview"},
		{http.MethodPatch, "/api/v1/admin/task-schedules/" + tasksTestScheduleID},
		{http.MethodDelete, "/api/v1/admin/task-schedules/" + tasksTestScheduleID},
		{http.MethodPost, "/api/v1/admin/task-schedules/" + tasksTestScheduleID + "/run-now"},
		{http.MethodGet, "/api/v1/admin/task-runs"},
		{http.MethodPost, "/api/v1/admin/task-runs/" + tasksTestRunID + "/cancel"},
		{http.MethodGet, "/api/v1/admin/task-db-jobs"},
		{http.MethodGet, "/api/v1/admin/task-workers"},
		{http.MethodGet, "/api/v1/admin/task-settings"},
		{http.MethodPut, "/api/v1/admin/task-settings"},
	}
	for _, rt := range routes {
		rec := doTasksAdmin(t, h, rt.method, rt.path, "{}")
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: status %d, want 403", rt.method, rt.path, rec.Code)
		}
	}
	if fake.cancelID != "" || fake.runNowID != "" || fake.deleteID != "" {
		t.Fatal("engine was called for a non-admin request")
	}
}

func TestTasksAdmin_EngineUnavailable(t *testing.T) {
	if tasks.Default() != nil {
		t.Skip("a process-wide engine is set")
	}
	h := tasksAdminTestRouter(&TasksAdminHandler{}, true)
	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/tasks", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	if code := tasksErrorCode(t, rec); code != "engine_unavailable" {
		t.Fatalf("code %q, want engine_unavailable", code)
	}
}

func TestTasksAdmin_ListTasksAndSchedules(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)

	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/tasks", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"key":"osm.update"`) {
		t.Fatalf("tasks: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-schedules?scope=user", "")
	if rec.Code != http.StatusOK || fake.scope != "user" {
		t.Fatalf("schedules: %d scope=%q", rec.Code, fake.scope)
	}

	fake.err = engineErr(tasks.ClassInvalid, tasks.ErrCodeInvalidRequest)
	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-schedules?scope=bogus", "")
	if rec.Code != http.StatusBadRequest || tasksErrorCode(t, rec) != tasks.ErrCodeInvalidRequest {
		t.Fatalf("bad scope: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksAdmin_CreateSchedule(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	const path = "/api/v1/admin/task-schedules"

	rec := doTasksAdmin(t, h, http.MethodPost, path,
		`{"task_key":"osm.update","label":"Nightly","params":{"mode":"ask"},"timing":{"kind":"calendar","frequency":"daily","time":"03:00"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if fake.create.TaskKey != "osm.update" || fake.create.Timing.Frequency != "daily" ||
		fake.create.Label == nil || *fake.create.Label != "Nightly" || string(fake.create.Params) != `{"mode":"ask"}` {
		t.Fatalf("create input not passed through: %+v", fake.create)
	}

	cases := []struct {
		name, body string
		err        error
		status     int
		code       string
	}{
		{"unknown field", `{"task_key":"x","timing":{"kind":"interval"},"extra":1}`, nil, http.StatusBadRequest, tasks.ErrCodeInvalidRequest},
		{"unknown timing field", `{"task_key":"x","timing":{"kind":"interval","bogus":1}}`, nil, http.StatusBadRequest, tasks.ErrCodeInvalidRequest},
		{"empty body", ``, nil, http.StatusBadRequest, tasks.ErrCodeInvalidRequest},
		{"trailing data", `{"task_key":"x"} {}`, nil, http.StatusBadRequest, tasks.ErrCodeInvalidRequest},
		{"unknown task", `{"task_key":"x","timing":{"kind":"interval"}}`, engineErr(tasks.ClassNotFound, tasks.ErrCodeUnknownTask), http.StatusNotFound, tasks.ErrCodeUnknownTask},
		{"invalid timing", `{"task_key":"x","timing":{"kind":"interval"}}`, engineErr(tasks.ClassInvalid, tasks.ErrCodeInvalidTiming), http.StatusBadRequest, tasks.ErrCodeInvalidTiming},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake.err = tc.err
			rec := doTasksAdmin(t, h, http.MethodPost, path, tc.body)
			if rec.Code != tc.status || tasksErrorCode(t, rec) != tc.code {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), tc.status, tc.code)
			}
		})
	}
}

func TestTasksAdmin_PatchAndDeleteSchedule(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	path := "/api/v1/admin/task-schedules/" + tasksTestScheduleID

	rec := doTasksAdmin(t, h, http.MethodPatch, path, `{"enabled":false}`)
	if rec.Code != http.StatusOK || fake.patchID != tasksTestScheduleID || fake.patch.Enabled == nil || *fake.patch.Enabled {
		t.Fatalf("patch: %d %+v", rec.Code, fake.patch)
	}

	rec = doTasksAdmin(t, h, http.MethodPatch, "/api/v1/admin/task-schedules/not-a-uuid", `{"enabled":false}`)
	if rec.Code != http.StatusNotFound || tasksErrorCode(t, rec) != tasks.ErrCodeNotFound {
		t.Fatalf("patch bad id: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPatch, path, `{"enabled":false,"owner":"x"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("patch unknown field: %d", rec.Code)
	}

	fake.err = engineErr(tasks.ClassConflict, tasks.ErrCodeTimingLocked)
	rec = doTasksAdmin(t, h, http.MethodPatch, path, `{"timing":{"kind":"interval","interval_seconds":3600}}`)
	if rec.Code != http.StatusConflict || tasksErrorCode(t, rec) != tasks.ErrCodeTimingLocked {
		t.Fatalf("patch locked: %d %s", rec.Code, rec.Body.String())
	}

	fake.err = nil
	rec = doTasksAdmin(t, h, http.MethodDelete, path, "")
	if rec.Code != http.StatusNoContent || fake.deleteID != tasksTestScheduleID {
		t.Fatalf("delete: %d", rec.Code)
	}

	fake.err = engineErr(tasks.ClassConflict, tasks.ErrCodeBuiltin)
	rec = doTasksAdmin(t, h, http.MethodDelete, path, "")
	if rec.Code != http.StatusConflict || tasksErrorCode(t, rec) != tasks.ErrCodeBuiltin {
		t.Fatalf("delete builtin: %d %s", rec.Code, rec.Body.String())
	}

	fake.deleteID = ""
	rec = doTasksAdmin(t, h, http.MethodDelete, "/api/v1/admin/task-schedules/preview", "")
	if rec.Code != http.StatusNotFound || fake.deleteID != "" {
		t.Fatalf("delete non-uuid: %d", rec.Code)
	}
}

func TestTasksAdmin_RunNow(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	path := "/api/v1/admin/task-schedules/" + tasksTestScheduleID + "/run-now"

	rec := doTasksAdmin(t, h, http.MethodPost, path, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run-now: %d %s", rec.Code, rec.Body.String())
	}
	if fake.runNowID != tasksTestScheduleID || fake.runNowBy != tasksTestAdminID {
		t.Fatalf("run-now passed id=%q by=%q", fake.runNowID, fake.runNowBy)
	}
	var res tasks.RequestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Status != tasks.StatusQueuedAfterCurrent {
		t.Fatalf("run-now body %s", rec.Body.String())
	}

	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{engineErr(tasks.ClassConflict, tasks.ErrCodeDisabled), http.StatusConflict, tasks.ErrCodeDisabled},
		{engineErr(tasks.ClassTooManyRequests, tasks.ErrCodeTooSoon), http.StatusTooManyRequests, tasks.ErrCodeTooSoon},
		{engineErr(tasks.ClassNotFound, tasks.ErrCodeNotFound), http.StatusNotFound, tasks.ErrCodeNotFound},
	} {
		fake.err = tc.err
		rec := doTasksAdmin(t, h, http.MethodPost, path, "")
		if rec.Code != tc.status || tasksErrorCode(t, rec) != tc.code {
			t.Errorf("run-now %s: got %d %s", tc.code, rec.Code, rec.Body.String())
		}
	}
}

func TestTasksAdmin_Preview(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	const path = "/api/v1/admin/task-schedules/preview"

	rec := doTasksAdmin(t, h, http.MethodPost, path, `{"timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		NextRuns []time.Time `json:"next_runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.NextRuns) != 3 {
		t.Fatalf("preview body %s", rec.Body.String())
	}
	if fake.preview.Weekday != 1 || fake.preview.Frequency != "weekly" {
		t.Fatalf("preview timing not passed: %+v", fake.preview)
	}

	fake.err = engineErr(tasks.ClassInvalid, tasks.ErrCodeInvalidTiming)
	rec = doTasksAdmin(t, h, http.MethodPost, path, `{"timing":{"kind":"calendar"}}`)
	if rec.Code != http.StatusBadRequest || tasksErrorCode(t, rec) != tasks.ErrCodeInvalidTiming {
		t.Fatalf("preview invalid: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksAdmin_ListRunsQuery(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	cursor := "2026-01-05T03:00:00.123456Z," + tasksTestRunID

	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs?task_key=osm.update&schedule_id="+tasksTestScheduleID+
		"&status=failed&include_hidden=true&limit=25&before="+strings.ReplaceAll(cursor, ":", "%3A"), "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("runs: %d %s", rec.Code, rec.Body.String())
	}
	// A schedule's runs are listed whoever owns the schedule.
	want := tasks.RunFilter{TaskKey: "osm.update", ScheduleID: tasksTestScheduleID, Status: "failed",
		IncludeHidden: true, Limit: 25, Before: cursor}
	if fake.filter != want {
		t.Fatalf("filter %+v, want %+v", fake.filter, want)
	}
	for scope, wantScope := range map[string]string{"system": tasks.ScopeSystem, "user": tasks.ScopeUser} {
		rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs?schedule_id="+tasksTestScheduleID+"&scope="+scope, "")
		if rec.Code != http.StatusOK || fake.filter.Scope != wantScope || fake.filter.ScheduleID != tasksTestScheduleID {
			t.Fatalf("schedule_id with scope=%s: %d %+v", scope, rec.Code, fake.filter)
		}
	}

	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs", "")
	if rec.Code != http.StatusOK || fake.filter != (tasks.RunFilter{Scope: tasks.ScopeSystem}) {
		t.Fatalf("runs default: %d %+v", rec.Code, fake.filter)
	}

	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs?scope=user", "")
	if rec.Code != http.StatusOK || fake.filter.Scope != tasks.ScopeUser {
		t.Fatalf("runs scope=user: %d %+v", rec.Code, fake.filter)
	}

	for _, q := range []string{"limit=abc", "limit=0", "include_hidden=maybe", "scope=all"} {
		rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs?"+q, "")
		if rec.Code != http.StatusBadRequest || tasksErrorCode(t, rec) != tasks.ErrCodeInvalidRequest {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body.String())
		}
	}

	fake.err = engineErr(tasks.ClassInvalid, tasks.ErrCodeInvalidRequest)
	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs?before=garbage", "")
	if rec.Code != http.StatusBadRequest || fake.filter.Before != "garbage" {
		t.Fatalf("bad cursor: %d before=%q", rec.Code, fake.filter.Before)
	}
}

func TestTasksAdmin_Cancel(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)

	for _, path := range []string{
		"/api/v1/admin/task-runs/" + tasksTestRunID + "/cancel",
	} {
		fake.err, fake.cancelID = nil, ""
		rec := doTasksAdmin(t, h, http.MethodPost, path, "")
		if rec.Code != http.StatusAccepted || fake.cancelID != tasksTestRunID {
			t.Fatalf("%s: %d cancelID=%q", path, rec.Code, fake.cancelID)
		}

		for _, code := range []string{tasks.ErrCodeNotRunning, tasks.ErrCodeNotCancellable} {
			fake.err = engineErr(tasks.ClassConflict, code)
			rec = doTasksAdmin(t, h, http.MethodPost, path, "")
			if rec.Code != http.StatusConflict || tasksErrorCode(t, rec) != code {
				t.Errorf("%s %s: %d %s", path, code, rec.Code, rec.Body.String())
			}
		}
	}

	fake.err, fake.cancelID = nil, ""
	rec := doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-runs/job-1/cancel", "")
	if rec.Code != http.StatusNotFound || fake.cancelID != "" {
		t.Fatalf("non-uuid id: %d", rec.Code)
	}
}

func TestTasksAdmin_WorkersAndSettings(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)

	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-workers", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"worker_id":"w1"`) {
		t.Fatalf("workers: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-settings", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"tasks.timezone":"UTC"`) {
		t.Fatalf("get settings: %d %s", rec.Code, rec.Body.String())
	}

	body := `{"tasks.timezone":"Europe/Berlin","tasks.maintenance_window":{"enabled":true,"start":"01:00","end":"05:00"},` +
		`"tasks.min_free_disk_gb":20,"tasks.database_on_data_volume":true,"tasks.geodata_max_runtime_hours":12}`
	rec = doTasksAdmin(t, h, http.MethodPut, "/api/v1/admin/task-settings", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("put settings: %d %s", rec.Code, rec.Body.String())
	}
	in := fake.settingsIn
	if fake.settingsBy != tasksTestAdminID || in.Timezone == nil || *in.Timezone != "Europe/Berlin" ||
		in.MaintenanceWindow == nil || !in.MaintenanceWindow.Enabled || in.MinFreeDiskGB == nil || *in.MinFreeDiskGB != 20 ||
		in.GeodataMaxRuntimeHours == nil || *in.GeodataMaxRuntimeHours != 12 {
		t.Fatalf("settings input not passed through: by=%q %+v", fake.settingsBy, in)
	}

	rec = doTasksAdmin(t, h, http.MethodPut, "/api/v1/admin/task-settings", `{"tasks.unknown":1}`)
	if rec.Code != http.StatusBadRequest || tasksErrorCode(t, rec) != tasks.ErrCodeInvalidRequest {
		t.Fatalf("put unknown key: %d %s", rec.Code, rec.Body.String())
	}

	fake.err = engineErr(tasks.ClassInvalid, tasks.ErrCodeInvalidSettings)
	rec = doTasksAdmin(t, h, http.MethodPut, "/api/v1/admin/task-settings", body)
	if rec.Code != http.StatusBadRequest || tasksErrorCode(t, rec) != tasks.ErrCodeInvalidSettings {
		t.Fatalf("put invalid: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksAdmin_UntypedErrorIs500(t *testing.T) {
	fake := &fakeTasksAdmin{err: errors.New("connection reset")}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-workers", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "connection reset") {
		t.Fatalf("internal error leaked: %s", rec.Body.String())
	}
}

func TestTasksAdmin_BodyTooLarge(t *testing.T) {
	fake := &fakeTasksAdmin{}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	big := `{"task_key":"` + strings.Repeat("a", tasksAdminMaxBody) + `"}`
	rec := doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-schedules", big)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
}

// fakeDBJobs returns fixed database jobs or an error.
type fakeDBJobs struct {
	jobs []database.TimescaleJob
	err  error
}

func (f fakeDBJobs) ListTimescaleJobs(context.Context) ([]database.TimescaleJob, error) {
	return f.jobs, f.err
}

func TestTasksAdmin_DBJobs(t *testing.T) {
	status := "Success"
	ht := "activity_streams"
	h := tasksAdminTestRouter(&TasksAdminHandler{DBJobs: fakeDBJobs{jobs: []database.TimescaleJob{{
		JobID: 1001, Name: "Columnstore Policy [1001]", ScheduleIntervalS: 43200, LastRunStatus: &status,
		TotalFailures: 2, ProcName: "policy_compression", HypertableName: &ht,
	}}}}, true)
	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-db-jobs", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("body %s", rec.Body.String())
	}
	for _, k := range []string{"job_id", "name", "schedule_interval_s", "next_start", "last_run_started_at",
		"last_run_status", "total_failures", "proc_name", "hypertable_name"} {
		if _, ok := got[0][k]; !ok {
			t.Errorf("missing field %q in %s", k, rec.Body.String())
		}
	}
	if got[0]["name"] != "Columnstore Policy [1001]" || got[0]["schedule_interval_s"] != float64(43200) {
		t.Errorf("unexpected values %v", got[0])
	}

	h = tasksAdminTestRouter(&TasksAdminHandler{DBJobs: fakeDBJobs{}}, true)
	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-db-jobs", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty: %d %s", rec.Code, rec.Body.String())
	}

	// A failed read (e.g. a renamed view column) is an empty overview.
	h = tasksAdminTestRouter(&TasksAdminHandler{DBJobs: fakeDBJobs{err: errors.New(`column j.application_name does not exist`)}}, true)
	for range 2 {
		rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-db-jobs", "")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("read error: %d %s", rec.Code, rec.Body.String())
		}
	}

	h = tasksAdminTestRouter(&TasksAdminHandler{}, true)
	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-db-jobs", "")
	if rec.Code != http.StatusServiceUnavailable || tasksErrorCode(t, rec) != tasksErrDBJobsUnavailable {
		t.Fatalf("unwired: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksAdmin_ErrorDetailsPassedThrough(t *testing.T) {
	fake := &fakeTasksAdmin{err: &tasks.Error{Class: tasks.ClassInvalid, Code: "interval_below_minimum",
		Details: map[string]any{"min_interval_s": int64(604800)}}}
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: fake}, true)
	rec := doTasksAdmin(t, h, http.MethodPatch, "/api/v1/admin/task-schedules/"+tasksTestScheduleID, `{"enabled":true}`)
	if !strings.Contains(rec.Body.String(), `"min_interval_s":604800`) {
		t.Fatalf("details missing: %d %s", rec.Code, rec.Body.String())
	}
}
