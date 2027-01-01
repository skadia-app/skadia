package tasks

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// addUser inserts a synthetic user (zone tz) and removes it after the test,
// together with its schedules.
func (env *engineTestEnv) addUser(tz string) string {
	env.t.Helper()
	id := uuid.NewString()
	if _, err := env.pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, timezone)
		VALUES ($1, $2, $3, true, 'test', $4)`,
		id, env.prefix+"_"+id[:8], env.prefix+"_"+id[:8]+"@example.com", tz); err != nil {
		env.t.Fatalf("insert user: %v", err)
	}
	env.t.Cleanup(func() {
		ctx := context.Background()
		_, _ = env.pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1`, id)
		_, _ = env.pool.Exec(ctx, `DELETE FROM users WHERE id = $1::uuid`, id)
	})
	return id
}

// registerUserTask adds a user-scope task shaped like the bulk recompute:
// once and calendar schedules, a seven-day minimum, one event key.
func (env *engineTestEnv) registerUserTask(name string, run func(ctx context.Context, rc RunContext) error, mut ...func(*Definition)) *Definition {
	return env.register(name, run, append([]func(*Definition){func(d *Definition) {
		d.Scope = ScopeUser
		d.UserSchedulable = true
		d.Resource = ResourceUserBulk
		d.MinInterval = 7 * 24 * time.Hour
		d.EventMinInterval = 24 * time.Hour
		d.ScheduleKinds = []string{KindOnce, KindCalendar}
		d.EventKeys = []string{env.key("changed")}
	}}, mut...)...)
}

func weekly() Timing {
	return Timing{Kind: KindCalendar, Frequency: FreqWeekly, Weekday: 1, Time: "03:00"}
}

func errCode(err error) string {
	if te, ok := AsError(err); ok {
		return te.Code
	}
	if err != nil {
		return "untyped: " + err.Error()
	}
	return ""
}

func wantCode(t *testing.T, what string, err error, code string, status int) {
	t.Helper()
	te, ok := AsError(err)
	if !ok || te.Code != code || te.HTTPStatus() != status {
		t.Fatalf("%s: %v, want %d %s", what, err, status, code)
	}
}

// wantError is wantCode that also returns the matched error for further checks.
func wantError(t *testing.T, what string, err error, code string, status int) *Error {
	t.Helper()
	wantCode(t, what, err, code, status)
	te, _ := AsError(err)
	return te
}

func noop(context.Context, RunContext) error { return nil }

// Every user method treats schedules and runs of other users and of the
// system as not found.
func TestUserService_OwnerIsolation(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("iso", noop)
	sys := env.register("sys", noop)
	a := env.engine("a")
	ctx := context.Background()
	u1, u2 := env.addUser("UTC"), env.addUser("UTC")

	own, err := a.CreateUserSchedule(ctx, u1, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil {
		t.Fatal(err)
	}
	if own.OwnerUserID == nil || *own.OwnerUserID != u1 || own.Owner == nil || own.Owner.ID != u1 ||
		own.Owner.Username != env.prefix+"_"+u1[:8] {
		t.Fatalf("owner of the new schedule = %+v / %+v", own.OwnerUserID, own.Owner)
	}
	sysID := env.insertSchedule(sys.Key, Timing{}, nil)
	u1Run := env.insertEngineRun(a.WorkerID(), def.Key, own.ID)
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET user_id = $2 WHERE id = $1::uuid`, u1Run, u1); err != nil {
		t.Fatal(err)
	}
	sysRun := env.insertEngineRun(a.WorkerID(), sys.Key, sysID)
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'failed' WHERE id = ANY($1::uuid[])`,
			[]string{u1Run, sysRun})
	})

	for _, id := range []string{own.ID, sysID, uuid.NewString(), "not-a-uuid"} {
		if _, err := a.GetUserSchedule(ctx, u2, id); errCode(err) != ErrCodeNotFound {
			t.Errorf("get %s = %v", id, err)
		}
		f := false
		if _, err := a.PatchUserSchedule(ctx, u2, id, PatchScheduleInput{Enabled: &f}); errCode(err) != ErrCodeNotFound {
			t.Errorf("patch %s = %v", id, err)
		}
		if err := a.DeleteUserSchedule(ctx, u2, id); errCode(err) != ErrCodeNotFound {
			t.Errorf("delete %s = %v", id, err)
		}
		if _, err := a.UserRunNow(ctx, u2, id); errCode(err) != ErrCodeNotFound {
			t.Errorf("run now %s = %v", id, err)
		}
	}
	for _, id := range []string{u1Run, sysRun} {
		if err := a.CancelUserRun(ctx, u2, id); errCode(err) != ErrCodeNotFound {
			t.Errorf("cancel %s = %v", id, err)
		}
	}
	if err := a.CancelUserRun(ctx, SystemUserID, sysRun); errCode(err) != ErrCodeNotFound {
		t.Errorf("cancel as system = %v", err)
	}
	if list, err := a.ListUserSchedules(ctx, u2); err != nil || len(list) != 0 {
		t.Errorf("u2 schedules = %+v %v", list, err)
	}
	if runs, err := a.ListUserRuns(ctx, u2, RunFilter{}); err != nil || len(runs) != 0 {
		t.Errorf("u2 runs = %+v %v", runs, err)
	}
	runs, err := a.ListUserRuns(ctx, u1, RunFilter{})
	if err != nil || len(runs) != 1 || runs[0].ID != u1Run || runs[0].Owner == nil || runs[0].Owner.ID != u1 {
		t.Fatalf("u1 runs = %+v %v", runs, err)
	}
	if list, err := a.ListUserSchedules(ctx, u1); err != nil || len(list) != 1 || list[0].ID != own.ID {
		t.Fatalf("u1 schedules = %+v %v", list, err)
	}

	// The owner cancels its own run; foreign and system rows stay untouched.
	if err := a.CancelUserRun(ctx, u1, u1Run); err != nil {
		t.Fatalf("own cancel = %v", err)
	}
	for id, want := range map[string]bool{u1Run: true, sysRun: false} {
		var requested bool
		if err := env.pool.QueryRow(ctx, `SELECT cancel_requested_at IS NOT NULL FROM background_jobs WHERE id = $1::uuid`, id).Scan(&requested); err != nil {
			t.Fatal(err)
		}
		if requested != want {
			t.Errorf("cancel requested on %s = %v, want %v", id, requested, want)
		}
	}
	if err := a.DeleteUserSchedule(ctx, u1, own.ID); err != nil {
		t.Fatalf("own delete = %v", err)
	}
}

// The owner may cancel a cancellable job a handler started for it, not
// only engine runs.
func TestUserService_OwnerCancelsLegacyJob(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a")
	ctx := context.Background()
	u1, u2 := env.addUser("UTC"), env.addUser("UTC")
	job := env.insertStampedJob(a.WorkerID(), env.key("legacy"), true)
	locked := env.insertStampedJob(a.WorkerID(), env.key("legacy_locked"), false)
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET user_id = $2 WHERE id = ANY($1::uuid[])`, []string{job, locked}, u1); err != nil {
		t.Fatal(err)
	}
	if err := a.CancelUserRun(ctx, u2, job); errCode(err) != ErrCodeNotFound {
		t.Fatalf("foreign cancel = %v", err)
	}
	if err := a.CancelUserRun(ctx, u1, job); err != nil {
		t.Fatalf("own cancel = %v", err)
	}
	wantCode(t, "not cancellable", a.CancelUserRun(ctx, u1, locked), ErrCodeNotCancellable, http.StatusConflict)
}

// Ten schedules per user; disabled once schedules, the schedule of a direct
// start and event schedules do not count.
func TestUserService_ScheduleLimit(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("limit", noop)
	other := env.registerUserTask("limit2", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false // nothing is claimed
	ctx := context.Background()
	u := env.addUser("UTC")

	// Not counted: a finished once, a direct start, an event schedule.
	at := time.Now().Add(30 * 24 * time.Hour)
	once, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: &at}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET enabled = false, next_run_at = NULL, last_run_at = now() - interval '30 days'
		WHERE id = $1::uuid`, once.ID); err != nil {
		t.Fatal(err)
	}
	if res, err := a.StartUserRun(ctx, u, def.Key, nil); err != nil || res.Status != StatusRequested {
		t.Fatalf("start = %+v %v", res, err)
	}
	if _, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key,
		Timing: Timing{Kind: KindEvent, EventKey: env.key("changed")}}); err != nil {
		t.Fatal(err)
	}
	var tenth Schedule
	for i := range UserScheduleLimit {
		key := def.Key
		if i%2 == 1 {
			key = other.Key
		}
		s, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: key, Timing: weekly()})
		if err != nil {
			t.Fatalf("schedule %d: %v", i+1, err)
		}
		tenth = s
	}
	te := wantError(t, "eleventh", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
		return err
	}(), ErrCodeScheduleLimit, http.StatusConflict)
	if te.Details["limit"] != UserScheduleLimit {
		t.Fatalf("details = %v", te.Details)
	}

	// Enabling the finished once again would make it the eleventh.
	tr := true
	later := time.Now().Add(60 * 24 * time.Hour)
	wantCode(t, "enable once", func() error {
		_, err := a.PatchUserSchedule(ctx, u, once.ID, PatchScheduleInput{Enabled: &tr, Timing: &Timing{Kind: KindOnce, RunAt: &later}})
		return err
	}(), ErrCodeScheduleLimit, http.StatusConflict)
	// A disabled calendar schedule still counts; deleting one frees a place.
	f := false
	if _, err := a.PatchUserSchedule(ctx, u, tenth.ID, PatchScheduleInput{Enabled: &f}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "eleventh after disabling", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
		return err
	}(), ErrCodeScheduleLimit, http.StatusConflict)
	if err := a.DeleteUserSchedule(ctx, u, tenth.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PatchUserSchedule(ctx, u, once.ID, PatchScheduleInput{Enabled: &tr, Timing: &Timing{Kind: KindOnce, RunAt: &later}}); err != nil {
		t.Fatalf("enable once after delete: %v", err)
	}
}

// Concurrent creates through two pools never pass the limit together. A
// share lock on the table holds both inserts back until both requests have
// counted (without the per-user lock) or one waits for the other (with it).
func TestUserService_ConcurrentCreatesRespectLimit(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("race", noop)
	a := env.engine("a")
	b, err := New(testdb.OpenOwn(t), Config{WorkerID: env.prefix + "-b", Catalog: env.cat, Settings: env.set}, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u := env.addUser("UTC")
	for i := range UserScheduleLimit - 1 {
		if _, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()}); err != nil {
			t.Fatalf("schedule %d: %v", i+1, err)
		}
	}
	h := env.beginHolder()
	h.exec(t, `LOCK TABLE task_schedules IN SHARE MODE`)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, e := range []*Engine{a.Engine, b} {
		wg.Go(func() {
			_, errs[i] = e.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
		})
	}
	waitFor(t, "both creates waiting", func() bool {
		var n int
		_ = env.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`).Scan(&n)
		return n >= 2
	})
	if err := h.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errCode(err) == ErrCodeScheduleLimit:
			refused++
		default:
			t.Errorf("create: %v", err)
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("created %d, refused %d; want one each", ok, refused)
	}
}

// Timing rules of user schedules: offered kinds, MinInterval, once in the
// future and spaced from the last run and other pending once schedules,
// and the user's zone as default.
func TestUserService_TimingRules(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("timing", noop)
	sysOnly := env.register("sysonly", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("Europe/Berlin")

	if _, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: sysOnly.Key, Timing: weekly()}); errCode(err) != ErrCodeUnknownTask {
		t.Fatalf("system task = %v", err)
	}
	if _, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: env.key("missing"), Timing: weekly()}); errCode(err) != ErrCodeUnknownTask {
		t.Fatalf("unknown task = %v", err)
	}
	te := wantError(t, "daily", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key,
			Timing: Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00"}})
		return err
	}(), ErrCodeIntervalBelowMinimum, http.StatusUnprocessableEntity)
	if te.Details["min_interval_s"] != int64(7*24*3600) {
		t.Fatalf("details = %v", te.Details)
	}
	wantCode(t, "interval", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindInterval, IntervalSeconds: 30 * 24 * 3600}})
		return err
	}(), ErrCodeKindNotOffered, http.StatusUnprocessableEntity)
	everyWeek, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key,
		Timing: Timing{Kind: KindCalendar, Frequency: FreqDaily, Every: 7, Time: "03:00"}})
	if err != nil {
		t.Fatalf("every seven days: %v", err)
	}
	s, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil {
		t.Fatal(err)
	}
	if s.Timing.Timezone != "Europe/Berlin" || everyWeek.Timing.Timezone != "Europe/Berlin" {
		t.Fatalf("zone = %q / %q, want the user's", s.Timing.Timezone, everyWeek.Timing.Timezone)
	}
	wantCode(t, "patch to daily", func() error {
		_, err := a.PatchUserSchedule(ctx, u, s.ID, PatchScheduleInput{Timing: &Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00"}})
		return err
	}(), ErrCodeIntervalBelowMinimum, http.StatusUnprocessableEntity)
	runs, err := a.PreviewUserTiming(ctx, u, Timing{Kind: KindCalendar, Frequency: FreqWeekly, Weekday: 1, Time: "03:00"})
	if err != nil || len(runs) != 3 {
		t.Fatalf("preview = %v %v", runs, err)
	}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	if l := runs[0].In(berlin); l.Hour() != 3 || l.Weekday() != time.Monday {
		t.Fatalf("preview not in the user's zone: %v", runs[0])
	}

	past := time.Now().Add(-time.Minute)
	wantCode(t, "once in the past", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: &past}})
		return err
	}(), ErrCodeOncePast, http.StatusBadRequest)

	// The last run started now: a once within 42 h of it is too close.
	run := env.insertEngineRun(a.WorkerID(), def.Key, s.ID)
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET user_id = $2, status = 'completed' WHERE id = $1::uuid`, run, u); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(41 * time.Hour)
	te = wantError(t, "once after the last run", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: &soon}})
		return err
	}(), ErrCodeOnceTooClose, http.StatusUnprocessableEntity)
	if te.Details["conflict"] != "last_run" || te.Details["min_gap_s"] != int64(42*3600) {
		t.Fatalf("details = %v", te.Details)
	}
	first := time.Now().Add(10 * 24 * time.Hour)
	o1, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: &first}})
	if err != nil {
		t.Fatal(err)
	}
	near := first.Add(-41 * time.Hour)
	te = wantError(t, "once near another", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: &near}})
		return err
	}(), ErrCodeOnceTooClose, http.StatusUnprocessableEntity)
	if te.Details["conflict"] != "pending_once" {
		t.Fatalf("details = %v", te.Details)
	}
	// Moving the once itself is not a conflict with itself.
	moved := first.Add(time.Hour)
	if _, err := a.PatchUserSchedule(ctx, u, o1.ID, PatchScheduleInput{Timing: &Timing{Kind: KindOnce, RunAt: &moved}}); err != nil {
		t.Fatalf("move once: %v", err)
	}
	far := first.Add(44 * time.Hour)
	if _, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: &far}}); err != nil {
		t.Fatalf("once far enough: %v", err)
	}
}

// Event schedules: only for the task's event keys, one per user, task and
// key; their timing cannot change; disabling drops a pending payload, also
// when an admin disables them.
func TestUserService_EventSchedules(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("event", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("UTC")

	wantCode(t, "other event", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindEvent, EventKey: "other.event"}})
		return err
	}(), ErrCodeInvalidTiming, http.StatusBadRequest)
	ev, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindEvent, EventKey: env.key("changed")}})
	if err != nil {
		t.Fatal(err)
	}
	if ev.NextRunAt != nil || ev.Timing.Kind != KindEvent || !ev.Enabled {
		t.Fatalf("event schedule = %+v", ev)
	}
	wantCode(t, "second event schedule", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindEvent, EventKey: env.key("changed")}})
		return err
	}(), ErrCodeEventScheduleExists, http.StatusConflict)
	wantCode(t, "event to calendar", func() error {
		_, err := a.PatchUserSchedule(ctx, u, ev.ID, PatchScheduleInput{Timing: &Timing{Kind: KindCalendar, Frequency: FreqWeekly, Weekday: 1, Time: "03:00"}})
		return err
	}(), ErrCodeInvalidTiming, http.StatusBadRequest)

	setPending := func() {
		t.Helper()
		if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET pending_event = '{"bboxes":[[1,2,3,4]]}', next_run_at = now() + interval '10 minutes'
			WHERE id = $1::uuid`, ev.ID); err != nil {
			t.Fatal(err)
		}
	}
	f, tr := false, true
	setPending()
	if _, err := a.PatchUserSchedule(ctx, u, ev.ID, PatchScheduleInput{Enabled: &f}); err != nil {
		t.Fatal(err)
	}
	if s := env.schedule(ev.ID); s.PendingEvent != nil || s.NextRunAt != nil {
		t.Fatalf("after disabling: pending %s next %v", s.PendingEvent, s.NextRunAt)
	}
	got, err := a.PatchUserSchedule(ctx, u, ev.ID, PatchScheduleInput{Enabled: &tr})
	if err != nil || !got.Enabled || got.NextRunAt != nil {
		t.Fatalf("enable = %+v %v", got, err)
	}
	setPending()
	if _, err := a.PatchSchedule(ctx, ev.ID, PatchScheduleInput{Enabled: &f}); err != nil {
		t.Fatalf("admin disable: %v", err)
	}
	if s := env.schedule(ev.ID); s.PendingEvent != nil || s.Enabled {
		t.Fatalf("after the admin disabled it: pending %s enabled %v", s.PendingEvent, s.Enabled)
	}
	for _, ti := range a.ListUserTasks() {
		if ti.Key == def.Key {
			if !slices.Equal(ti.EventKeys, []string{env.key("changed")}) || ti.EventMinIntervalS != 86400 ||
				ti.MinIntervalS != 7*86400 || !slices.Equal(ti.ScheduleKinds, []string{KindOnce, KindCalendar}) || !ti.Enabled {
				t.Fatalf("user task = %+v", ti)
			}
		}
	}
}

// Run-now is not offered on event schedules, neither to the owner nor to
// an admin: they run when their event arrives. A refused run-now leaves the
// schedule as it was.
func TestUserService_RunNowRefusedOnEventSchedules(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("evrunnow", noop)
	sys := env.register("evrunnow_system", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("UTC")
	ev, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindEvent, EventKey: env.key("changed")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, pending := range []bool{false, true} {
		if pending {
			if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET pending_event = '{"bboxes":[[1,2,3,4]]}',
				next_run_at = now() + interval '10 minutes', next_trigger = 'event' WHERE id = $1::uuid`, ev.ID); err != nil {
				t.Fatal(err)
			}
		}
		before := env.schedule(ev.ID)
		wantCode(t, "owner run now on an event schedule", func() error { _, err := a.UserRunNow(ctx, u, ev.ID); return err }(),
			ErrCodeRunNowNotOffered, http.StatusConflict)
		after := env.schedule(ev.ID)
		if !equalTimePtr(before.NextRunAt, after.NextRunAt) || !equalStringPtr(before.NextTrigger, after.NextTrigger) {
			t.Fatalf("pending=%v: schedule changed: next %v → %v, trigger %v → %v", pending,
				before.NextRunAt, after.NextRunAt, before.NextTrigger, after.NextTrigger)
		}
	}
	// The admin may not run a user's schedule at all.
	if _, err := a.AdminRunNow(ctx, ev.ID, ""); errCode(err) != ErrCodeUserScope {
		t.Fatalf("admin run now on a user event schedule: %v", err)
	}
	// A system event schedule is refused on the admin path.
	sysEv := env.insertSchedule(sys.Key, Timing{Kind: KindEvent, EventKey: env.key("changed")}, nil)
	wantCode(t, "admin run now on an event schedule", func() error { _, err := a.AdminRunNow(ctx, sysEv, ""); return err }(),
		ErrCodeRunNowNotOffered, http.StatusConflict)
	if s := env.schedule(sysEv); s.NextRunAt != nil || s.NextTrigger != nil {
		t.Fatalf("system event schedule changed: next %v trigger %v", s.NextRunAt, s.NextTrigger)
	}
}

func equalTimePtr(a, b *time.Time) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && a.Equal(*b))
}

func equalStringPtr(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// Run-now of a user schedule is refused within MinInterval/4 of its last
// start; the admin may only disable a user schedule.
func TestUserService_RunNowAndAdminRules(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("runnow", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("UTC")
	s, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = now() - interval '1 hour' WHERE id = $1::uuid`, s.ID); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "run now too soon", func() error { _, err := a.UserRunNow(ctx, u, s.ID); return err }(), ErrCodeTooSoon, http.StatusTooManyRequests)
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = now() - interval '43 hours' WHERE id = $1::uuid`, s.ID); err != nil {
		t.Fatal(err)
	}
	res, err := a.UserRunNow(ctx, u, s.ID)
	if err != nil || res.Status != StatusRequested {
		t.Fatalf("run now = %+v %v", res, err)
	}
	if got := env.schedule(s.ID); got.NextTrigger == nil || *got.NextTrigger != TriggerManual || got.RequestedBy == nil || *got.RequestedBy != u {
		t.Fatalf("schedule after run now = %+v", got)
	}

	label := "x"
	tr, f := true, false
	for name, in := range map[string]PatchScheduleInput{
		"label": {Label: &label}, "params": {Params: []byte(`{}`)}, "timing": {Timing: new(weekly())}, "enable": {Enabled: &tr},
	} {
		if _, err := a.PatchSchedule(ctx, s.ID, in); errCode(err) != ErrCodeUserScope {
			t.Errorf("admin patch %s = %v", name, err)
		}
	}
	if _, err := a.PatchSchedule(ctx, s.ID, PatchScheduleInput{Enabled: &f}); err != nil {
		t.Fatalf("admin disable = %v", err)
	}
	if err := a.DeleteSchedule(ctx, s.ID); errCode(err) != ErrCodeUserScope {
		t.Fatalf("admin delete = %v", err)
	}
	if _, err := a.AdminRunNow(ctx, s.ID, ""); errCode(err) != ErrCodeUserScope {
		t.Fatalf("admin run now = %v", err)
	}
	wantCode(t, "owner run now on a disabled schedule", func() error { _, err := a.UserRunNow(ctx, u, s.ID); return err }(),
		ErrCodeDisabled, http.StatusConflict)

	list, err := a.ListSchedules(ctx, ScopeUser)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range list {
		if x.ID == s.ID {
			found = x.Owner != nil && x.Owner.ID == u && !x.Enabled
		}
	}
	if !found {
		t.Fatal("admin list misses the user schedule with its owner")
	}
}

// A direct start creates one hidden once schedule; a second start while it
// waits or runs answers already_running; a start while its run waits for a
// retry starts it again now.
func TestUserService_StartUserRun(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	fail := make(chan bool, 4)
	def := env.registerUserTask("start", func(ctx context.Context, rc RunContext) error {
		if err := b.run(ctx, rc); err != nil {
			return err
		}
		if <-fail {
			return errors.New("broken")
		}
		return nil
	}, func(d *Definition) { d.Retry = []time.Duration{time.Hour} })
	a := env.engine("a")
	ctx := context.Background()
	u := env.addUser("UTC")

	first, err := a.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["geo"]}`))
	if err != nil || first.Status != StatusRequested || first.ScheduleID == "" || first.JobID != "" {
		t.Fatalf("start = %+v %v", first, err)
	}
	s := env.schedule(first.ScheduleID)
	if !s.Interactive || s.Timing.Kind != KindOnce || s.NextRunAt == nil || s.NextTrigger == nil || *s.NextTrigger != TriggerManual {
		t.Fatalf("direct start schedule = %+v", s)
	}
	if list, _ := a.ListUserSchedules(ctx, u); len(list) != 0 {
		t.Fatalf("direct start listed: %+v", list)
	}
	if got, err := a.GetUserSchedule(ctx, u, first.ScheduleID); err != nil || !got.Interactive {
		t.Fatalf("get direct start = %+v %v", got, err)
	}
	if _, err := a.PatchUserSchedule(ctx, u, first.ScheduleID, PatchScheduleInput{Label: new("x")}); errCode(err) != ErrCodeNotFound {
		t.Fatalf("patch direct start = %v", err)
	}
	waiting, err := a.StartUserRun(ctx, u, def.Key, nil)
	if err != nil || waiting.Status != StatusAlreadyRunning || waiting.ScheduleID != first.ScheduleID || waiting.JobID != "" {
		t.Fatalf("second start while waiting = %+v %v", waiting, err)
	}

	a.claimPass(ctx)
	jobID := b.waitStart(t)
	running, err := a.StartUserRun(ctx, u, def.Key, nil)
	if err != nil || running.Status != StatusAlreadyRunning || running.JobID != jobID || running.ScheduleID != first.ScheduleID {
		t.Fatalf("start while running = %+v %v", running, err)
	}

	// The run fails: its retry waits an hour; a new start runs it now.
	fail <- true
	b.release <- struct{}{}
	waitFor(t, "failed run", func() bool { st, _, _ := env.jobStatus(jobID); return st == "failed" })
	s = env.schedule(first.ScheduleID)
	if !s.Enabled || s.NextRunAt == nil || time.Until(*s.NextRunAt) < 50*time.Minute || s.RetryAttempt != 1 {
		t.Fatalf("retry pending = %+v", s)
	}
	again, err := a.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["lifts"]}`))
	if err != nil || again.Status != StatusRequested || again.ScheduleID != first.ScheduleID {
		t.Fatalf("start during retry wait = %+v %v", again, err)
	}
	s = env.schedule(first.ScheduleID)
	if s.NextRunAt == nil || time.Until(*s.NextRunAt) > time.Minute || s.RetryAttempt != 0 || string(s.Params) != `{"scope": ["lifts"]}` {
		t.Fatalf("restarted = %+v params %s", s, s.Params)
	}
	a.claimPass(ctx)
	second := b.waitStart(t)
	fail <- false
	b.release <- struct{}{}
	waitFor(t, "completed run", func() bool { st, _, _ := env.jobStatus(second); return st == "completed" })
	if s := env.schedule(first.ScheduleID); s.Enabled || s.NextRunAt != nil {
		t.Fatalf("direct start after its run = %+v", s)
	}

	// After the run a start uses the finished direct start again: one row
	// per user and task, its runs stay linked to it.
	next, err := a.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["streams"]}`))
	if err != nil || next.Status != StatusRequested || next.ScheduleID != first.ScheduleID {
		t.Fatalf("start after the run = %+v %v", next, err)
	}
	s = env.schedule(first.ScheduleID)
	if !s.Enabled || s.NextRunAt == nil || time.Until(*s.NextRunAt) > time.Minute || s.NextTrigger == nil ||
		*s.NextTrigger != TriggerManual || string(s.Params) != `{"scope": ["streams"]}` || len(env.runs(first.ScheduleID)) != 2 {
		t.Fatalf("reused direct start = %+v params %s runs %d", s, s.Params, len(env.runs(first.ScheduleID)))
	}
	var rows int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = $1 AND user_id = $2::uuid AND interactive`,
		def.Key, u).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("direct-start rows = %d %v", rows, err)
	}
	// A direct start the scheduler starts again after a shutdown still waits.
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = now() WHERE id = $1::uuid`, first.ScheduleID); err != nil {
		t.Fatal(err)
	}
	if res, err := a.StartUserRun(ctx, u, def.Key, nil); err != nil || res.Status != StatusAlreadyRunning || res.ScheduleID != first.ScheduleID {
		t.Fatalf("start while the restarted direct start waits = %+v %v", res, err)
	}
	// The owner withdraws the waiting start; the next start creates a row.
	if err := a.DeleteUserSchedule(ctx, u, first.ScheduleID); err != nil {
		t.Fatalf("withdraw the waiting start: %v", err)
	}
	if n := len(env.runs(first.ScheduleID)); n != 0 {
		t.Fatalf("runs still linked to the withdrawn start: %d", n)
	}
	var kept int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE id = ANY($1::uuid[])`,
		[]string{jobID, second}).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("runs of the withdrawn start kept = %d %v", kept, err)
	}
	fresh, err := a.StartUserRun(ctx, u, def.Key, nil)
	if err != nil || fresh.Status != StatusRequested || fresh.ScheduleID == first.ScheduleID {
		t.Fatalf("start after withdrawing = %+v %v", fresh, err)
	}
	// Direct starts do not count toward the limit and never conflict with
	// the once spacing of planned runs.
	if _, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.StartUserRun(ctx, u, env.key("missing"), nil); errCode(err) != ErrCodeUnknownTask {
		t.Fatalf("unknown task = %v", err)
	}
	if _, err := a.StartUserRun(ctx, u, def.Key, []byte(`[1]`)); errCode(err) != ErrCodeInvalidParams {
		t.Fatalf("invalid params = %v", err)
	}
}

// Direct starts on two instances at once (two pools): one creates the
// schedule, the others answer already_running with it; one row in all.
func TestUserService_ConcurrentStartUserRun(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("startpar", noop)
	a := env.engine("a")
	env2 := *env
	env2.pool = testdb.Open(t)
	b := env2.engine("b")
	ctx := context.Background()
	u := env.addUser("UTC")

	const perEngine = 3
	results := make(chan StartResult, 2*perEngine)
	errs := make(chan error, 2*perEngine)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for _, e := range []*Engine{a.Engine, b.Engine} {
		for range perEngine {
			wg.Go(func() {
				<-gate
				res, err := e.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["streams"]}`))
				if err != nil {
					errs <- err
					return
				}
				results <- res
			})
		}
	}
	close(gate)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("start: %v", err)
	}
	var requested []string
	ids := map[string]bool{}
	for res := range results {
		ids[res.ScheduleID] = true
		switch res.Status {
		case StatusRequested:
			requested = append(requested, res.ScheduleID)
		case StatusAlreadyRunning:
		default:
			t.Fatalf("status %q", res.Status)
		}
	}
	if len(requested) != 1 || len(ids) != 1 {
		t.Fatalf("requested = %v, schedules answered = %v", requested, ids)
	}
	var rows int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = $1 AND user_id = $2::uuid`,
		def.Key, u).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("schedules = %d %v", rows, err)
	}
}

// A claim that commits while a direct start waits for the schedule lock
// has started the run: the start answers already_running with it and does
// not overwrite the running schedule's params.
func TestUserService_StartUserRunAfterConcurrentClaim(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("startclaim", noop)
	a := env.engine("a")
	ctx := context.Background()
	u := env.addUser("UTC")
	first, err := a.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["geo"]}`))
	if err != nil || first.Status != StatusRequested {
		t.Fatalf("start = %+v %v", first, err)
	}
	// The run failed and waits for its retry: a start would run it again now.
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = now(), next_run_at = now() - interval '1 second',
		next_trigger = 'retry', retry_attempt = 1 WHERE id = $1::uuid`, first.ScheduleID); err != nil {
		t.Fatal(err)
	}

	// A claim of the retry holds the schedule and has started its run.
	h := env.beginHolder()
	h.exec(t, `SELECT 1 FROM task_schedules WHERE id = $1::uuid FOR UPDATE`, first.ScheduleID)
	h.exec(t, `SELECT set_config('skadia.worker_id', $1, true)`, a.WorkerID())
	var jobID string
	if err := h.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, cancellable)
		VALUES ($1, $2, 'running', $3, $4::uuid, 'retry', 2, true) RETURNING id::text`,
		u, def.JobType, def.Key, first.ScheduleID).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	h.exec(t, `UPDATE task_schedules SET next_run_at = NULL, next_trigger = NULL, last_run_at = now() WHERE id = $1::uuid`, first.ScheduleID)

	type answer struct {
		res StartResult
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		res, err := a.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["lifts"]}`))
		ch <- answer{res, err}
	}()
	env.waitBlockedBy(h.pid)
	if err := h.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-ch
	if got.err != nil || got.res.Status != StatusAlreadyRunning || got.res.JobID != jobID || got.res.ScheduleID != first.ScheduleID {
		t.Fatalf("start against the claim = %+v %v, want already_running with %s", got.res, got.err, jobID)
	}
	s := env.schedule(first.ScheduleID)
	if string(s.Params) != `{"scope": ["geo"]}` || s.NextRunAt != nil {
		t.Fatalf("running schedule changed: %+v params %s", s, s.Params)
	}
}

// A direct start whose run an orderly shutdown stopped is due again at
// once and keeps its params: a new start answers already_running, and the
// next worker runs it again without notifying the owner of the stop.
func TestUserService_DirectStartAfterShutdown(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	def := env.registerUserTask("startsd", b.run, func(d *Definition) { d.Retry = []time.Duration{time.Hour} })
	var notified atomic.Int32
	a := env.engine("a")
	a.hooks.NotifyUserRun = func(context.Context, pgx.Tx, UserRun) error { notified.Add(1); return nil }
	ctx := context.Background()
	u := env.addUser("UTC")
	start, err := a.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["geo"]}`))
	if err != nil || start.Status != StatusRequested {
		t.Fatalf("start = %+v %v", start, err)
	}
	a.claimPass(ctx)
	first := b.waitStart(t)
	a.BeginShutdown(ctx)
	waitFor(t, "shutdown completion", func() bool { st, _, _ := env.jobStatus(first); return st == "failed" })
	s := env.schedule(start.ScheduleID)
	if !s.Enabled || s.NextRunAt == nil || time.Since(*s.NextRunAt) > time.Minute || s.NextTrigger == nil ||
		*s.NextTrigger != TriggerManual || s.RetryAttempt != 0 || string(s.Params) != `{"scope": ["geo"]}` {
		t.Fatalf("direct start after shutdown = %+v params %s", s, s.Params)
	}
	other := env.engine("b")
	other.hooks.NotifyUserRun = a.hooks.NotifyUserRun
	res, err := other.StartUserRun(ctx, u, def.Key, []byte(`{"scope":["lifts"]}`))
	if err != nil || res.Status != StatusAlreadyRunning || res.ScheduleID != start.ScheduleID {
		t.Fatalf("start after shutdown = %+v %v", res, err)
	}
	other.claimPass(ctx)
	second := b.waitStart(t)
	if r := env.runs(start.ScheduleID); len(r) != 2 || r[1].id != second || r[1].triggeredBy != TriggerManual {
		t.Fatalf("runs = %+v", r)
	}
	close(b.release)
	waitFor(t, "second run done", func() bool { r := env.runs(start.ScheduleID); return r[1].status == "completed" })
	if notified.Load() != 1 {
		t.Fatalf("owner notices = %d, want 1 (the success, not the stop)", notified.Load())
	}
}

// A running job of the task's job type, also one a handler started, makes a
// direct start answer already_running without a schedule.
func TestUserService_StartUserRunAgainstLegacyJob(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("startlegacy", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("UTC")
	legacy := env.insertStampedJob(a.WorkerID(), def.JobType, false)
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET user_id = $2 WHERE id = $1::uuid`, legacy, u); err != nil {
		t.Fatal(err)
	}
	res, err := a.StartUserRun(ctx, u, def.Key, nil)
	if err != nil || res.Status != StatusAlreadyRunning || res.JobID != legacy || res.ScheduleID != "" {
		t.Fatalf("start = %+v %v", res, err)
	}
	var n int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = $1`, def.Key).Scan(&n); err != nil || n != 0 {
		t.Fatalf("schedules created = %d %v", n, err)
	}
}

// Claim of user schedules: an owner that is deleted or (with OwnerActive)
// deactivated has its schedule disabled; user_bulk allows two runs
// cluster-wide; one user runs one job of a type at a time.
func TestUserService_ClaimOfUserSchedules(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	def := env.registerUserTask("bulk", b.run)
	a := env.engine("a")
	a.hooks.UserPermitted = OwnerActive
	ctx := context.Background()
	users := []string{env.addUser("UTC"), env.addUser("UTC"), env.addUser("UTC")}
	gone, inactive := env.addUser("UTC"), env.addUser("UTC")

	due := func(user string) string {
		t.Helper()
		s, err := a.CreateUserSchedule(ctx, user, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET next_run_at = now() - interval '1 second' WHERE id = $1::uuid`, s.ID); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	goneID, inactiveID := due(gone), due(inactive)
	if _, err := env.pool.Exec(ctx, `UPDATE users SET deleted_at = now() WHERE id = $1::uuid`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = false WHERE id = $1::uuid`, inactive); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, u := range users {
		ids = append(ids, due(u))
	}
	second := due(users[0])

	a.claimPass(ctx)
	b.waitStart(t)
	b.waitStart(t)
	for _, id := range []string{goneID, inactiveID} {
		s := env.schedule(id)
		if s.Enabled || s.LastError == nil || *s.LastError != CodeOwnerNotAllow || len(env.runs(id)) != 0 {
			t.Fatalf("schedule of a removed owner = %+v", s)
		}
	}
	var running int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE task_key = $1 AND status = 'running' AND resource_class = 'user_bulk'`,
		def.Key).Scan(&running); err != nil || running != 2 {
		t.Fatalf("running user_bulk runs = %d %v", running, err)
	}
	waitingSchedules := 0
	for _, id := range append(ids, second) {
		s := env.schedule(id)
		if len(env.runs(id)) == 0 {
			waitingSchedules++
			if s.NextRunAt == nil || !s.Enabled {
				t.Fatalf("waiting schedule not due: %+v", s)
			}
		}
	}
	if waitingSchedules != 2 {
		t.Fatalf("schedules left waiting = %d, want 2", waitingSchedules)
	}
	// The first user's two schedules never run at the same time.
	if len(env.runs(ids[0]))+len(env.runs(second)) > 1 {
		t.Fatal("two runs of one user at once")
	}
	close(b.release)
	waitFor(t, "every schedule ran", func() bool {
		a.claimPass(ctx)
		for _, id := range append(ids, second) {
			r := env.runs(id)
			if len(r) != 1 || r[0].status != "completed" {
				return false
			}
		}
		return true
	})
}

// Two fetches run at once cluster-wide, while two other bulk runs hold their
// class.
func TestUserService_FetchesHaveTheirOwnClass(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	bulk := env.registerUserTask("bulk", b.run)
	fetch := env.registerUserTask("fetch", b.run, func(d *Definition) { d.Resource = ResourceUserFetch })
	a, other := env.engine("a"), env.engine("b")
	for _, def := range []*Definition{bulk, fetch} {
		for range 3 {
			if _, err := a.StartUserRun(t.Context(), env.addUser("UTC"), def.Key, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	a.claimPass(context.Background())
	other.claimPass(context.Background())
	for _, def := range []*Definition{bulk, fetch} {
		var running int
		if err := env.pool.QueryRow(t.Context(), `SELECT count(*) FROM background_jobs WHERE task_key = $1 AND status = 'running' AND resource_class = $2`,
			def.Key, def.Resource).Scan(&running); err != nil || running != 2 {
			t.Errorf("%d runs of class %s, want 2, err=%v", running, def.Resource, err)
		}
	}
	close(b.release)
}

// One user runs one job of a type at a time: a second due schedule of the
// same task is left due by the unique index and runs after the first.
func TestUserService_OneJobOfATypePerUser(t *testing.T) {
	env := newEngineTestEnv(t)
	b := newBlocker(true)
	def := env.registerUserTask("pertype", b.run, func(d *Definition) { d.Resource = ResourceNone })
	a := env.engine("a")
	ctx := context.Background()
	u := env.addUser("UTC")
	var ids []string
	for range 2 {
		s, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET next_run_at = now() - interval '1 second' WHERE id = $1::uuid`, s.ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	a.claimPass(ctx)
	b.waitStart(t)
	if n0, n1 := len(env.runs(ids[0])), len(env.runs(ids[1])); n0+n1 != 1 {
		t.Fatalf("runs = %d + %d, want one", n0, n1)
	}
	waitingID := ids[1]
	if len(env.runs(ids[1])) == 1 {
		waitingID = ids[0]
	}
	if s := env.schedule(waitingID); s.NextRunAt == nil || !s.Enabled {
		t.Fatalf("second schedule not left due: %+v", s)
	}
	close(b.release)
	waitFor(t, "second run", func() bool {
		a.claimPass(ctx)
		r := env.runs(waitingID)
		return len(r) == 1 && r[0].status == "completed"
	})
}

func TestCatalog_EventKeysValidated(t *testing.T) {
	for name, def := range map[string]Definition{
		"empty key":    {Key: "x.a", Scope: ScopeUser, EventKeys: []string{""}},
		"system scope": {Key: "x.b", EventKeys: []string{"geodata.changed"}},
	} {
		def.Run, def.MaxRuntime = noop, time.Minute
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s accepted", name)
				}
			}()
			NewCatalog().Register(def)
		}()
	}
	NewCatalog().Register(Definition{Key: "x.c", Scope: ScopeUser, EventKeys: []string{"geodata.changed"}, Run: noop, MaxRuntime: time.Minute})
}
