package tasks

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func (env *engineTestEnv) assertOff(id string) {
	env.t.Helper()
	if s := env.schedule(id); s.Enabled || s.NextRunAt != nil || s.NextTrigger != nil || s.RerunRequested {
		env.t.Fatalf("unexpected schedule state: %+v", s)
	}
}

func TestDisabledRunNowWorkers(t *testing.T) {
	env := newEngineTestEnv(t)
	block := newBlocker(true)
	defer close(block.release)
	available := true
	def := env.register("blocked", block.run, func(d *Definition) {
		d.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Jobs}
		d.Enabled = func() (bool, string) { return available, "source" }
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow(), def.Key)
	a := env.checkedEngine(dbaccount.Strict)
	ctx := dbaccount.System(t.Context(), dbaccount.Admin)
	// Even a stale manual trigger (also written by rules) is not a request.
	env.evSetSchedule(id, "enabled=false, next_trigger='manual', ignore_window_once=true")
	if _, err := a.RequestRun(ctx, def.Key, Automatic); err != nil {
		t.Fatal(err)
	}
	a.claimPass(ctx)
	if len(env.runs(id)) != 0 {
		t.Fatal("stale due time started a run")
	}
	env.evSetSchedule(id, "retired=true")
	if _, err := a.AdminRunNow(ctx, id, ""); errCode(err) != ErrCodeRetired {
		t.Fatalf("retired: %v", err)
	}
	env.evSetSchedule(id, "retired=false")
	request := func(e *Engine, want string) {
		res, err := e.AdminRunNow(ctx, id, "")
		if err != nil || res.Status != want {
			t.Errorf("run-now = %+v %v, want %s", res, err, want)
		}
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { request(a, StatusRequested) })
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	env.assertOff(id)
	if s, err := a.GetSchedule(ctx, id); err != nil || !s.RunNowAllowed || !s.RunNowPending {
		t.Fatalf("waiting request: %+v %v", s, err)
	}
	available = false
	a.claimPass(ctx)
	if _, err := a.AdminRunNow(ctx, id, ""); errCode(err) != ErrCodeTaskDisabled || len(env.runs(id)) != 0 {
		t.Fatalf("disabled source: %v", err)
	}
	available = true
	b := env.checkedWorker(dbaccount.Strict, "peer")
	for _, e := range []*Engine{a, b} {
		wg.Go(func() { e.claimPass(ctx) })
	}
	wg.Wait()
	block.waitStart(t)
	env.assertOff(id)
	request(a, StatusQueuedAfterCurrent)
	request(b, StatusQueuedAfterCurrent)
	b.claimPass(ctx)
	if len(env.runs(id)) != 1 {
		t.Fatal("duplicate claim")
	}
	block.release <- struct{}{}
	waitFor(t, "first completion", func() bool { return env.schedule(id).RunningJobID == nil })
	// An older writer knows only the original completion fields.
	env.evSetSchedule(id, "enabled=false, next_run_at=NULL, next_trigger=NULL, rerun_requested=false, ignore_window_once=false, requested_by=NULL")
	c := env.checkedWorker(dbaccount.Strict, "restart")
	c.claimPass(ctx)
	block.waitStart(t)
	block.release <- struct{}{}
	waitFor(t, "second completion", func() bool { return env.schedule(id).RunningJobID == nil })
	c.claimPass(ctx)
	env.assertOff(id)
	if s, err := c.GetSchedule(ctx, id); err != nil || s.RunNowPending {
		t.Fatalf("finished request: %+v %v", s, err)
	}
	if jobs := env.runs(id); len(jobs) != 2 || jobs[0].triggeredBy != TriggerManual || jobs[1].triggeredBy != TriggerManual {
		t.Fatalf("jobs: %+v", jobs)
	}
}

func TestDisabledRunNowOwner(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerUserTask("weekly", noop)
	e := env.checkedEngine(dbaccount.Strict)
	user := env.addUser("UTC")
	ctx := dbaccount.As(t.Context(), user)
	s, err := e.CreateUserSchedule(ctx, user, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil {
		t.Fatal(err)
	}
	run := func() error { _, err := e.UserRunNow(ctx, user, s.ID); return err }
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PatchUserSchedule(ctx, user, s.ID, PatchScheduleInput{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	e.claimPass(t.Context())
	env.assertOff(s.ID)
	if len(env.runs(s.ID)) != 0 {
		t.Fatal("disabling kept a pending request")
	}
	if _, err := e.RuleRunNow(ctx, user, s.ID); errCode(err) != ErrCodeDisabled {
		t.Fatalf("rule: %v", err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, "UPDATE users SET is_active=false WHERE id=$1::uuid", user); err != nil {
		t.Fatal(err)
	}
	e.claimPass(t.Context())
	if err := run(); errCode(err) != ErrCodeDisabled {
		t.Fatalf("owner lost permission: %v", err)
	}
	if _, err := env.pool.Exec(ctx, "UPDATE users SET is_active=true WHERE id=$1::uuid", user); err != nil {
		t.Fatal(err)
	}
	e.claimPass(t.Context())
	if len(env.runs(s.ID)) != 0 {
		t.Fatal("revoked request survived")
	}
	if _, err := e.PatchUserSchedule(ctx, user, s.ID, PatchScheduleInput{Enabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PatchUserSchedule(ctx, user, s.ID, PatchScheduleInput{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	e.claimPass(t.Context())
	waitFor(t, "owner completion", func() bool {
		jobs := env.runs(s.ID)
		return len(jobs) == 1 && jobs[0].status == "completed" && jobs[0].triggeredBy == TriggerManual
	})
	env.assertOff(s.ID)
	if err := run(); errCode(err) != ErrCodeTooSoon {
		t.Fatalf("gap: %v", err)
	}
}

func TestDisabledRunNowEnable(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("switch", noop, func(d *Definition) {
		d.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Jobs}
	})
	ctx := dbaccount.System(t.Context(), dbaccount.Admin)
	e := env.checkedEngine(dbaccount.Strict)
	id := env.insertSchedule(def.Key, Timing{}, nil)
	env.evSetSchedule(id, "enabled=false")
	if _, err := e.AdminRunNow(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	// Simulate an old server enabling the schedule with its regular timing.
	env.evSetSchedule(id, "enabled=true, next_run_at=now()+interval '1 hour', next_trigger=NULL")
	e.claimPass(ctx)
	waitFor(t, "regular timing restored", func() bool {
		s := env.schedule(id)
		return s.Enabled && s.NextRunAt != nil && s.NextRunAt.After(time.Now()) && s.NextTrigger == nil
	})
	e.claimPass(ctx)
	if jobs := env.runs(id); len(jobs) != 1 || jobs[0].triggeredBy != TriggerManual {
		t.Fatalf("jobs: %+v", jobs)
	}
}

func TestDisabledRunNowEnableDuringRun(t *testing.T) {
	env := newEngineTestEnv(t)
	user := env.addUser("UTC")
	ctx := dbaccount.As(t.Context(), user)
	block := newBlocker(true)
	defer close(block.release)
	def := env.registerUserTask("active", block.run, func(d *Definition) { d.MinInterval = 0 })
	e := env.checkedEngine(dbaccount.Strict)
	s, err := e.CreateUserSchedule(ctx, user, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.PatchUserSchedule(ctx, user, s.ID, PatchScheduleInput{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UserRunNow(ctx, user, s.ID); err != nil {
		t.Fatal(err)
	}
	e.claimPass(t.Context())
	block.waitStart(t)
	if r, err := e.UserRunNow(ctx, user, s.ID); err != nil || r.Status != StatusQueuedAfterCurrent {
		t.Fatalf("request: %+v %v", r, err)
	}
	s, err = e.PatchUserSchedule(ctx, user, s.ID, PatchScheduleInput{Enabled: new(true)})
	if err != nil || !s.RerunRequested || !s.RunNowPending || s.NextRunAt != nil {
		t.Fatalf("enabled: %+v %v", s, err)
	}
	block.release <- struct{}{}
	waitFor(t, "first completion", func() bool { return env.schedule(s.ID).RunningJobID == nil })
	e.claimPass(t.Context())
	block.waitStart(t)
	block.release <- struct{}{}
	waitFor(t, "follow-up", func() bool {
		row := env.schedule(s.ID)
		return row.NextRunAt != nil && row.NextRunAt.After(time.Now()) && row.RunningJobID == nil
	})
	e.claimPass(t.Context())
	if jobs := env.runs(s.ID); len(jobs) != 2 || jobs[1].triggeredBy != TriggerManual {
		t.Fatalf("jobs: %+v", jobs)
	}
}

func TestDisabledRunNowOnce(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("once", noop, func(d *Definition) {
		d.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Jobs}
	})
	ctx := dbaccount.System(t.Context(), dbaccount.Admin)
	e := env.checkedEngine(dbaccount.Strict)
	id := env.insertSchedule(def.Key, Timing{Kind: KindOnce, RunAt: new(time.Now().Add(time.Hour))}, nil)
	env.evSetSchedule(id, "enabled=false")
	if _, err := e.AdminRunNow(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	e.claimPass(ctx)
	waitFor(t, "once", func() bool { jobs := env.runs(id); return len(jobs) == 1 && jobs[0].status == "completed" })
	env.assertOff(id)
	if _, err := e.AdminRunNow(ctx, id, ""); errCode(err) != ErrCodeDisabled {
		t.Fatalf("already ran: %v", err)
	}
}

func TestDisabledRunNowOnceLimits(t *testing.T) {
	env := newEngineTestEnv(t)
	user := env.addUser("UTC")
	ctx := dbaccount.As(t.Context(), user)
	block := newBlocker(true)
	defer close(block.release)
	def := env.registerUserTask("limitonce", block.run)
	e := env.checkedEngine(dbaccount.Strict)
	create := func() string {
		s, err := e.CreateUserSchedule(ctx, user, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindOnce, RunAt: new(time.Now().Add(72 * time.Hour))}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = e.PatchUserSchedule(ctx, user, s.ID, PatchScheduleInput{Enabled: new(false)}); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	first, second := create(), create()
	request := func(id string) error { _, err := e.UserRunNow(ctx, user, id); return err }
	for range 2 {
		if err := request(first); err != nil {
			t.Fatal(err)
		}
	}
	wantCode(t, "second pending", request(second), ErrCodeTooSoon, 429)
	if s, err := e.PatchSchedule(dbaccount.System(t.Context(), dbaccount.Admin), first, PatchScheduleInput{Enabled: new(false)}); err != nil || s.RunNowPending {
		t.Fatalf("explicit off: %+v %v", s, err)
	}
	if err := request(second); err != nil {
		t.Fatal(err)
	}
	// The pending request occupies the last slot.
	for range UserScheduleLimit - 1 {
		if _, err := e.CreateUserSchedule(ctx, user, CreateScheduleInput{TaskKey: def.Key, Timing: weekly()}); err != nil {
			t.Fatal(err)
		}
	}
	wantCode(t, "schedule limit", request(first), ErrCodeScheduleLimit, 409)
	e.claimPass(t.Context())
	block.waitStart(t)
	if list, err := e.ListUserSchedules(ctx, user); err != nil || len(list) != UserScheduleLimit+1 {
		t.Fatalf("running once missing: %+v %v", list, err)
	}
	block.release <- struct{}{}
	waitFor(t, "once completion", func() bool { return env.schedule(second).RunningJobID == nil })
	wantCode(t, "last start", request(first), ErrCodeTooSoon, 429)
	if list, err := e.ListUserSchedules(ctx, user); err != nil || len(list) != UserScheduleLimit || list[0].ID != first {
		t.Fatalf("completed once still listed: %+v %v", list, err)
	}
}

func TestDisabledRunNowClaimPaused(t *testing.T) {
	env := newEngineTestEnv(t)
	var a *Engine
	def := env.register("pauseoff", noop, func(d *Definition) {
		d.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Jobs}
		d.VolumesFn = func(context.Context, pgx.Tx) ([]string, error) {
			a.lastHB.Store(time.Now().Add(-2 * a.t.FenceAfter).UnixNano())
			return nil, nil
		}
	})
	a = env.checkedEngine(dbaccount.Strict)
	id := env.insertSchedule(def.Key, Timing{Kind: KindOnce, RunAt: new(time.Now().Add(time.Hour))}, nil)
	env.evSetSchedule(id, "enabled=false")
	ctx := dbaccount.System(t.Context(), dbaccount.Admin)
	if _, err := a.AdminRunNow(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	a.claimPass(ctx)
	if s := env.schedule(id); s.DisabledRunRequestedAt == nil || s.LastRunAt != nil || s.Enabled {
		t.Fatalf("lost unstarted request: %+v", s)
	}
	b := env.checkedWorker(dbaccount.Strict, "next")
	b.claimPass(ctx)
	waitFor(t, "peer completion", func() bool { jobs := env.runs(id); return len(jobs) == 2 && jobs[1].status == "completed" })
	env.assertOff(id)
}

func TestDisabledRunNowOutcomes(t *testing.T) {
	for _, name := range []string{"failure", "skip", "cancel", "shutdown"} {
		t.Run(name, func(t *testing.T) {
			env := newEngineTestEnv(t)
			now := time.Now().UTC()
			env.set[SettingMaintenanceWindow] = fmt.Sprintf(`{"enabled":true,"start":%q,"end":%q}`, now.Add(2*time.Hour).Format("15:04"), now.Add(3*time.Hour).Format("15:04"))
			block := newBlocker(true)
			defer close(block.release)
			def := env.register("outcome", func(ctx context.Context, rc RunContext) error {
				switch name {
				case "failure":
					return fmt.Errorf("temporary failure")
				case "skip":
					return &SkippedError{Reason: "busy", RetryAfter: time.Minute}
				default:
					return block.run(ctx, rc)
				}
			}, func(d *Definition) {
				d.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Jobs}
				d.Resource = ResourceGeodata
				d.Retry = []time.Duration{time.Minute}
			})
			id := env.insertSchedule(def.Key, Timing{}, nil)
			env.evSetSchedule(id, "enabled=false")
			ctx := dbaccount.System(t.Context(), dbaccount.Admin)
			e := env.checkedEngine(dbaccount.Strict)
			if _, err := e.AdminRunNow(ctx, id, ""); err != nil {
				t.Fatal(err)
			}
			e.claimPass(ctx)
			switch name {
			case "cancel":
				if err := e.CancelRun(ctx, block.waitStart(t)); err != nil {
					t.Fatal(err)
				}
			case "shutdown":
				block.waitStart(t)
				e.BeginShutdown(ctx)
			}
			waitFor(t, "run finished", func() bool { jobs := env.runs(id); return len(jobs) == 1 && jobs[0].status != "running" })
			env.assertOff(id)
			if s := env.schedule(id); s.DisabledRunRequestedAt != nil || s.RetryAttempt != 0 {
				t.Fatalf("unexpected retry: %+v", s)
			}
		})
	}
}
