package tasks

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A failing notification is best effort: the completion still commits.
func TestEngine_NotificationFailureKeepsCompletion(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("notifyfail", func(context.Context, RunContext) error { return errors.New("boom") })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.hooks.NotifySystemFailure = func(ctx context.Context, tx pgx.Tx, _ SystemFailure) error {
		// A statement error aborts the transaction it runs in.
		_, err := tx.Exec(ctx, `SELECT 1/0`)
		return err
	}
	a.claimPass(context.Background())
	waitFor(t, "failed run", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "failed" })
	if s := env.schedule(id); s.ConsecutiveFailures != 1 || s.LastStatus == nil || *s.LastStatus != "failed" {
		t.Fatalf("schedule = %+v", s)
	}
}

// RunAtStart does not replace a pending retry, and an enabled built-in
// without a due time gets one at seeding.
func TestEngine_SeedKeepsRetryAndFillsMissingDueTime(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("seedretry", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("seedretry"), RunAtStart: true,
			Timing: Timing{Kind: KindInterval, IntervalSeconds: 7200}}
	})
	plain := env.register("seednext", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("seednext"), Timing: Timing{Kind: KindInterval, IntervalSeconds: 7200}}
	})
	ctx := context.Background()
	retryAt := time.Now().Add(30 * time.Minute)
	rID := env.insertSchedule(def.Key, Timing{Kind: KindInterval, IntervalSeconds: 7200}, &retryAt, def.Builtin.Key)
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET next_trigger = 'retry', retry_attempt = 1 WHERE id = $1::uuid`, rID)
	pID := env.insertSchedule(plain.Key, Timing{Kind: KindInterval, IntervalSeconds: 7200}, nil, plain.Builtin.Key)
	a := env.engine("a")
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	s := env.schedule(rID)
	if s.NextTrigger == nil || *s.NextTrigger != TriggerRetry || s.RetryAttempt != 1 || !s.NextRunAt.Equal(retryAt.Truncate(time.Microsecond)) {
		t.Fatalf("pending retry replaced: %+v", s)
	}
	if p := env.schedule(pID); p.NextRunAt == nil || time.Until(*p.NextRunAt) < time.Hour {
		t.Fatalf("enabled built-in without a due time = %+v", p)
	}
}

// Enabling a schedule again starts a new retry chain.
func TestEngine_ReenableResetsRetryAttempt(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("reenable", func(context.Context, RunContext) error { return nil })
	id := env.insertSchedule(def.Key, Timing{}, nil)
	ctx := context.Background()
	_, _ = env.pool.Exec(ctx, `UPDATE task_schedules SET enabled = false, retry_attempt = 2 WHERE id = $1::uuid`, id)
	a := env.engine("a")
	on := true
	if _, err := a.PatchSchedule(ctx, id, PatchScheduleInput{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if s := env.schedule(id); s.RetryAttempt != 0 || s.NextRunAt == nil {
		t.Fatalf("schedule = %+v", s)
	}
}

// A final skip ends a once schedule and gives interval and calendar
// schedules their regular next run; a skip that is not final is due again
// after RetryAfter. Either way the run ends completed with the reason in
// its metadata and the schedule shows "skipped", and no retry starts.
func TestEngine_FinalAndRetryableSkipPerKind(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()
	runAt := time.Now().Add(-time.Minute)
	timings := map[string]Timing{
		KindOnce:     {Kind: KindOnce, RunAt: &runAt},
		KindInterval: {Kind: KindInterval, IntervalSeconds: 3600},
		KindCalendar: {Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00", Timezone: "UTC"},
	}
	type sched struct {
		kind  string
		final bool
		id    string
	}
	var list []sched
	for kind, timing := range timings {
		for _, final := range []bool{false, true} {
			name := fmt.Sprintf("skip_%s_%v", kind, final)
			def := env.register(name, func(context.Context, RunContext) error {
				return &SkippedError{RetryAfter: 10 * time.Minute, Reason: "reason_" + name, Final: final}
			}, func(d *Definition) { d.Retry = []time.Duration{time.Minute} })
			list = append(list, sched{kind: kind, final: final, id: env.insertSchedule(def.Key, timing, dueNow())})
		}
	}
	a := env.engine("a")
	a.claimPass(ctx)
	waitFor(t, "skipped runs", func() bool {
		for _, s := range list {
			if r := env.runs(s.id); len(r) != 1 || r[0].status != "completed" {
				return false
			}
		}
		return true
	})
	now := time.Now()
	for _, s := range list {
		name := fmt.Sprintf("%s final=%v", s.kind, s.final)
		reason := fmt.Sprintf("reason_skip_%s_%v", s.kind, s.final)
		r := env.runs(s.id)[0]
		if r.meta["skipped"] != true || r.meta["skip_reason"] != reason || r.err != nil {
			t.Errorf("%s: run = %+v", name, r)
		}
		row := env.schedule(s.id)
		if row.LastStatus == nil || *row.LastStatus != "skipped" || row.LastError == nil || *row.LastError != reason {
			t.Errorf("%s: last status/error = %v %v", name, row.LastStatus, row.LastError)
		}
		if row.RetryAttempt != 0 || row.ConsecutiveFailures != 0 || row.NextTrigger != nil {
			t.Errorf("%s: retry bookkeeping = attempt %d, failures %d, trigger %v", name, row.RetryAttempt, row.ConsecutiveFailures, row.NextTrigger)
		}
		near := func(want time.Time) bool {
			return row.NextRunAt != nil && row.NextRunAt.Sub(want).Abs() < 30*time.Second
		}
		switch {
		case !s.final:
			if !row.Enabled || !near(now.Add(10*time.Minute)) {
				t.Errorf("%s: due again after RetryAfter, got enabled=%v next=%v", name, row.Enabled, row.NextRunAt)
			}
		case s.kind == KindOnce:
			if row.Enabled || row.NextRunAt != nil {
				t.Errorf("%s: once must be disabled without due time, got enabled=%v next=%v", name, row.Enabled, row.NextRunAt)
			}
		case s.kind == KindInterval:
			if !row.Enabled || !near(now.Add(time.Hour)) {
				t.Errorf("%s: regular next run expected, got enabled=%v next=%v", name, row.Enabled, row.NextRunAt)
			}
		case s.kind == KindCalendar:
			n := row.NextRunAt
			if !row.Enabled || n == nil || !n.After(now) || n.Sub(now) > 24*time.Hour ||
				n.UTC().Hour() != 3 || n.UTC().Minute() != 0 || n.UTC().Second() != 0 {
				t.Errorf("%s: regular calendar time expected, got enabled=%v next=%v", name, row.Enabled, n)
			}
		}
	}
	// Nothing is due: further claim passes start no run.
	a.claimPass(ctx)
	time.Sleep(100 * time.Millisecond)
	for _, s := range list {
		if n := len(env.runs(s.id)); n != 1 {
			t.Errorf("%s final=%v: %d runs after a second claim pass", s.kind, s.final, n)
		}
	}
}

// A permanent failure the run notified itself ends without the generic
// failure notification; the same failure without the mark sends it.
func TestEngine_NotifiedFailureSkipsGenericNotification(t *testing.T) {
	env := newEngineTestEnv(t)
	notified := env.register("notified", func(context.Context, RunContext) error {
		return NotifiedError(PermanentError(errors.New("refused")))
	})
	plain := env.register("plainperm", func(context.Context, RunContext) error {
		return PermanentError(errors.New("refused"))
	})
	at := time.Now().Add(-time.Second)
	nID := env.insertSchedule(notified.Key, Timing{Kind: KindOnce, RunAt: &at}, dueNow())
	pID := env.insertSchedule(plain.Key, Timing{Kind: KindOnce, RunAt: &at}, dueNow())
	a := env.engine("a")
	var mu sync.Mutex
	sent := map[string]int{}
	a.hooks.NotifySystemFailure = func(_ context.Context, _ pgx.Tx, f SystemFailure) error {
		mu.Lock()
		defer mu.Unlock()
		sent[f.TaskKey]++
		return nil
	}
	a.claimPass(context.Background())
	a.claimPass(context.Background())
	waitFor(t, "failed runs", func() bool {
		n, p := env.runs(nID), env.runs(pID)
		return len(n) == 1 && n[0].status == "failed" && len(p) == 1 && p[0].status == "failed"
	})
	waitFor(t, "completions", func() bool {
		return !env.schedule(nID).Enabled && !env.schedule(pID).Enabled
	})
	mu.Lock()
	defer mu.Unlock()
	if sent[notified.Key] != 0 || sent[plain.Key] != 1 {
		t.Fatalf("notifications = %v", sent)
	}
	if s := env.schedule(nID); s.ConsecutiveFailures != 1 || s.LastError == nil || *s.LastError != "refused" {
		t.Fatalf("schedule = %+v", s)
	}
}

// The owner of a user-scope run hears of its success and of its final
// failure, in the completion transaction; skips, cancellations and failures
// the task notified itself stay silent, and user runs never reach the
// admins' failure hook.
func TestEngine_UserRunNotifiesOwner(t *testing.T) {
	env := newEngineTestEnv(t)
	user := func(d *Definition) { d.Scope = ScopeUser; d.UserSchedulable = true }
	var gotUser sync.Map
	ok := env.register("u_ok", func(_ context.Context, rc RunContext) error {
		gotUser.Store(rc.JobID, rc.UserID)
		return nil
	}, user, func(d *Definition) { d.JobType = env.key("u_ok_job") })
	fails := env.register("u_fail", func(context.Context, RunContext) error { return errors.New("boom") }, user)
	skips := env.register("u_skip", func(context.Context, RunContext) error {
		return &SkippedError{Reason: "no_matching_activities", Final: true}
	}, user)
	notified := env.register("u_notified", func(context.Context, RunContext) error {
		return NotifiedError(errors.New("told"))
	}, user)
	cancelled := env.register("u_cancel", func(ctx context.Context, _ RunContext) error { <-ctx.Done(); return ctx.Err() }, user)
	system := env.register("s_fail", func(context.Context, RunContext) error { return errors.New("boom") })

	owner := env.evUser()
	at := time.Now().Add(-time.Second)
	once := Timing{Kind: KindOnce, RunAt: &at}
	ids := map[string]string{}
	for _, d := range []*Definition{ok, fails, skips, notified, cancelled} {
		ids[d.Key] = env.evUserSchedule(owner, d.Key, once, dueNow())
	}
	sysID := env.insertSchedule(system.Key, Timing{}, dueNow())

	a := env.engine("a")
	var n notices
	a.hooks.NotifyUserRun = n.hook
	var sysMu sync.Mutex
	var sys []SystemFailure
	a.hooks.NotifySystemFailure = func(_ context.Context, _ pgx.Tx, f SystemFailure) error {
		sysMu.Lock()
		defer sysMu.Unlock()
		sys = append(sys, f)
		return nil
	}
	ctx := context.Background()
	a.claimPass(ctx)
	waitFor(t, "cancellable run", func() bool { return len(env.runs(ids[cancelled.Key])) == 1 })
	if err := a.CancelRun(ctx, env.runs(ids[cancelled.Key])[0].id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "all runs ended", func() bool {
		for _, id := range append([]string{sysID}, ids[ok.Key], ids[fails.Key], ids[skips.Key], ids[notified.Key], ids[cancelled.Key]) {
			if r := env.runs(id); len(r) != 1 || r[0].status == "running" {
				return false
			}
		}
		return !env.schedule(ids[cancelled.Key]).Enabled && env.schedule(sysID).LastStatus != nil
	})

	okRun := env.runs(ids[ok.Key])[0].id
	if v, _ := gotUser.Load(okRun); v != owner {
		t.Fatalf("RunContext.UserID = %v, want %s", v, owner)
	}
	var rowUser string
	if err := env.pool.QueryRow(ctx, `SELECT user_id FROM background_jobs WHERE id = $1::uuid`, okRun).Scan(&rowUser); err != nil || rowUser != owner {
		t.Fatalf("run row user = %s, %v", rowUser, err)
	}
	byTask := map[string]UserRun{}
	for _, r := range n.all() {
		if _, dup := byTask[r.TaskKey]; dup {
			t.Fatalf("notified twice for %s", r.TaskKey)
		}
		byTask[r.TaskKey] = r
	}
	if len(byTask) != 2 {
		t.Fatalf("notices = %+v", n.all())
	}
	if r := byTask[ok.Key]; r.JobID != okRun || r.UserID != owner || r.JobType != ok.JobType || r.Failed {
		t.Fatalf("success notice = %+v", r)
	}
	if r := byTask[fails.Key]; r.JobID != env.runs(ids[fails.Key])[0].id || r.UserID != owner || r.JobType != fails.JobType || !r.Failed {
		t.Fatalf("failure notice = %+v", r)
	}
	sysMu.Lock()
	defer sysMu.Unlock()
	if len(sys) != 1 || sys[0].TaskKey != system.Key {
		t.Fatalf("system notifications = %+v", sys)
	}
}

// A run that found nothing to do ends its once schedule like a success, but
// leaves no row and tells nobody.
func TestEngine_NothingToDoLeavesNoTrace(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("u_idle", func(context.Context, RunContext) error { return ErrNothingToDo }, func(d *Definition) { d.Scope = ScopeUser })
	a := env.engine("a")
	var n notices
	a.hooks.NotifyUserRun = n.hook
	started, err := a.StartUserRun(t.Context(), env.evUser(), def.Key, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.claimPass(context.Background())
	waitFor(t, "the end of the run", func() bool { return !env.schedule(started.ScheduleID).Enabled })
	s := env.schedule(started.ScheduleID)
	if s.LastStatus == nil || *s.LastStatus != "completed" || s.LastJobID != nil || s.NextRunAt != nil {
		t.Errorf("schedule = %+v", s)
	}
	if runs := env.runs(started.ScheduleID); len(runs) != 0 || len(n.all()) != 0 {
		t.Errorf("%d runs and %d notices, want none", len(runs), len(n.all()))
	}
}

// A failing owner notification is best effort: the completion commits.
func TestEngine_UserNotificationFailureKeepsCompletion(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("u_notifyfail", func(context.Context, RunContext) error { return nil },
		func(d *Definition) { d.Scope = ScopeUser; d.UserSchedulable = true })
	at := time.Now().Add(-time.Second)
	id := env.evUserSchedule(env.evUser(), def.Key, Timing{Kind: KindOnce, RunAt: &at}, dueNow())
	a := env.engine("a")
	var calls atomic.Int32
	a.hooks.NotifyUserRun = func(ctx context.Context, tx pgx.Tx, _ UserRun) error {
		calls.Add(1)
		_, err := tx.Exec(ctx, `SELECT 1/0`)
		return err
	}
	a.claimPass(context.Background())
	waitFor(t, "completed run", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })
	if s := env.schedule(id); s.Enabled || s.LastStatus == nil || *s.LastStatus != "completed" || calls.Load() != 1 {
		t.Fatalf("schedule = %+v, calls = %d", s, calls.Load())
	}
}

// evUser inserts a user for user-scope schedules of this test; the cleanup
// deletes it (and with it its schedules).
func (env *engineTestEnv) evUser() string {
	env.t.Helper()
	id := uuid.NewString()
	if _, err := env.pool.Exec(context.Background(),
		`INSERT INTO users (id, username) VALUES ($1::uuid, $2)`, id, env.prefix+"-"+id[:8]); err != nil {
		env.t.Fatalf("insert user: %v", err)
	}
	env.t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, id)
	})
	return id
}

// evUserSchedule adds a user-scope schedule of key owned by userID.
func (env *engineTestEnv) evUserSchedule(userID, key string, timing Timing, next *time.Time) string {
	env.t.Helper()
	timing = timing.Normalize("UTC", time.Now())
	args := append([]any{key, userID, next}, timingArgs(timing)...)
	var id string
	if err := env.pool.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, user_id, next_run_at, `+timingColumns+`)
		VALUES ($1, 'user', $2::uuid, $3, `+timingValuesClause(4)+`) RETURNING id::text`, args...).Scan(&id); err != nil {
		env.t.Fatalf("insert user schedule: %v", err)
	}
	return id
}

// notices records NotifyUserRun calls.
type notices struct {
	mu   sync.Mutex
	list []UserRun
}

func (n *notices) hook(_ context.Context, _ pgx.Tx, r UserRun) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, r)
	return nil
}

func (n *notices) all() []UserRun {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]UserRun(nil), n.list...)
}
