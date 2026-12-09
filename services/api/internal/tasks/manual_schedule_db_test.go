package tasks

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// registerManualTask is registerUserTask with manual schedules offered.
func (env *engineTestEnv) registerManualTask(name string, run func(ctx context.Context, rc RunContext) error, mut ...func(*Definition)) *Definition {
	return env.registerUserTask(name, run, append([]func(*Definition){func(d *Definition) {
		d.ScheduleKinds = []string{KindOnce, KindCalendar, KindManual}
	}}, mut...)...)
}

func manual() Timing { return Timing{Kind: KindManual} }

func TestTiming_Manual(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(time.Hour)
	n := Timing{Kind: KindManual, IntervalSeconds: 600, Frequency: FreqDaily, Time: "03:00", Timezone: "Europe/Berlin",
		RunAt: &at, EventKey: "x", Every: 3, Anchor: "2026-01-01"}.Normalize("UTC", now)
	if n != (Timing{Kind: KindManual}) {
		t.Fatalf("normalized = %+v", n)
	}
	if err := n.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	next, err := NextRun(n, now)
	if err != nil || !next.IsZero() {
		t.Fatalf("next = %v %v", next, err)
	}
	runs, err := NextRuns(n, now, 3)
	if err != nil || runs == nil || len(runs) != 0 {
		t.Fatalf("runs = %v %v", runs, err)
	}
	if n.Period() != 0 {
		t.Fatalf("period = %v", n.Period())
	}
	if !countsTowardLimit(KindManual, true, false) || !countsTowardLimit(KindManual, false, false) {
		t.Fatal("a manual schedule counts toward the limit")
	}
	if regularNext(scheduleRow{Timing: n}, nil, now) != nil {
		t.Fatal("a manual schedule has no regular next time")
	}
}

// Manual is offered only by a task that lists it; registration accepts it.
func TestCatalog_ManualKindOffered(t *testing.T) {
	c := NewCatalog()
	c.Register(Definition{Key: "m", Run: noop, MaxRuntime: time.Minute, ScheduleKinds: []string{KindManual}})
	def, _ := c.Lookup("m")
	if !def.OffersKind(KindManual) {
		t.Fatal("listed manual kind not offered")
	}
	c.Register(Definition{Key: "free", Run: noop, MaxRuntime: time.Minute})
	free, _ := c.Lookup("free")
	if free.OffersKind(KindManual) {
		t.Fatal("a task without ScheduleKinds must not offer manual")
	}
	defer func() {
		if recover() == nil {
			t.Error("unknown kind accepted")
		}
	}()
	c.Register(Definition{Key: "bad", Run: noop, MaxRuntime: time.Minute, ScheduleKinds: []string{"hourly"}})
}

// A manual schedule has no time of its own: create, preview, PATCH, enable
// and the repair leave next_run_at to requests.
func TestUserService_ManualSchedules(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerManualTask("manual", noop)
	plain := env.registerUserTask("plain", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("Europe/Berlin")

	wantCode(t, "manual on a task without it", func() error {
		_, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: plain.Key, Timing: manual()})
		return err
	}(), ErrCodeKindNotOffered, http.StatusUnprocessableEntity)

	m, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: manual()})
	if err != nil {
		t.Fatal(err)
	}
	if m.NextRunAt != nil || !m.Enabled || m.Timing != (Timing{Kind: KindManual}) {
		t.Fatalf("created = %+v", m)
	}
	runs, err := a.PreviewUserTiming(ctx, u, manual())
	if err != nil || runs == nil || len(runs) != 0 {
		t.Fatalf("preview = %v %v", runs, err)
	}

	// PATCH weekly → manual drops the planned time.
	w, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil || w.NextRunAt == nil {
		t.Fatalf("weekly = %+v %v", w, err)
	}
	if got, err := a.PatchUserSchedule(ctx, u, w.ID, PatchScheduleInput{Timing: new(manual())}); err != nil ||
		got.NextRunAt != nil || got.Timing.Kind != KindManual || !got.Enabled {
		t.Fatalf("patched to manual = %+v %v", got, err)
	}

	// PATCH to manual keeps a pending request.
	r, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := a.UserRunNow(ctx, u, r.ID); err != nil || res.Status != StatusRequested {
		t.Fatalf("run now = %+v %v", res, err)
	}
	if got, err := a.PatchUserSchedule(ctx, u, r.ID, PatchScheduleInput{Timing: new(manual())}); err != nil || got.NextRunAt == nil {
		t.Fatalf("patched requested schedule = %+v %v", got, err)
	}
	if s := env.schedule(r.ID); s.NextTrigger == nil || *s.NextTrigger != TriggerManual {
		t.Fatalf("request lost: %+v", s)
	}

	// Disable and enable: no time appears.
	f, tr := false, true
	if _, err := a.PatchUserSchedule(ctx, u, m.ID, PatchScheduleInput{Enabled: &f}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.PatchUserSchedule(ctx, u, m.ID, PatchScheduleInput{Enabled: &tr}); err != nil || got.NextRunAt != nil || !got.Enabled {
		t.Fatalf("enabled manual = %+v %v", got, err)
	}

	// Manual → weekly plans the next time again.
	if got, err := a.PatchUserSchedule(ctx, u, w.ID, PatchScheduleInput{Timing: new(weekly())}); err != nil || got.NextRunAt == nil {
		t.Fatalf("patched back to weekly = %+v %v", got, err)
	}

	a.repairSchedules(ctx)
	if s := env.schedule(m.ID); s.NextRunAt != nil || !s.Enabled {
		t.Fatalf("repair touched the manual schedule: %+v", s)
	}

	// The database refuses timing columns on a manual row.
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET interval_seconds = 600 WHERE id = $1::uuid`, m.ID); err == nil {
		t.Fatal("manual schedule with an interval accepted")
	}
}

// A requested run of a manual schedule completes; the schedule stays
// enabled and without a next time.
func TestEngine_ManualScheduleRunsOnlyWhenRequested(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerManualTask("manualrun", noop)
	a := env.engine("a")
	ctx := context.Background()
	u := env.addUser("UTC")
	m, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: manual()})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := a.RuleRunNow(ctx, u, m.ID); err != nil || res.Status != StatusRequested {
		t.Fatalf("rule run = %+v %v", res, err)
	}
	waitFor(t, "the requested run", func() bool {
		a.claimPass(ctx)
		r := env.runs(m.ID)
		return len(r) == 1 && r[0].status == "completed"
	})
	if r := env.runs(m.ID); r[0].triggeredBy != TriggerManual {
		t.Fatalf("triggered_by = %q", r[0].triggeredBy)
	}
	waitFor(t, "completion bookkeeping", func() bool {
		s := env.schedule(m.ID)
		return s.LastStatus != nil
	})
	if s := env.schedule(m.ID); !s.Enabled || s.NextRunAt != nil || s.NextTrigger != nil {
		t.Fatalf("schedule after its run = %+v", s)
	}
}

// RuleRunNow starts only the owner's own, enabled, non-event user schedules.
func TestRuleRunNow_Refusals(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerManualTask("refuse", noop)
	off := env.registerManualTask("off", noop, func(d *Definition) {
		d.Enabled = func() (bool, string) { return false, "switched off" }
	})
	a := env.engine("a")
	a.cfg.RunsTasks = false
	ctx := context.Background()
	u, other := env.addUser("UTC"), env.addUser("UTC")

	m, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: manual()})
	if err != nil {
		t.Fatal(err)
	}
	call := func(user, id string) error { _, err := a.RuleRunNow(ctx, user, id); return err }

	wantCode(t, "foreign schedule", call(other, m.ID), ErrCodeNotFound, http.StatusNotFound)
	wantCode(t, "unknown schedule", call(u, uuid.NewString()), ErrCodeNotFound, http.StatusNotFound)
	wantCode(t, "malformed id", call(u, "x"), ErrCodeNotFound, http.StatusNotFound)
	wantCode(t, "malformed user", call("x", m.ID), ErrCodeNotFound, http.StatusNotFound)
	sys := env.insertSchedule(def.Key, Timing{}, nil)
	wantCode(t, "system schedule", call(u, sys), ErrCodeNotFound, http.StatusNotFound)
	start, err := a.StartUserRun(ctx, u, def.Key, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, "direct start", call(u, start.ScheduleID), ErrCodeNotFound, http.StatusNotFound)
	ev, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindEvent, EventKey: env.key("changed")}})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, "event schedule", call(u, ev.ID), ErrCodeRunNowNotOffered, http.StatusConflict)
	offSched, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: off.Key, Timing: manual()})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, "switched-off task", call(u, offSched.ID), ErrCodeTaskDisabled, http.StatusConflict)
	f := false
	if _, err := a.PatchUserSchedule(ctx, u, m.ID, PatchScheduleInput{Enabled: &f}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "disabled schedule", call(u, m.ID), ErrCodeDisabled, http.StatusConflict)

	// None of the refusals took the hourly marker.
	var marked int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key LIKE $1 AND last_rule_triggered_at IS NOT NULL`,
		env.prefix+"%").Scan(&marked); err != nil || marked != 0 {
		t.Fatalf("marked schedules = %d %v", marked, err)
	}
}

// The hourly marker lets one request per schedule and hour through; the
// run-now gap is kept per schedule and per user and task, and a pending
// request of another schedule of the task refuses a second one.
func TestRuleRunNow_MarkerAndGap(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerManualTask("gap", noop)
	a := env.engine("a")
	ctx := context.Background()
	u := env.addUser("UTC")
	m1, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: manual()})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: manual()})
	if err != nil {
		t.Fatal(err)
	}
	resetMarker := func(id string) {
		t.Helper()
		if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_rule_triggered_at = now() - interval '61 minutes' WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	}

	if res, err := a.RuleRunNow(ctx, u, m1.ID); err != nil || res.Status != StatusRequested {
		t.Fatalf("first = %+v %v", res, err)
	}
	s := env.schedule(m1.ID)
	if s.NextRunAt == nil || s.NextTrigger == nil || *s.NextTrigger != TriggerManual || s.RequestedBy == nil || *s.RequestedBy != u {
		t.Fatalf("requested schedule = %+v", s)
	}
	wantCode(t, "second within the hour", func() error { _, err := a.RuleRunNow(ctx, u, m1.ID); return err }(),
		ErrCodeRuleMarker, http.StatusTooManyRequests)

	te := wantCode(t, "other schedule while a request waits", func() error { _, err := a.RuleRunNow(ctx, u, m2.ID); return err }(),
		ErrCodeTooSoon, http.StatusTooManyRequests)
	if te.Details["conflict"] != "pending_request" {
		t.Fatalf("details = %v", te.Details)
	}

	waitFor(t, "the run of the first schedule", func() bool {
		a.claimPass(ctx)
		r := env.runs(m1.ID)
		return len(r) == 1 && r[0].status == "completed"
	})

	// L11: the other schedule of the task keeps the gap to the user's last run.
	resetMarker(m2.ID)
	te = wantCode(t, "other schedule after a recent run", func() error { _, err := a.RuleRunNow(ctx, u, m2.ID); return err }(),
		ErrCodeTooSoon, http.StatusTooManyRequests)
	if te.Details["conflict"] != "last_run" || te.Details["min_gap_s"] != int64((def.MinInterval/4).Seconds()) {
		t.Fatalf("details = %v", te.Details)
	}
	resetMarker(m1.ID)
	wantCode(t, "same schedule after its recent run", func() error { _, err := a.RuleRunNow(ctx, u, m1.ID); return err }(),
		ErrCodeTooSoon, http.StatusTooManyRequests)

	// Once the gap has passed, a request goes through again.
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET started_at = started_at - interval '43 hours' WHERE schedule_id = $1::uuid`, m1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE task_schedules SET last_run_at = last_run_at - interval '43 hours' WHERE id = $1::uuid`, m1.ID); err != nil {
		t.Fatal(err)
	}
	resetMarker(m2.ID)
	if res, err := a.RuleRunNow(ctx, u, m2.ID); err != nil || res.Status != StatusRequested {
		t.Fatalf("after the gap = %+v %v", res, err)
	}
}

// Concurrent rule calls, as a rule run over many activities or several
// instances make them, request one run: per schedule through the marker,
// across schedules of one task through the owner's lock.
func TestRuleRunNow_ConcurrentCallsRequestOnce(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerManualTask("bulk", noop)
	a := env.engine("a")
	a.cfg.RunsTasks = false
	b := env.engine("b")
	b.cfg.RunsTasks = false
	ctx := context.Background()
	u := env.addUser("UTC")
	var ids []string
	for range 3 {
		s, err := a.CreateUserSchedule(ctx, u, CreateScheduleInput{TaskKey: def.Key, Timing: manual()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}

	const calls = 300
	var (
		mu        sync.Mutex
		requested []string
		codes     = map[string]int{}
		wg        sync.WaitGroup
	)
	for i := range calls {
		e := a.Engine
		if i%2 == 1 {
			e = b.Engine
		}
		id := ids[i%len(ids)]
		wg.Go(func() {
			res, err := e.RuleRunNow(ctx, u, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				codes[errCode(err)]++
				return
			}
			if res.Status == StatusRequested {
				requested = append(requested, id)
			}
		})
	}
	wg.Wait()
	if len(requested) != 1 {
		t.Fatalf("requested %d runs (%v), codes %v", len(requested), requested, codes)
	}
	if codes[ErrCodeRuleMarker] != calls-len(ids) || codes[ErrCodeTooSoon] != len(ids)-1 {
		t.Fatalf("codes = %v", codes)
	}
	var due int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM task_schedules WHERE task_key = $1 AND next_run_at IS NOT NULL`, def.Key).Scan(&due); err != nil || due != 1 {
		t.Fatalf("due schedules = %d %v", due, err)
	}
}
