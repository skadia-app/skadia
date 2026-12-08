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
	if rec.Code != http.StatusConflict || tasksErrorCode(t, rec) != tasks.ErrCodeDisabled {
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
