package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// tasksUserTestEnv is an engine on the test database with one user task
// shaped like the bulk recompute and one system task; the engine is never
// started, so nothing runs.
type tasksUserTestEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	engine  *tasks.Engine
	prefix  string
	userKey string
	sysKey  string
	event   string
}

func newTasksUserTestEnv(t *testing.T) *tasksUserTestEnv {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	pool := testdb.Open(t)
	prefix := "handlerusertest" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	env := &tasksUserTestEnv{t: t, pool: pool, prefix: prefix,
		userKey: prefix + ".recompute", sysKey: prefix + ".sys", event: prefix + ".changed"}
	noop := func(context.Context, tasks.RunContext) error { return nil }
	cat := tasks.NewCatalog()
	cat.Register(tasks.Definition{Key: env.userKey, Run: noop, MaxRuntime: time.Minute,
		Scope: tasks.ScopeUser, UserSchedulable: true, Resource: tasks.ResourceUserBulk,
		MinInterval: 7 * 24 * time.Hour, EventMinInterval: 24 * time.Hour,
		ScheduleKinds: []string{tasks.KindOnce, tasks.KindCalendar, tasks.KindManual}, EventKeys: []string{env.event}})
	cat.Register(tasks.Definition{Key: env.sysKey, Run: noop, MaxRuntime: time.Minute})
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
	env.engine = e
	t.Cleanup(func() {
		ctx := context.Background()
		like := prefix + "%"
		_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE task_key LIKE $1`, like)
		_, _ = pool.Exec(ctx, `DELETE FROM task_schedules WHERE task_key LIKE $1`, like)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE username LIKE $1`, like)
	})
	return env
}

// addUser inserts a synthetic user with zone tz; the cleanup of the env
// removes it.
func (env *tasksUserTestEnv) addUser(tz string) string {
	env.t.Helper()
	id := uuid.NewString()
	name := env.prefix + "_" + id[:8]
	if _, err := env.pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, timezone)
		VALUES ($1, $2, $3, true, 'test', $4)`, id, name, name+"@example.com", tz); err != nil {
		env.t.Fatalf("insert user: %v", err)
	}
	return id
}

// insertRun inserts a running, cancellable engine run of taskKey for
// userID, owned by the env's worker; scheduleID may be "".
func (env *tasksUserTestEnv) insertRun(userID, taskKey, scheduleID string) string {
	env.t.Helper()
	ctx := context.Background()
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		env.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.worker_id', $1, true)`, env.prefix); err != nil {
		env.t.Fatal(err)
	}
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, cancellable)
		VALUES ($1, $2, 'running', $2, NULLIF($3, '')::uuid, 'schedule', 1, true) RETURNING id::text`,
		userID, taskKey, scheduleID).Scan(&id); err != nil {
		env.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		env.t.Fatal(err)
	}
	return id
}

// as returns the user API router for userID.
func (env *tasksUserTestEnv) as(userID string) http.Handler {
	return tasksUserTestRouter(&TasksUserHandler{Service: env.engine}, userID)
}

func (env *tasksUserTestEnv) createWeekly(h http.Handler) tasks.Schedule {
	env.t.Helper()
	rec := doTasksUser(env.t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.userKey+`","params":{},"timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`)
	if rec.Code != http.StatusCreated {
		env.t.Fatalf("create weekly: %d %s", rec.Code, rec.Body.String())
	}
	var s tasks.Schedule
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || s.ID == "" {
		env.t.Fatalf("create body %s", rec.Body.String())
	}
	return s
}

func wantTasksUserError(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) tasksUserErrorBody {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s: %d %s, want %d %s", what, rec.Code, rec.Body.String(), status, code)
	}
	body := decodeTasksUserError(t, rec)
	if body.Error != code {
		t.Fatalf("%s: %s, want %s", what, rec.Body.String(), code)
	}
	return body
}

func onceBody(key string, at time.Time) string {
	return `{"task_key":"` + key + `","timing":{"kind":"once","run_at":"` + at.UTC().Format(time.RFC3339) + `"}}`
}

// Every endpoint keeps users apart: schedules and runs of another user and
// of the system are not found, lists show only the caller's own rows.
func TestTasksUserDB_OwnerIsolation(t *testing.T) {
	env := newTasksUserTestEnv(t)
	ctx := context.Background()
	u1, u2 := env.addUser("UTC"), env.addUser("UTC")
	h1, h2 := env.as(u1), env.as(u2)

	for _, h := range []http.Handler{h1, h2} {
		rec := doTasksUser(t, h, http.MethodGet, "/api/v1/tasks", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"key":"`+env.userKey+`"`) ||
			strings.Contains(rec.Body.String(), env.sysKey) {
			t.Fatalf("tasks: %d %s", rec.Code, rec.Body.String())
		}
	}

	own := env.createWeekly(h1)
	if own.Owner == nil || own.Owner.ID != u1 {
		t.Fatalf("owner of the new schedule = %+v", own.Owner)
	}
	sys, err := env.engine.CreateSchedule(ctx, tasks.CreateScheduleInput{TaskKey: env.sysKey,
		Timing: tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: 86400}})
	if err != nil {
		t.Fatal(err)
	}
	u1Run := env.insertRun(u1, env.userKey, own.ID)
	sysRun := env.insertRun(tasks.SystemUserID, env.sysKey, sys.ID)

	// u2 reaches neither u1's nor the system's rows.
	for _, id := range []string{own.ID, sys.ID, uuid.NewString()} {
		rec := doTasksUser(t, h2, http.MethodPatch, "/api/v1/task-schedules/"+id, `{"enabled":false}`)
		wantTasksUserError(t, "patch "+id, rec, http.StatusNotFound, tasks.ErrCodeNotFound)
		rec = doTasksUser(t, h2, http.MethodDelete, "/api/v1/task-schedules/"+id, "")
		wantTasksUserError(t, "delete "+id, rec, http.StatusNotFound, tasks.ErrCodeNotFound)
		rec = doTasksUser(t, h2, http.MethodPost, "/api/v1/task-schedules/"+id+"/run-now", "")
		wantTasksUserError(t, "run-now "+id, rec, http.StatusNotFound, tasks.ErrCodeNotFound)
	}
	for _, id := range []string{u1Run, sysRun, uuid.NewString()} {
		rec := doTasksUser(t, h2, http.MethodPost, "/api/v1/task-runs/"+id+"/cancel", "")
		wantTasksUserError(t, "cancel "+id, rec, http.StatusNotFound, tasks.ErrCodeNotFound)
	}
	// The system's schedules and runs are not the user's either.
	rec := doTasksUser(t, h1, http.MethodPost, "/api/v1/task-runs/"+sysRun+"/cancel", "")
	wantTasksUserError(t, "u1 cancels the system run", rec, http.StatusNotFound, tasks.ErrCodeNotFound)
	rec = doTasksUser(t, h1, http.MethodPatch, "/api/v1/task-schedules/"+sys.ID, `{"enabled":false}`)
	wantTasksUserError(t, "u1 patches the system schedule", rec, http.StatusNotFound, tasks.ErrCodeNotFound)
	rec = doTasksUser(t, h1, http.MethodDelete, "/api/v1/task-schedules/"+sys.ID, "")
	wantTasksUserError(t, "u1 deletes the system schedule", rec, http.StatusNotFound, tasks.ErrCodeNotFound)
	rec = doTasksUser(t, h1, http.MethodPost, "/api/v1/task-schedules/"+sys.ID+"/run-now", "")
	wantTasksUserError(t, "u1 runs the system schedule", rec, http.StatusNotFound, tasks.ErrCodeNotFound)

	for _, path := range []string{"/api/v1/task-schedules", "/api/v1/task-runs", "/api/v1/task-runs?schedule_id=" + own.ID} {
		rec := doTasksUser(t, h2, http.MethodGet, path, "")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("u2 %s: %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// u1's rows are untouched and listed for u1 only.
	rec = doTasksUser(t, h1, http.MethodGet, "/api/v1/task-schedules", "")
	var schedules []tasks.Schedule
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &schedules) != nil ||
		len(schedules) != 1 || schedules[0].ID != own.ID || !schedules[0].Enabled {
		t.Fatalf("u1 schedules: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksUser(t, h1, http.MethodGet, "/api/v1/task-runs", "")
	var runs []tasks.Run
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &runs) != nil ||
		len(runs) != 1 || runs[0].ID != u1Run || runs[0].Owner == nil || runs[0].Owner.ID != u1 {
		t.Fatalf("u1 runs: %d %s", rec.Code, rec.Body.String())
	}

	// The owner may act on its own rows.
	rec = doTasksUser(t, h1, http.MethodPost, "/api/v1/task-runs/"+u1Run+"/cancel", "")
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"status":"cancel_requested"}` {
		t.Fatalf("u1 cancels its run: %d %s", rec.Code, rec.Body.String())
	}
	var requested bool
	if err := env.pool.QueryRow(ctx, `SELECT cancel_requested_at IS NOT NULL FROM background_jobs WHERE id = $1::uuid`,
		u1Run).Scan(&requested); err != nil || !requested {
		t.Fatalf("cancel of u1's run not recorded: %v %v", requested, err)
	}
	rec = doTasksUser(t, h1, http.MethodPost, "/api/v1/task-schedules/"+own.ID+"/run-now", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("u1 runs its schedule now: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksUser(t, h1, http.MethodPatch, "/api/v1/task-schedules/"+own.ID, `{"label":"Weekly"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"label":"Weekly"`) {
		t.Fatalf("u1 patches its schedule: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksUser(t, h1, http.MethodDelete, "/api/v1/task-schedules/"+own.ID, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("u1 deletes its schedule: %d %s", rec.Code, rec.Body.String())
	}

	// The system rows are still there.
	var sysEnabled bool
	if err := env.pool.QueryRow(ctx, `SELECT enabled FROM task_schedules WHERE id = $1::uuid`, sys.ID).Scan(&sysEnabled); err != nil || !sysEnabled {
		t.Fatalf("system schedule changed: enabled=%v %v", sysEnabled, err)
	}
	var sysCancel bool
	if err := env.pool.QueryRow(ctx, `SELECT cancel_requested_at IS NOT NULL FROM background_jobs WHERE id = $1::uuid`,
		sysRun).Scan(&sysCancel); err != nil || sysCancel {
		t.Fatalf("system run cancelled: %v %v", sysCancel, err)
	}
}

// The limits of user schedules reach the client with their status, code
// and details.
func TestTasksUserDB_Limits(t *testing.T) {
	env := newTasksUserTestEnv(t)
	ctx := context.Background()

	full := env.as(env.addUser("UTC"))
	for range tasks.UserScheduleLimit {
		env.createWeekly(full)
	}
	rec := doTasksUser(t, full, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.userKey+`","timing":{"kind":"calendar","frequency":"monthly","day":1,"time":"03:00"}}`)
	body := wantTasksUserError(t, "eleventh schedule", rec, http.StatusConflict, tasks.ErrCodeScheduleLimit)
	if body.Details["limit"] != float64(tasks.UserScheduleLimit) {
		t.Fatalf("limit details: %s", rec.Body.String())
	}

	uid := env.addUser("UTC")
	h := env.as(uid)
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.userKey+`","timing":{"kind":"calendar","frequency":"daily","time":"03:00"}}`)
	body = wantTasksUserError(t, "daily", rec, http.StatusUnprocessableEntity, tasks.ErrCodeIntervalBelowMinimum)
	if body.Details["min_interval_s"] != float64(7*24*3600) {
		t.Fatalf("min interval details: %s", rec.Body.String())
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", onceBody(env.userKey, time.Now().Add(-time.Hour)))
	wantTasksUserError(t, "once in the past", rec, http.StatusBadRequest, tasks.ErrCodeOncePast)

	planned := time.Now().Add(72 * time.Hour)
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", onceBody(env.userKey, planned))
	if rec.Code != http.StatusCreated {
		t.Fatalf("once: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", onceBody(env.userKey, planned.Add(time.Hour)))
	body = wantTasksUserError(t, "once next to a planned once", rec, http.StatusUnprocessableEntity, tasks.ErrCodeOnceTooClose)
	if body.Details["min_gap_s"] != float64(42*3600) || body.Details["conflict"] != "pending_once" {
		t.Fatalf("pending once details: %s", rec.Body.String())
	}
	env.insertRun(uid, env.userKey, "")
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", onceBody(env.userKey, time.Now().Add(2*time.Hour)))
	body = wantTasksUserError(t, "once next to the last run", rec, http.StatusUnprocessableEntity, tasks.ErrCodeOnceTooClose)
	if body.Details["min_gap_s"] != float64(42*3600) || body.Details["conflict"] != "last_run" {
		t.Fatalf("last run details: %s", rec.Body.String())
	}

	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.userKey+`","timing":{"kind":"interval","interval_seconds":864000}}`)
	wantTasksUserError(t, "interval", rec, http.StatusUnprocessableEntity, tasks.ErrCodeKindNotOffered)
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.sysKey+`","timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`)
	wantTasksUserError(t, "system task", rec, http.StatusNotFound, tasks.ErrCodeUnknownTask)

	eventBody := `{"task_key":"` + env.userKey + `","timing":{"kind":"event","event_key":"` + env.event + `"}}`
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", eventBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("event schedule: %d %s", rec.Code, rec.Body.String())
	}
	var eventSchedule tasks.Schedule
	if err := json.Unmarshal(rec.Body.Bytes(), &eventSchedule); err != nil {
		t.Fatal(err)
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/"+eventSchedule.ID+"/run-now", "")
	wantTasksUserError(t, "run-now on the event schedule", rec, http.StatusConflict, tasks.ErrCodeRunNowNotOffered)
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules", eventBody)
	wantTasksUserError(t, "second event schedule", rec, http.StatusConflict, tasks.ErrCodeEventScheduleExists)
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.userKey+`","timing":{"kind":"event","event_key":"`+env.prefix+`.other"}}`)
	wantTasksUserError(t, "unknown event", rec, http.StatusBadRequest, tasks.ErrCodeInvalidTiming)

	weekly := env.createWeekly(h)
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = now() WHERE id = $1::uuid`, weekly.ID); err != nil {
		t.Fatal(err)
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/"+weekly.ID+"/run-now", "")
	wantTasksUserError(t, "run-now right after a run", rec, http.StatusTooManyRequests, tasks.ErrCodeTooSoon)
	rec = doTasksUser(t, h, http.MethodPatch, "/api/v1/task-schedules/"+weekly.ID,
		`{"timing":{"kind":"calendar","frequency":"daily","time":"03:00"}}`)
	wantTasksUserError(t, "patch to daily", rec, http.StatusUnprocessableEntity, tasks.ErrCodeIntervalBelowMinimum)
	rec = doTasksUser(t, h, http.MethodPatch, "/api/v1/task-schedules/"+weekly.ID, `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/"+weekly.ID+"/run-now", "")
	wantTasksUserError(t, "run-now too soon while disabled", rec, http.StatusTooManyRequests, tasks.ErrCodeTooSoon)
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = NULL WHERE id = $1::uuid`, weekly.ID); err != nil {
		t.Fatal(err)
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/"+weekly.ID+"/run-now", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run-now disabled: %d %s", rec.Code, rec.Body.String())
	}
}

// The preview reads a calendar timing without a zone in the caller's zone.
func TestTasksUserDB_PreviewUsesCallerZone(t *testing.T) {
	env := newTasksUserTestEnv(t)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skipf("zone data: %v", err)
	}
	h := env.as(env.addUser("Europe/Berlin"))
	rec := doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/preview",
		`{"timing":{"kind":"calendar","frequency":"weekly","weekday":1,"time":"03:00"}}`)
	var body struct {
		NextRuns []time.Time `json:"next_runs"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body.NextRuns) != 3 {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	for _, at := range body.NextRuns {
		if local := at.In(berlin); local.Hour() != 3 || local.Weekday() != time.Monday {
			t.Fatalf("next run %s is %s in the user's zone, want Monday 03:00", at, local)
		}
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/preview", `{"timing":{"kind":"calendar","frequency":"yearly"}}`)
	wantTasksUserError(t, "invalid timing", rec, http.StatusBadRequest, tasks.ErrCodeInvalidTiming)
}

// A manual schedule is created without a next time, previews no run times
// and is listed with kind manual; GET /tasks offers the kind.
func TestTasksUserDB_ManualSchedule(t *testing.T) {
	env := newTasksUserTestEnv(t)
	h := env.as(env.addUser("UTC"))
	rec := doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules/preview", `{"timing":{"kind":"manual"}}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"next_runs":[]}` {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTasksUser(t, h, http.MethodPost, "/api/v1/task-schedules",
		`{"task_key":"`+env.userKey+`","params":{},"timing":{"kind":"manual","interval_seconds":600}}`)
	var s tasks.Schedule
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &s) != nil {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if s.Timing != (tasks.Timing{Kind: tasks.KindManual}) || s.NextRunAt != nil || !s.Enabled {
		t.Fatalf("created = %+v", s)
	}
	rec = doTasksUser(t, h, http.MethodGet, "/api/v1/tasks", "")
	var list []tasks.UserTaskInfo
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
		t.Fatalf("tasks: %d %s", rec.Code, rec.Body.String())
	}
	found := false
	for _, ti := range list {
		if ti.Key == env.userKey {
			found = slices.Contains(ti.ScheduleKinds, tasks.KindManual)
		}
	}
	if !found {
		t.Fatalf("tasks do not offer manual: %s", rec.Body.String())
	}
}
