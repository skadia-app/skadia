package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// newTasksAdminTestEngine builds an engine on the test database with one
// test-only cluster task; it is never started, so nothing runs. Cleanup
// removes the schedules and jobs of the task.
func newTasksAdminTestEngine(t *testing.T) (*tasks.Engine, string) {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	pool := testdb.Open(t)
	prefix := "handlertest" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	key := prefix + ".noop"
	cat := tasks.NewCatalog()
	cat.Register(tasks.Definition{Key: key, MaxRuntime: time.Minute,
		Run: func(context.Context, tasks.RunContext) error { return nil }})
	e, err := tasks.New(pool, tasks.Config{
		WorkerID:    prefix,
		Hostname:    "test-host",
		DatabaseURL: dsn,
		Catalog:     cat,
		Settings:    settings.NewStoreForTest(map[string]string{}),
		Metrics:     observability.NewTaskMetrics(prometheus.NewRegistry()),
	}, tasks.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE task_key = $1`, key)
		_, _ = pool.Exec(ctx, `DELETE FROM task_schedules WHERE task_key = $1`, key)
	})
	return e, key
}

func TestTasksAdminDB_ScheduleLifecycle(t *testing.T) {
	e, key := newTasksAdminTestEngine(t)
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: e}, true)

	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/tasks", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"key":"`+key+`"`) {
		t.Fatalf("tasks: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-schedules",
		`{"task_key":"`+key+`","label":"Smoke","params":{},"timing":{"kind":"interval","interval_seconds":86400}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var s tasks.Schedule
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || s.ID == "" || s.TaskKey != key || s.NextRunAt == nil {
		t.Fatalf("create body %s", rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-schedules",
		`{"task_key":"`+key+`.missing","params":{},"timing":{"kind":"interval","interval_seconds":86400}}`)
	if rec.Code != http.StatusNotFound || tasksErrorCode(t, rec) != tasks.ErrCodeUnknownTask {
		t.Fatalf("unknown task: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPatch, "/api/v1/admin/task-schedules/"+s.ID, `{"enabled":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-schedules/"+s.ID+"/run-now", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"status":"requested"`) {
		t.Fatalf("run-now disabled: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-schedules/preview",
		`{"timing":{"kind":"interval","interval_seconds":3600}}`)
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), "T") < 3 {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-runs?task_key="+key+"&include_hidden=true", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("runs: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-runs/"+uuid.NewString()+"/cancel", "")
	if rec.Code != http.StatusNotFound || tasksErrorCode(t, rec) != tasks.ErrCodeNotFound {
		t.Fatalf("cancel unknown: %d %s", rec.Code, rec.Body.String())
	}

	rec = doTasksAdmin(t, h, http.MethodDelete, "/api/v1/admin/task-schedules/"+s.ID, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksAdmin(t, h, http.MethodDelete, "/api/v1/admin/task-schedules/"+s.ID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: %d %s", rec.Code, rec.Body.String())
	}
}

// An event schedule runs when its event arrives: run-now answers 409
// run_now_not_offered on the admin path too.
func TestTasksAdminDB_RunNowRefusedOnEventSchedule(t *testing.T) {
	e, key := newTasksAdminTestEngine(t)
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: e}, true)
	var id string
	if err := testdb.Open(t).QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, kind, event_key)
		VALUES ($1, 'system', 'event', $1 || '.changed') RETURNING id::text`, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	rec := doTasksAdmin(t, h, http.MethodPost, "/api/v1/admin/task-schedules/"+id+"/run-now", "")
	if rec.Code != http.StatusConflict || tasksErrorCode(t, rec) != tasks.ErrCodeRunNowNotOffered {
		t.Fatalf("run-now on an event schedule: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksAdminDB_ScopeAndOwner(t *testing.T) {
	e, key := newTasksAdminTestEngine(t)
	pool := testdb.Open(t)
	ctx := context.Background()
	h := tasksAdminTestRouter(&TasksAdminHandler{Service: e}, true)

	userID := uuid.NewString()
	username := "owner" + strings.ReplaceAll(userID[:8], "-", "")
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, display_name) VALUES ($1::uuid, $2, 'Test Owner')`,
		userID, username); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, userID)
	})
	var scheduleID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO task_schedules (task_key, scope, user_id, kind, run_at, next_run_at)
		VALUES ($1, 'user', $2::uuid, 'once', now() + interval '1 day', now() + interval '1 day')
		RETURNING id::text`, key, userID).Scan(&scheduleID); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{userID, tasks.SystemUserID} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO background_jobs (user_id, job_type, task_key, status, triggered_by, finished_at)
			VALUES ($1, 'handlertest', $2, 'completed', 'manual', now())`, uid, key); err != nil {
			t.Fatal(err)
		}
	}

	type owner struct {
		ID          string  `json:"id"`
		Username    string  `json:"username"`
		DisplayName *string `json:"display_name"`
	}
	var runs []struct {
		Owner *owner `json:"owner"`
	}
	get := func(path string, out any) {
		t.Helper()
		rec := doTasksAdmin(t, h, http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}

	get("/api/v1/admin/task-runs?task_key="+key, &runs)
	if len(runs) != 1 || runs[0].Owner != nil {
		t.Fatalf("default scope must list the system run only, got %+v", runs)
	}
	runs = nil
	get("/api/v1/admin/task-runs?scope=system&task_key="+key, &runs)
	if len(runs) != 1 || runs[0].Owner != nil {
		t.Fatalf("scope=system: %+v", runs)
	}
	runs = nil
	get("/api/v1/admin/task-runs?scope=user&task_key="+key, &runs)
	if len(runs) != 1 || runs[0].Owner == nil || runs[0].Owner.ID != userID ||
		runs[0].Owner.Username != username || runs[0].Owner.DisplayName == nil || *runs[0].Owner.DisplayName != "Test Owner" {
		t.Fatalf("scope=user: %+v", runs)
	}

	var scheds []struct {
		ID    string `json:"id"`
		Owner *owner `json:"owner"`
	}
	get("/api/v1/admin/task-schedules?scope=user", &scheds)
	found := false
	for _, s := range scheds {
		if s.ID == scheduleID {
			found = true
			if s.Owner == nil || s.Owner.ID != userID || s.Owner.Username != username {
				t.Errorf("schedule owner %+v", s.Owner)
			}
		}
	}
	if !found {
		t.Fatalf("user schedule %s not listed", scheduleID)
	}
}

func TestTasksAdminDB_DBJobs(t *testing.T) {
	pool := testdb.Open(t)
	var present bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('timescaledb_information.jobs') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	h := tasksAdminTestRouter(&TasksAdminHandler{DBJobs: &database.DB{Pool: pool}}, true)
	rec := doTasksAdmin(t, h, http.MethodGet, "/api/v1/admin/task-db-jobs", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var jobs []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &jobs); err != nil {
		t.Fatal(err)
	}
	if present && len(jobs) == 0 {
		t.Fatal("expected the built-in database jobs")
	}
	if !present && len(jobs) != 0 {
		t.Fatalf("expected an empty list, got %d", len(jobs))
	}
}
