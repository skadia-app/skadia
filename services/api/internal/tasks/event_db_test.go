package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// registerEventTask adds a user-scope task with the event spacing of the
// recompute task that follows the events "changed" and "other" of env.
func (env *engineTestEnv) registerEventTask(name string, run func(ctx context.Context, rc RunContext) error, mut ...func(*Definition)) *Definition {
	return env.register(name, run, append([]func(*Definition){func(d *Definition) {
		d.Scope = ScopeUser
		d.UserSchedulable = true
		d.EventMinInterval = 24 * time.Hour
		d.EventKeys = []string{env.key("changed"), env.key("other")}
	}}, mut...)...)
}

func (env *engineTestEnv) evSetSchedule(id, set string, args ...any) {
	env.t.Helper()
	if _, err := env.pool.Exec(context.Background(), `UPDATE task_schedules SET `+set+` WHERE id = $1::uuid`,
		append([]any{id}, args...)...); err != nil {
		env.t.Fatalf("update schedule: %v", err)
	}
}

func bboxPayload(boxes ...[4]float64) json.RawMessage {
	return mustJSON(map[string]any{"bboxes": boxes})
}

func evNear(got *time.Time, want time.Time) bool {
	return got != nil && got.Sub(want).Abs() < 30*time.Second
}

var (
	boxP = [4]float64{7.1, 46.1, 7.4, 46.3}
	boxQ = [4]float64{8.5, 47.2, 8.7, 47.4}
)

// The emitter's SQL merge applies the same rule as mergeEvents.
func TestEventMergeSQLMatchesGo(t *testing.T) {
	env := newEngineTestEnv(t)
	for _, c := range eventMergeCases {
		var got string
		if err := env.pool.QueryRow(context.Background(),
			`SELECT (`+eventMergeSQL("$1::jsonb", "$2::jsonb")+`)::text`, c.older, c.newer).Scan(&got); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !sameJSON(t, []byte(got), c.want) {
			t.Errorf("%s: SQL merge = %s, want %s", c.name, got, c.want)
		}
		if goMerge := mergeEvents([]byte(c.older), []byte(c.newer)); !sameJSON(t, goMerge, got) {
			t.Errorf("%s: Go %s and SQL %s differ", c.name, goMerge, got)
		}
	}
	// A missing pending event takes the payload as it is.
	var got string
	if err := env.pool.QueryRow(context.Background(),
		`SELECT (`+eventMergeSQL("NULL::jsonb", "$1::jsonb")+`)::text`, `{"a":[1,1]}`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !sameJSON(t, []byte(got), `{"a":[1,1]}`) {
		t.Errorf("NULL older = %s", got)
	}
}

// Two events become one pending payload with the bboxes of both (without
// duplicates) on every enabled event schedule of the key; the schedule is
// due ten minutes after the first event, or EventMinInterval after its last
// run when that is later. Switched-off schedules, other keys, tasks outside
// the catalogue, tasks that do not follow the key and schedules that are
// already due keep their state.
func TestEngine_EmitEventBatchesAndSpaces(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerEventTask("evbatch", func(context.Context, RunContext) error { return nil })
	key := env.key("changed")
	ev := Timing{Kind: KindEvent, EventKey: key}
	u1, u2, u3, u4, u5, u6 := env.evUser(), env.evUser(), env.evUser(), env.evUser(), env.evUser(), env.evUser()
	fresh := env.evUserSchedule(u1, def.Key, ev, nil)
	recent := env.evUserSchedule(u2, def.Key, ev, nil)
	env.evSetSchedule(recent, `last_run_at = now() - interval '1 hour'`)
	off := env.evUserSchedule(u3, def.Key, ev, nil)
	env.evSetSchedule(off, `enabled = false`)
	otherKey := env.evUserSchedule(u4, def.Key, Timing{Kind: KindEvent, EventKey: env.key("other")}, nil)
	unknown := env.evUserSchedule(u5, env.key("not_in_catalogue"), ev, nil)
	// A task of the catalogue that follows another event only.
	otherTask := env.registerEventTask("evotherkey", func(context.Context, RunContext) error { return nil },
		func(d *Definition) { d.EventKeys = []string{env.key("other")} })
	notFollowing := env.evUserSchedule(env.evUser(), otherTask.Key, ev, nil)
	retryAt := time.Now().Add(time.Hour)
	due := env.evUserSchedule(u6, def.Key, ev, &retryAt)
	env.evSetSchedule(due, `next_trigger = 'retry', retry_attempt = 1, pending_event = $2::jsonb`, string(bboxPayload(boxQ)))

	a := env.engine("a")
	ctx := context.Background()
	start := time.Now()
	for _, p := range []json.RawMessage{bboxPayload(boxP), bboxPayload(boxQ, boxP)} {
		n, err := a.EmitEvent(ctx, key, p)
		if err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("schedules touched = %d, want 3", n)
		}
	}
	both := string(bboxPayload(boxP, boxQ))

	s := env.schedule(fresh)
	if !sameJSON(t, s.PendingEvent, both) || !evNear(s.NextRunAt, start.Add(10*time.Minute)) ||
		s.NextTrigger == nil || *s.NextTrigger != TriggerEvent {
		t.Errorf("fresh schedule = pending %s, next %v, trigger %v", s.PendingEvent, s.NextRunAt, s.NextTrigger)
	}
	s = env.schedule(recent)
	if !sameJSON(t, s.PendingEvent, both) || !evNear(s.NextRunAt, start.Add(23*time.Hour)) {
		t.Errorf("recently run schedule = pending %s, next %v", s.PendingEvent, s.NextRunAt)
	}
	s = env.schedule(due)
	if !sameJSON(t, s.PendingEvent, string(bboxPayload(boxQ, boxP))) || !evNear(s.NextRunAt, retryAt) ||
		s.NextTrigger == nil || *s.NextTrigger != TriggerRetry {
		t.Errorf("due schedule = pending %s, next %v, trigger %v", s.PendingEvent, s.NextRunAt, s.NextTrigger)
	}
	for name, id := range map[string]string{"switched off": off, "other key": otherKey, "unknown task": unknown, "task without the key": notFollowing} {
		if s := env.schedule(id); s.PendingEvent != nil || s.NextRunAt != nil || s.NextTrigger != nil {
			t.Errorf("%s schedule touched: pending %s, next %v", name, s.PendingEvent, s.NextRunAt)
		}
	}

	// Invalid input changes nothing.
	if _, err := a.EmitEvent(ctx, key, json.RawMessage(`[1]`)); err == nil {
		t.Error("non-object payload accepted")
	}
	if _, err := a.EmitEvent(ctx, "", bboxPayload(boxP)); err == nil {
		t.Error("empty key accepted")
	}
	// An event without payload is still pending.
	if n, err := a.EmitEvent(ctx, env.key("other"), nil); err != nil || n != 1 {
		t.Fatalf("empty payload: %d, %v", n, err)
	}
	if s := env.schedule(otherKey); string(s.PendingEvent) != `{}` || s.NextRunAt == nil {
		t.Errorf("empty payload = pending %s, next %v", s.PendingEvent, s.NextRunAt)
	}
}

// The package-level EmitEvent needs an installed engine.
func TestEmitEventWithoutEngine(t *testing.T) {
	prev := Default()
	SetDefault(nil)
	t.Cleanup(func() { SetDefault(prev) })
	if _, err := EmitEvent(context.Background(), "k", nil); !errors.Is(err, ErrNoEngine) {
		t.Fatalf("err = %v", err)
	}
}

// eventRunner is a Run that records the event of every run and blocks until
// released; fail makes the released run fail.
type eventRunner struct {
	mu      sync.Mutex
	events  []string
	users   []string
	started chan string
	release chan error
}

func newEventRunner() *eventRunner {
	return &eventRunner{started: make(chan string, 8), release: make(chan error, 8)}
}

func (r *eventRunner) run(ctx context.Context, rc RunContext) error {
	r.mu.Lock()
	r.events = append(r.events, string(rc.Event))
	r.users = append(r.users, rc.UserID)
	r.mu.Unlock()
	r.started <- rc.JobID
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-r.release:
		return err
	}
}

func (r *eventRunner) waitStart(t *testing.T) string {
	t.Helper()
	select {
	case id := <-r.started:
		return id
	case <-time.After(15 * time.Second):
		t.Fatal("run did not start")
	}
	return ""
}

func (r *eventRunner) event(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.events[i]
}

// emitAndMakeDue emits payload and moves the schedule's due time to now.
func emitAndMakeDue(t *testing.T, env *engineTestEnv, e *testEngine, key, id string, payload json.RawMessage) {
	t.Helper()
	if _, err := e.EmitEvent(context.Background(), key, payload); err != nil {
		t.Fatal(err)
	}
	env.evSetSchedule(id, `next_run_at = now() - interval '1 second'`)
}

// An event that arrives while the schedule's run is active only waits in
// pending_event; the completion makes the follow-up due by the event
// spacing, and the follow-up gets that payload. Runs that events start
// without the owner asking do not notify on success.
func TestEngine_EventDuringRunLeadsToSecondRun(t *testing.T) {
	env := newEngineTestEnv(t)
	r := newEventRunner()
	def := env.registerEventTask("evduring", r.run)
	key := env.key("changed")
	user := env.evUser()
	id := env.evUserSchedule(user, def.Key, Timing{Kind: KindEvent, EventKey: key}, nil)
	a := env.engine("a")
	var n notices
	a.hooks.NotifyUserRun = n.hook
	ctx := context.Background()

	emitAndMakeDue(t, env, a, key, id, bboxPayload(boxP))
	a.claimPass(ctx)
	first := r.waitStart(t)
	if !sameJSON(t, []byte(r.event(0)), string(bboxPayload(boxP))) {
		t.Fatalf("first run event = %s", r.event(0))
	}
	runs := env.runs(id)
	if len(runs) != 1 || runs[0].triggeredBy != TriggerEvent {
		t.Fatalf("runs = %+v", runs)
	}
	if got, err := a.EmitEvent(ctx, key, bboxPayload(boxQ)); err != nil || got != 1 {
		t.Fatalf("emit during run: %d, %v", got, err)
	}
	if s := env.schedule(id); s.NextRunAt != nil || !sameJSON(t, s.PendingEvent, string(bboxPayload(boxQ))) {
		t.Fatalf("during run = next %v, pending %s", s.NextRunAt, s.PendingEvent)
	}
	r.release <- nil
	waitFor(t, "first run completed", func() bool { st, _, _ := env.jobStatus(first); return st == "completed" })
	s := env.schedule(id)
	if !evNear(s.NextRunAt, time.Now().Add(24*time.Hour)) || s.NextTrigger == nil || *s.NextTrigger != TriggerEvent ||
		!sameJSON(t, s.PendingEvent, string(bboxPayload(boxQ))) {
		t.Fatalf("after run = next %v, trigger %v, pending %s", s.NextRunAt, s.NextTrigger, s.PendingEvent)
	}
	env.evSetSchedule(id, `next_run_at = now() - interval '1 second'`)
	a.claimPass(ctx)
	second := r.waitStart(t)
	if !sameJSON(t, []byte(r.event(1)), string(bboxPayload(boxQ))) {
		t.Fatalf("second run event = %s", r.event(1))
	}
	r.release <- nil
	waitFor(t, "second run completed", func() bool { st, _, _ := env.jobStatus(second); return st == "completed" })
	if s := env.schedule(id); s.NextRunAt != nil || s.PendingEvent != nil {
		t.Fatalf("idle = next %v, pending %s", s.NextRunAt, s.PendingEvent)
	}
	if got := n.all(); len(got) != 0 {
		t.Fatalf("event runs notified: %+v", got)
	}
}

// A run stopped by an orderly shutdown hands its bboxes on together with
// those that arrived meanwhile, and nobody is notified; the run that takes
// its place works on both.
func TestEngine_EventShutdownKeepsBothPayloads(t *testing.T) {
	env := newEngineTestEnv(t)
	r := newEventRunner()
	def := env.registerEventTask("evshutdown", r.run)
	key := env.key("changed")
	user := env.evUser()
	id := env.evUserSchedule(user, def.Key, Timing{Kind: KindEvent, EventKey: key}, nil)
	a := env.engine("a")
	var n notices
	a.hooks.NotifyUserRun = n.hook
	ctx := context.Background()

	emitAndMakeDue(t, env, a, key, id, bboxPayload(boxP))
	a.claimPass(ctx)
	first := r.waitStart(t)
	if _, err := a.EmitEvent(ctx, key, bboxPayload(boxQ, boxP)); err != nil {
		t.Fatal(err)
	}
	a.BeginShutdown(ctx)
	waitFor(t, "shutdown completion", func() bool { st, _, _ := env.jobStatus(first); return st == "failed" })
	both := string(bboxPayload(boxP, boxQ))
	s := env.schedule(id)
	if !sameJSON(t, s.PendingEvent, both) || s.NextRunAt == nil || time.Since(*s.NextRunAt) > time.Minute {
		t.Fatalf("after shutdown = pending %s, next %v", s.PendingEvent, s.NextRunAt)
	}
	b := env.engine("b")
	b.hooks.NotifyUserRun = n.hook
	b.claimPass(ctx)
	second := r.waitStart(t)
	if !sameJSON(t, []byte(r.event(1)), both) {
		t.Fatalf("restarted run event = %s", r.event(1))
	}
	r.release <- nil
	waitFor(t, "restarted run completed", func() bool { st, _, _ := env.jobStatus(second); return st == "completed" })
	if got := n.all(); len(got) != 0 {
		t.Fatalf("notified: %+v", got)
	}
}

// A failed event run is retried with its bboxes and those that arrived
// meanwhile; only the final failure notifies the owner.
func TestEngine_EventRetryKeepsBothPayloads(t *testing.T) {
	env := newEngineTestEnv(t)
	r := newEventRunner()
	def := env.registerEventTask("evretry", r.run, func(d *Definition) { d.Retry = []time.Duration{time.Hour} })
	key := env.key("changed")
	user := env.evUser()
	id := env.evUserSchedule(user, def.Key, Timing{Kind: KindEvent, EventKey: key}, nil)
	a := env.engine("a")
	var n notices
	a.hooks.NotifyUserRun = n.hook
	ctx := context.Background()

	emitAndMakeDue(t, env, a, key, id, bboxPayload(boxP))
	a.claimPass(ctx)
	first := r.waitStart(t)
	if _, err := a.EmitEvent(ctx, key, bboxPayload(boxQ)); err != nil {
		t.Fatal(err)
	}
	r.release <- errors.New("boom")
	waitFor(t, "first run failed", func() bool { st, _, _ := env.jobStatus(first); return st == "failed" })
	both := string(bboxPayload(boxP, boxQ))
	s := env.schedule(id)
	if !sameJSON(t, s.PendingEvent, both) || !evNear(s.NextRunAt, time.Now().Add(time.Hour)) ||
		s.NextTrigger == nil || *s.NextTrigger != TriggerRetry || s.RetryAttempt != 1 {
		t.Fatalf("after failure = pending %s, next %v, trigger %v, attempt %d", s.PendingEvent, s.NextRunAt, s.NextTrigger, s.RetryAttempt)
	}
	if got := n.all(); len(got) != 0 {
		t.Fatalf("a failure with a retry left notified: %+v", got)
	}
	env.evSetSchedule(id, `next_run_at = now() - interval '1 second'`)
	a.claimPass(ctx)
	second := r.waitStart(t)
	if !sameJSON(t, []byte(r.event(1)), both) {
		t.Fatalf("retry event = %s", r.event(1))
	}
	if runs := env.runs(id); runs[1].triggeredBy != TriggerRetry {
		t.Fatalf("retry trigger = %s", runs[1].triggeredBy)
	}
	r.release <- errors.New("boom again")
	waitFor(t, "retry failed", func() bool { st, _, _ := env.jobStatus(second); return st == "failed" })
	waitFor(t, "owner notified", func() bool { return len(n.all()) == 1 })
	got := n.all()[0]
	if got.JobID != second || got.UserID != user || got.TaskKey != def.Key || got.JobType != def.JobType || !got.Failed {
		t.Fatalf("notice = %+v", got)
	}
	if s := env.schedule(id); s.PendingEvent != nil || s.NextRunAt != nil || s.ConsecutiveFailures != 1 {
		t.Fatalf("after final failure = pending %s, next %v, failures %d", s.PendingEvent, s.NextRunAt, s.ConsecutiveFailures)
	}
}

// Under concurrent emissions no payload is lost: every bbox ends up in the
// pending event exactly once.
func TestEngine_ConcurrentEmitsLoseNoBBox(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.registerEventTask("evconc", func(context.Context, RunContext) error { return nil })
	key := env.key("changed")
	id := env.evUserSchedule(env.evUser(), def.Key, Timing{Kind: KindEvent, EventKey: key}, nil)
	a := env.engine("a")
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Go(func() {
			box := [4]float64{float64(i), 0, float64(i) + 0.5, 1}
			if _, err := a.EmitEvent(context.Background(), key, bboxPayload(box, boxP)); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var got struct {
		BBoxes [][4]float64 `json:"bboxes"`
	}
	if err := json.Unmarshal(env.schedule(id).PendingEvent, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.BBoxes) != n+1 {
		t.Fatalf("bboxes = %v, want %d distinct", got.BBoxes, n+1)
	}
}
