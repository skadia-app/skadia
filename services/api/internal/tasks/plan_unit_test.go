package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func intervalSchedule(sec int) scheduleRow {
	return scheduleRow{ID: "s", TaskKey: "t", Scope: ScopeSystem, Enabled: true,
		Timing: Timing{Kind: KindInterval, IntervalSeconds: sec}}
}

func TestPlanCompletionRetryThenFinalFailure(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Minute, 5 * time.Minute}}
	s := intervalSchedule(3600)
	fail := outcome{kind: outcomeFailed, text: "boom"}

	u := planCompletion(s, def, fail, runInfo{event: []byte(`{"a":1}`)}, now)
	if u.retryAttempt != 1 || !u.next.Equal(now.Add(time.Minute)) || *u.nextTrigger != TriggerRetry || u.notify {
		t.Fatalf("first failure = %+v", u)
	}
	if string(u.pendingEvent) != `{"a":1}` {
		t.Fatalf("retry must inherit the event, got %s", u.pendingEvent)
	}
	if u.consecutiveFailures != 0 {
		t.Fatalf("retry counts no consecutive failure")
	}
	s.RetryAttempt = 1
	u = planCompletion(s, def, fail, runInfo{}, now)
	if u.retryAttempt != 2 || !u.next.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("second failure = %+v", u)
	}
	s.RetryAttempt = 2
	u = planCompletion(s, def, fail, runInfo{}, now)
	if u.retryAttempt != 0 || u.consecutiveFailures != 1 || !u.notify || u.nextTrigger != nil ||
		!u.next.Equal(now.Add(time.Hour)) || *u.lastStatus != "failed" || *u.lastError != "boom" {
		t.Fatalf("final failure = %+v", u)
	}
}

func TestPlanCompletionInterruptedRetryOnlyWhenAllowed(t *testing.T) {
	now := time.Now()
	def := &Definition{Key: "t", Retry: []time.Duration{time.Minute}}
	s := intervalSchedule(600)
	u := planCompletion(s, def, outcome{kind: outcomeFailed, code: CodeInterrupted}, runInfo{}, now)
	if u.retryAttempt != 0 || u.consecutiveFailures != 1 {
		t.Fatalf("interrupted without RetryInterrupted must be final: %+v", u)
	}
	def.RetryInterrupted = true
	u = planCompletion(s, def, outcome{kind: outcomeFailed, code: CodeInterrupted}, runInfo{}, now)
	if u.retryAttempt != 1 {
		t.Fatalf("interrupted with RetryInterrupted must retry: %+v", u)
	}
	u = planCompletion(s, def, outcome{kind: outcomeFailed, code: CodeCancelled}, runInfo{}, now)
	if u.retryAttempt != 0 || u.notify {
		t.Fatalf("an admin cancel neither retries nor notifies: %+v", u)
	}
}

// A run stopped at its time limit is retried like any failure, unless the
// task makes the timeout final: then it fails for good and notifies.
func TestPlanCompletionTimeoutFinal(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Hour}}
	s := intervalSchedule(3600)
	timeout := outcome{kind: outcomeFailed, code: CodeTimeout}
	if u := planCompletion(s, def, timeout, runInfo{}, now); u.retryAttempt != 1 || u.notify {
		t.Fatalf("timeout without TimeoutFinal must retry: %+v", u)
	}
	def.TimeoutFinal = true
	u := planCompletion(s, def, timeout, runInfo{}, now)
	if u.retryAttempt != 0 || u.consecutiveFailures != 1 || !u.notify || u.nextTrigger != nil || *u.lastError != CodeTimeout {
		t.Fatalf("timeout with TimeoutFinal must be final: %+v", u)
	}
	if u := planCompletion(s, def, outcome{kind: outcomeFailed, text: "boom"}, runInfo{}, now); u.retryAttempt != 1 {
		t.Fatalf("TimeoutFinal must not stop other retries: %+v", u)
	}
}

func TestPlanCompletionServiceHoldoff(t *testing.T) {
	now := time.Now()
	s := intervalSchedule(180)
	def := &Definition{Key: "t", Retry: []time.Duration{3 * time.Minute, 6 * time.Minute}}
	fail := outcome{kind: outcomeFailed, text: "rate limited"}
	s.ConsecutiveFailures = 2
	for attempt := 1; attempt <= 2; attempt++ {
		u := planCompletion(s, def, fail, runInfo{}, now)
		s.RetryAttempt, s.LastError, s.LastStatus = u.retryAttempt, u.lastError, u.lastStatus
		wait := &SkippedError{PreserveFailures: true, RetryAfter: 12 * time.Minute}
		u = planCompletion(s, def, classify(wait, false, context.Background()), runInfo{}, now)
		if u.notify || u.retryAttempt != attempt || u.consecutiveFailures != 2 || *u.lastError != "rate limited" || *u.lastStatus != "failed" || *u.nextTrigger != TriggerRetry || !u.next.Equal(now.Add(wait.RetryAfter)) {
			t.Fatalf("hold-off: %+v", u)
		}
	}
	if u := planCompletion(s, def, fail, runInfo{}, now); !u.notify || u.consecutiveFailures != 3 {
		t.Fatalf("third failed request: %+v", u)
	}
}

func TestPlanCompletionSkipAndSuccess(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t"}
	s := intervalSchedule(600)
	s.ConsecutiveFailures, s.RetryAttempt = 3, 1
	u := planCompletion(s, def, outcome{kind: outcomeSkipped, skip: &SkippedError{RetryAfter: 10 * time.Minute, Reason: "lock busy"}}, runInfo{}, now)
	if !u.next.Equal(now.Add(10*time.Minute)) || u.consecutiveFailures != 0 || u.retryAttempt != 0 || *u.lastStatus != "skipped" {
		t.Fatalf("skip = %+v", u)
	}
	u = planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now)
	if !u.next.Equal(now.Add(10*time.Minute)) || *u.lastStatus != "completed" || u.lastError != nil {
		t.Fatalf("success = %+v", u)
	}
}

func TestPlanCompletionRerunWinsAfterFailure(t *testing.T) {
	now := time.Now()
	def := &Definition{Key: "t", Retry: []time.Duration{time.Hour}}
	s := intervalSchedule(600)
	s.RerunRequested, s.IgnoreWindowOnce = true, true
	u := planCompletion(s, def, outcome{kind: outcomeFailed, text: "x"}, runInfo{}, now)
	if !u.next.Equal(now) || *u.nextTrigger != TriggerManual || u.rerunRequested || *u.lastStatus != "failed" {
		t.Fatalf("rerun after failure = %+v", u)
	}
	s.IgnoreWindowOnce = false
	u = planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now)
	if *u.nextTrigger != TriggerTask || u.ignoreWindowOnce {
		t.Fatalf("automatic rerun = %+v", u)
	}
}

func TestPlanCompletionOnceLifeCycle(t *testing.T) {
	now := time.Now()
	def := &Definition{Key: "t", Retry: []time.Duration{time.Minute}}
	s := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindOnce, RunAt: new(now.Add(-time.Minute))}}
	u := planCompletion(s, def, outcome{kind: outcomeFailed, text: "x"}, runInfo{}, now)
	if !u.enabled || u.next == nil {
		t.Fatalf("once with a retry pending stays enabled: %+v", u)
	}
	s.RetryAttempt = 1
	u = planCompletion(s, def, outcome{kind: outcomeFailed, text: "x"}, runInfo{}, now)
	if u.enabled || u.next != nil {
		t.Fatalf("once after final failure is disabled: %+v", u)
	}
	s.RetryAttempt = 0
	u = planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now)
	if u.enabled || u.next != nil {
		t.Fatalf("once after success is disabled: %+v", u)
	}
	s.RerunRequested = true
	u = planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now)
	if !u.enabled || u.next == nil {
		t.Fatalf("once with a rerun requested stays enabled: %+v", u)
	}
}

func TestPlanCompletionShutdown(t *testing.T) {
	now := time.Now()
	def := &Definition{Key: "t", Retry: []time.Duration{time.Minute}}
	s := intervalSchedule(600)
	s.ConsecutiveFailures, s.RetryAttempt = 2, 1
	s.LastStatus = new("failed")
	s.PendingEvent = []byte(`{"b":2}`)
	u := planCompletion(s, def, outcome{kind: outcomeShutdown}, runInfo{triggeredBy: TriggerManual, event: []byte(`{"a":1}`)}, now)
	if !u.next.Equal(now) || *u.nextTrigger != TriggerManual || !u.ignoreWindowOnce {
		t.Fatalf("manual run after shutdown = %+v", u)
	}
	if u.consecutiveFailures != 2 || u.retryAttempt != 1 || *u.lastStatus != "failed" || u.notify {
		t.Fatalf("shutdown must not touch failure bookkeeping: %+v", u)
	}
	var ev map[string]int
	_ = json.Unmarshal(u.pendingEvent, &ev)
	if ev["a"] != 1 || ev["b"] != 2 {
		t.Fatalf("events merged = %s", u.pendingEvent)
	}
	u = planCompletion(s, def, outcome{kind: outcomeShutdown}, runInfo{triggeredBy: TriggerSchedule}, now)
	if *u.nextTrigger != TriggerStart || u.ignoreWindowOnce {
		t.Fatalf("scheduled run after shutdown = %+v", u)
	}
	s.RerunRequested, s.IgnoreWindowOnce = true, true
	u = planCompletion(s, def, outcome{kind: outcomeShutdown}, runInfo{triggeredBy: TriggerSchedule}, now)
	if *u.nextTrigger != TriggerManual || u.rerunRequested {
		t.Fatalf("waiting manual request after shutdown = %+v", u)
	}
}

func TestPlanCompletionDisabledLeavesNoNext(t *testing.T) {
	s := intervalSchedule(600)
	s.Enabled = false
	s.RerunRequested = true
	u := planCompletion(s, &Definition{Key: "t"}, outcome{kind: outcomeSuccess}, runInfo{}, time.Now())
	if u.next != nil || u.rerunRequested {
		t.Fatalf("disabled schedule = %+v", u)
	}
}

func TestPlanCompletionEventNext(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", EventMinInterval: time.Hour}
	s := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindEvent, EventKey: "e"}, LastRunAt: new(now.Add(-5 * time.Minute))}
	if u := planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now); u.next != nil {
		t.Fatalf("idle event schedule = %+v", u)
	}
	s.PendingEvent = []byte(`{}`)
	u := planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now)
	if !u.next.Equal(now.Add(55 * time.Minute)) {
		t.Fatalf("event next = %s", u.next)
	}
}

func TestClassify(t *testing.T) {
	bg := context.Background()
	if o := classify(nil, false, bg); o.kind != outcomeSuccess {
		t.Fatal("nil error is success")
	}
	if o := classify(&SkippedError{Reason: "x"}, false, bg); o.kind != outcomeSkipped {
		t.Fatal("skip")
	}
	if o := classify(fmt.Errorf("run: %w", ErrNothingToDo), false, bg); o.kind != outcomeSuccess || !o.traceless {
		t.Errorf("nothing to do = %+v", o)
	}
	if o := classify(errors.New("x"), true, bg); o.code != CodePanic {
		t.Fatal("panic")
	}
	for cause, want := range map[error]string{
		ErrCauseCancelled: CodeCancelled, ErrCauseTimeout: CodeTimeout, ErrCauseDiskLow: CodeDiskLow,
		ErrCauseOwnershipLost: CodeInterrupted,
	} {
		ctx, cancel := context.WithCancelCause(bg)
		cancel(cause)
		if o := classify(ctx.Err(), false, ctx); o.kind != outcomeFailed || o.code != want {
			t.Errorf("cause %v -> %+v", cause, o)
		}
	}
	ctx, cancel := context.WithCancelCause(bg)
	cancel(ErrCauseShutdown)
	if o := classify(ctx.Err(), false, ctx); o.kind != outcomeShutdown {
		t.Fatal("shutdown")
	}
	// A run that finished despite a cancellation is a success.
	if o := classify(nil, false, ctx); o.kind != outcomeSuccess {
		t.Fatal("nil after cancel")
	}
}

func TestSafeRunRecoversPanic(t *testing.T) {
	def := &Definition{Key: "p", Run: func(context.Context, RunContext) error { panic("kaputt") }}
	err, panicked := safeRun(context.Background(), def, RunContext{})
	if !panicked || err == nil || !strings.Contains(err.Error(), "kaputt") {
		t.Fatalf("safeRun = %v, %v", err, panicked)
	}
}

func TestBeginUnitLimits(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j := &localJob{engineRun: true, maxRuntime: time.Hour}
	j.beginUnit("", 0, now)
	if j.overLimit(now.Add(59*time.Minute)) || !j.overLimit(now.Add(61*time.Minute)) {
		t.Fatal("0 = MaxRuntime")
	}
	j.beginUnit("region", 10*time.Minute, now.Add(61*time.Minute))
	if j.overLimit(now.Add(70*time.Minute)) || !j.overLimit(now.Add(72*time.Minute)) {
		t.Fatal("BeginUnit restarts the clock with its own limit")
	}
	j.beginUnit("huge", NoLimit, now)
	if j.overLimit(now.Add(1000 * time.Hour)) {
		t.Fatal("NoLimit never times out")
	}
}

func TestRegisterValidation(t *testing.T) {
	c := NewCatalog()
	run := func(context.Context, RunContext) error { return nil }
	c.Register(Definition{Key: "a.b", Run: run, MaxRuntime: time.Minute})
	mustPanic := func(name string, d Definition) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: expected panic", name)
			}
		}()
		c.Register(d)
	}
	mustPanic("duplicate", Definition{Key: "a.b", Run: run, MaxRuntime: time.Minute})
	mustPanic("no runtime", Definition{Key: "a.c", Run: run})
	mustPanic("bad volume", Definition{Key: "a.d", Run: run, MaxRuntime: time.Minute, NeedsVolumes: []string{"tmp"}})
	mustPanic("instance without every", Definition{Key: "a.e", Run: run, Locality: Instance})
	mustPanic("bad builtin timing", Definition{Key: "a.f", Run: run, MaxRuntime: time.Minute,
		Builtin: &BuiltinSchedule{Key: "a.f", Timing: Timing{Kind: KindInterval, IntervalSeconds: 5}}})
	d, ok := c.Lookup("a.b")
	if !ok || d.JobType != "a.b" || d.Scope != ScopeSystem {
		t.Fatalf("defaults = %+v", d)
	}
}

func TestParseWorkerModeAndVolumes(t *testing.T) {
	if r, err := ParseWorkerMode(""); !r || err != nil {
		t.Fatal("default all")
	}
	if r, err := ParseWorkerMode("none"); r || err != nil {
		t.Fatal("none")
	}
	if _, err := ParseWorkerMode("some"); err == nil {
		t.Fatal("invalid mode")
	}
	v, err := ParseVolumes("")
	if err != nil || len(v) != len(AllVolumes) {
		t.Fatal("default all volumes")
	}
	v, err = ParseVolumes(" osm, DEM ,osm")
	if err != nil || len(v) != 2 || v[0] != "osm" || v[1] != "dem" {
		t.Fatalf("volumes = %v %v", v, err)
	}
	if _, err := ParseVolumes("osm,tiles"); err == nil {
		t.Fatal("unknown volume")
	}
}

func TestClassifyEngineCauseWinsOverRunResult(t *testing.T) {
	for _, tc := range []struct {
		cause error
		code  string
	}{{ErrCauseTimeout, CodeTimeout}, {ErrCauseDiskLow, CodeDiskLow}} {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(tc.cause)
		for _, runErr := range []error{nil, &SkippedError{Reason: "x"}, errors.New("other")} {
			if o := classify(runErr, false, ctx); o.kind != outcomeFailed || o.code != tc.code {
				t.Fatalf("cause %v, run error %v: outcome = %+v", tc.cause, runErr, o)
			}
		}
	}
}

func TestPlanCompletionSkipWithoutDelayWaitsAMinute(t *testing.T) {
	now := time.Now()
	u := planCompletion(intervalSchedule(3600), &Definition{Key: "t"},
		outcome{kind: outcomeSkipped, skip: &SkippedError{Reason: "busy"}}, runInfo{}, now)
	if u.next == nil || u.next.Before(now.Add(minSkipRetry)) {
		t.Fatalf("skip with RetryAfter 0 due at %v", u.next)
	}
}

func TestParseVolumesRejectsAnEmptyList(t *testing.T) {
	for _, v := range []string{",", " , ", ",,"} {
		if _, err := ParseVolumes(v); err == nil {
			t.Fatalf("ParseVolumes(%q) accepted", v)
		}
	}
}

func TestTimingRejectsLocalZone(t *testing.T) {
	cal := Timing{Kind: KindCalendar, Frequency: FreqDaily, Every: 1, Time: "03:00", Timezone: "Local"}
	if err := cal.Validate(); err == nil {
		t.Fatal("Local accepted as the zone of a calendar timing")
	}
	runAt := time.Now().Add(time.Hour)
	once := Timing{Kind: KindOnce, RunAt: &runAt, Timezone: "Local"}
	if err := once.Validate(); err == nil {
		t.Fatal("Local accepted as the zone of a once timing")
	}
}

// A final skip ends the chain like a success: a once schedule is disabled,
// interval, calendar and event schedules get their regular next run, and
// RetryAfter is ignored.
func TestPlanCompletionFinalSkip(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Minute, 5 * time.Minute}}
	finalSkip := outcome{kind: outcomeSkipped, skip: &SkippedError{RetryAfter: 10 * time.Minute, Reason: "gone", Final: true}}
	check := func(name string, u schedUpdate) {
		t.Helper()
		if u.lastStatus == nil || *u.lastStatus != "skipped" || u.lastError == nil || *u.lastError != "gone" {
			t.Fatalf("%s: status/reason = %v %v", name, u.lastStatus, u.lastError)
		}
		if u.retryAttempt != 0 || u.consecutiveFailures != 0 || u.notify {
			t.Fatalf("%s: retry bookkeeping = %+v", name, u)
		}
		if u.nextTrigger != nil {
			t.Fatalf("%s: next trigger = %s", name, *u.nextTrigger)
		}
	}

	once := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindOnce, RunAt: new(now.Add(-time.Minute))}}
	u := planCompletion(once, def, finalSkip, runInfo{}, now)
	check("once", u)
	if u.enabled || u.next != nil {
		t.Fatalf("once after a final skip is disabled: %+v", u)
	}
	// The run was the retry of a failed attempt: no further retry either.
	once.RetryAttempt, once.ConsecutiveFailures = 1, 2
	once.NextTrigger = new(TriggerRetry)
	u = planCompletion(once, def, finalSkip, runInfo{triggeredBy: TriggerRetry}, now)
	check("once after a retry", u)
	if u.enabled || u.next != nil {
		t.Fatalf("once retry run with a final skip is disabled: %+v", u)
	}
	// A request made during the run still wins, as after a success.
	once.RetryAttempt, once.NextTrigger = 0, nil
	once.RerunRequested = true
	u = planCompletion(once, def, finalSkip, runInfo{}, now)
	if !u.enabled || u.next == nil || !u.next.Equal(now) || u.nextTrigger == nil || *u.nextTrigger != TriggerTask {
		t.Fatalf("once with a rerun requested stays enabled: %+v", u)
	}

	iv := intervalSchedule(3600)
	iv.ConsecutiveFailures, iv.RetryAttempt = 3, 1
	u = planCompletion(iv, def, finalSkip, runInfo{}, now)
	check("interval", u)
	if !u.enabled || u.next == nil || !u.next.Equal(now.Add(time.Hour)) {
		t.Fatalf("interval after a final skip waits for its regular next run: %+v", u)
	}

	cal := scheduleRow{ID: "s", Enabled: true,
		Timing: Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:00", Timezone: "UTC"}}
	u = planCompletion(cal, def, finalSkip, runInfo{}, now)
	check("calendar", u)
	if want := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC); !u.enabled || u.next == nil || !u.next.Equal(want) {
		t.Fatalf("calendar after a final skip = %v, want %v", u.next, want)
	}

	ev := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindEvent, EventKey: "e"}}
	if u = planCompletion(ev, def, finalSkip, runInfo{}, now); u.next != nil || !u.enabled {
		t.Fatalf("idle event schedule after a final skip = %+v", u)
	}
}

// A skip that is not final keeps its short delay; no skip ever starts a
// retry of the Retry policy.
func TestPlanCompletionSkipNeverRetries(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Minute}}
	once := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindOnce, RunAt: new(now.Add(-time.Minute))}}
	skip := outcome{kind: outcomeSkipped, skip: &SkippedError{RetryAfter: 10 * time.Minute, Reason: "busy"}}
	u := planCompletion(once, def, skip, runInfo{}, now)
	if !u.enabled || u.next == nil || !u.next.Equal(now.Add(10*time.Minute)) || u.nextTrigger != nil || u.retryAttempt != 0 {
		t.Fatalf("once after a skip that is not final = %+v", u)
	}
	for _, final := range []bool{false, true} {
		for _, s := range []scheduleRow{intervalSchedule(600), once} {
			u := planCompletion(s, def, outcome{kind: outcomeSkipped, skip: &SkippedError{Reason: "x", Final: final}}, runInfo{}, now)
			if u.retryAttempt != 0 || (u.nextTrigger != nil && *u.nextTrigger == TriggerRetry) {
				t.Fatalf("%s final=%v: skip started a retry: %+v", s.Timing.Kind, final, u)
			}
		}
	}
}

func TestSkippedErrorText(t *testing.T) {
	if got := (&SkippedError{Reason: "gone", Final: true}).Error(); got != "skipped: gone (final)" {
		t.Fatalf("final = %q", got)
	}
	if got := (&SkippedError{Reason: "busy", RetryAfter: time.Minute}).Error(); got != "skipped: busy (retry after 1m0s)" {
		t.Fatalf("not final = %q", got)
	}
}

func TestPermanentFailureIsNotRetried(t *testing.T) {
	if !classify(fmt.Errorf("task: %w", dbaccount.ErrMissing), false, t.Context()).permanent {
		t.Error("identity refusal scheduled for retry")
	}
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	bg := context.Background()
	if PermanentError(nil) != nil {
		t.Fatal("PermanentError(nil) is not nil")
	}
	inner := errors.New("feature not offered")
	runErr := fmt.Errorf("change: %w", PermanentError(inner))
	o := classify(runErr, false, bg)
	if o.kind != outcomeFailed || !o.permanent || o.code != "" || o.text != "change: feature not offered" ||
		o.runStatus() != "failed" || o.errorText() != "change: feature not offered" {
		t.Fatalf("classify = %+v", o)
	}
	if !errors.Is(runErr, inner) || !IsPermanent(runErr) || IsPermanent(inner) {
		t.Fatal("PermanentError hides the wrapped error or its mark")
	}
	if o := classify(inner, false, bg); o.permanent {
		t.Fatal("an ordinary error counts as permanent")
	}
	// An engine cause on the context wins.
	ctx, cancel := context.WithCancelCause(bg)
	cancel(ErrCauseCancelled)
	if o := classify(PermanentError(inner), false, ctx); o.code != CodeCancelled || o.permanent {
		t.Fatalf("cancelled permanent = %+v", o)
	}

	def := &Definition{Key: "t", Retry: []time.Duration{5 * time.Minute, 30 * time.Minute}}
	once := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindOnce, RunAt: new(now.Add(-time.Minute))}}
	u := planCompletion(once, def, o, runInfo{}, now)
	if u.enabled || u.next != nil || u.retryAttempt != 0 || !u.notify || u.consecutiveFailures != 1 {
		t.Fatalf("once after a permanent failure = %+v", u)
	}
	if u.lastStatus == nil || *u.lastStatus != "failed" || u.lastError == nil || *u.lastError != "change: feature not offered" {
		t.Fatalf("status = %v, error = %v", u.lastStatus, u.lastError)
	}
	// The same failure without the mark is retried.
	u = planCompletion(once, def, classify(inner, false, bg), runInfo{}, now)
	if !u.enabled || u.retryAttempt != 1 || u.nextTrigger == nil || *u.nextTrigger != TriggerRetry || u.notify {
		t.Fatalf("once after an ordinary failure = %+v", u)
	}
	// A permanent failure in a retry run ends the chain.
	retry := once
	retry.RetryAttempt = 1
	u = planCompletion(retry, def, o, runInfo{}, now)
	if u.enabled || u.retryAttempt != 0 || !u.notify {
		t.Fatalf("retry run after a permanent failure = %+v", u)
	}
}

// A failure the task has notified itself sends no generic notification when
// it ends the run; retry and status are unchanged. An engine cause wins.
func TestNotifiedFailureSendsNoGenericNotification(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	bg := context.Background()
	if NotifiedError(nil) != nil {
		t.Fatal("NotifiedError(nil) is not nil")
	}
	inner := errors.New("refused")
	def := &Definition{Key: "t", Retry: []time.Duration{5 * time.Minute}}
	once := scheduleRow{ID: "s", Enabled: true, Timing: Timing{Kind: KindOnce, RunAt: new(now.Add(-time.Minute))}}
	for _, runErr := range []error{NotifiedError(PermanentError(inner)), PermanentError(NotifiedError(inner))} {
		o := classify(fmt.Errorf("run: %w", runErr), false, bg)
		if !o.notified || !o.permanent || o.text != "run: refused" || !errors.Is(runErr, inner) {
			t.Fatalf("classify = %+v", o)
		}
		u := planCompletion(once, def, o, runInfo{}, now)
		if u.notify || u.enabled || u.consecutiveFailures != 1 || u.lastError == nil || *u.lastError != "run: refused" {
			t.Fatalf("completion = %+v", u)
		}
	}
	// Without PermanentError it is retried as usual and stays silent at the end.
	o := classify(NotifiedError(inner), false, bg)
	if u := planCompletion(once, def, o, runInfo{}, now); u.retryAttempt != 1 || u.notify {
		t.Fatalf("retryable notified failure = %+v", u)
	}
	last := once
	last.RetryAttempt = 1
	if u := planCompletion(last, def, o, runInfo{}, now); u.notify || u.retryAttempt != 0 {
		t.Fatalf("last attempt of a notified failure = %+v", u)
	}
	// Without the mark the final failure notifies.
	if u := planCompletion(last, def, classify(inner, false, bg), runInfo{}, now); !u.notify {
		t.Fatalf("plain failure = %+v", u)
	}
	ctx, cancel := context.WithCancelCause(bg)
	cancel(ErrCauseOwnershipLost)
	if o := classify(NotifiedError(inner), false, ctx); o.notified || o.code != CodeInterrupted {
		t.Fatalf("engine cause = %+v", o)
	}
}

// eventMergeCase is one merge of an older and a newer event payload; want is
// compared as JSON value (key order and number spelling do not matter).
type eventMergeCase struct {
	name, older, newer, want string
}

// eventMergeCases are shared by the Go merge and the SQL merge of the
// emitter, so both apply the same rule.
var eventMergeCases = []eventMergeCase{
	{"bboxes of both kept", `{"bboxes":[[1,2,3,4]]}`, `{"bboxes":[[5,6,7,8]]}`, `{"bboxes":[[1,2,3,4],[5,6,7,8]]}`},
	{"duplicates removed, older first", `{"bboxes":[[1,2,3,4],[5,6,7,8]]}`, `{"bboxes":[[5,6,7,8],[1,2,3,4],[9,9,9,9]]}`, `{"bboxes":[[1,2,3,4],[5,6,7,8],[9,9,9,9]]}`},
	{"equal numbers are duplicates", `{"bboxes":[[1.0,2,3,4]]}`, `{"bboxes":[[1,2.00,3,4]]}`, `{"bboxes":[[1,2,3,4]]}`},
	{"duplicates within one side", `{"a":[1,1]}`, `{"a":[2,2]}`, `{"a":[1,2]}`},
	{"objects compared by value", `{"a":[{"x":1,"y":2}]}`, `{"a":[{"y":2,"x":1}]}`, `{"a":[{"x":1,"y":2}]}`},
	{"keys of both sides", `{"a":[1],"b":"old"}`, `{"c":[3]}`, `{"a":[1],"b":"old","c":[3]}`},
	{"newer scalar wins", `{"a":1,"b":[1]}`, `{"a":2,"b":"x"}`, `{"a":2,"b":"x"}`},
	{"newer null wins", `{"a":[1]}`, `{"a":null}`, `{"a":null}`},
	{"array replaces scalar", `{"a":1}`, `{"a":[1]}`, `{"a":[1]}`},
	{"empty arrays", `{"a":[]}`, `{"a":[]}`, `{"a":[]}`},
	{"empty objects", `{}`, `{}`, `{}`},
	{"older not an object", `[1]`, `{"a":[1]}`, `{"a":[1]}`},
	{"older null", `null`, `{"a":[1]}`, `{"a":[1]}`},
}

// sameJSON compares JSON values: array order counts, key order and number
// spelling do not.
func sameJSON(t *testing.T, got []byte, want string) bool {
	t.Helper()
	if !json.Valid(got) || !json.Valid([]byte(want)) {
		t.Fatalf("invalid JSON %q or %q", got, want)
	}
	return canonicalJSON(got) == canonicalJSON([]byte(want))
}

func TestMergeEventsUnionsArraysPerKey(t *testing.T) {
	for _, c := range eventMergeCases {
		if got := mergeEvents([]byte(c.older), []byte(c.newer)); !sameJSON(t, got, c.want) {
			t.Errorf("%s: mergeEvents(%s, %s) = %s, want %s", c.name, c.older, c.newer, got, c.want)
		}
	}
	if got := mergeEvents(nil, nil); got != nil {
		t.Errorf("nil, nil = %s", got)
	}
	if got := mergeEvents([]byte(`{"a":[1]}`), []byte(`null`)); string(got) != `{"a":[1]}` {
		t.Errorf("newer null = %s", got)
	}
	if got := mergeEvents(nil, []byte(`{"a":[1]}`)); string(got) != `{"a":[1]}` {
		t.Errorf("older missing = %s", got)
	}
}

// A stopped or failed run hands its bboxes on together with those that
// arrived meanwhile, in the shutdown and in the retry branch.
func TestPlanCompletionUnionsEventPayloads(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Hour}, EventMinInterval: 24 * time.Hour}
	s := scheduleRow{ID: "s", Scope: ScopeUser, Enabled: true, Timing: Timing{Kind: KindEvent, EventKey: "e"},
		PendingEvent: []byte(`{"bboxes":[[5,6,7,8],[1,2,3,4]]}`)}
	run := runInfo{triggeredBy: TriggerEvent, event: []byte(`{"bboxes":[[1,2,3,4]]}`)}
	want := `{"bboxes":[[1,2,3,4],[5,6,7,8]]}`
	if u := planCompletion(s, def, outcome{kind: outcomeShutdown}, run, now); !sameJSON(t, u.pendingEvent, want) {
		t.Errorf("shutdown: pending = %s", u.pendingEvent)
	}
	u := planCompletion(s, def, outcome{kind: outcomeFailed, text: "boom"}, run, now)
	if !sameJSON(t, u.pendingEvent, want) || u.nextTrigger == nil || *u.nextTrigger != TriggerRetry {
		t.Errorf("retry: pending = %s, trigger = %v", u.pendingEvent, u.nextTrigger)
	}
}

// A skip that is due again keeps the run's event; a final skip does not.
func TestPlanCompletionSkipKeepsEventUntilFinal(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", EventMinInterval: 24 * time.Hour}
	s := scheduleRow{ID: "s", Scope: ScopeUser, Enabled: true, Timing: Timing{Kind: KindEvent, EventKey: "e"}}
	run := runInfo{triggeredBy: TriggerEvent, event: []byte(`{"bboxes":[[1,2,3,4]]}`)}
	u := planCompletion(s, def, outcome{kind: outcomeSkipped, skip: &SkippedError{RetryAfter: 5 * time.Minute, Reason: "busy"}}, run, now)
	if !sameJSON(t, u.pendingEvent, `{"bboxes":[[1,2,3,4]]}`) || u.next == nil || !u.next.Equal(now.Add(5*time.Minute)) {
		t.Errorf("retryable skip = pending %s, next %v", u.pendingEvent, u.next)
	}
	u = planCompletion(s, def, outcome{kind: outcomeSkipped, skip: &SkippedError{Reason: "no_matching_scope", Final: true}}, run, now)
	if u.pendingEvent != nil || u.next != nil {
		t.Errorf("final skip = pending %s, next %v", u.pendingEvent, u.next)
	}
}

// The follow-up of an event that arrived during the run is event-triggered.
func TestPlanCompletionEventFollowUpTrigger(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Hour}, EventMinInterval: 24 * time.Hour}
	s := scheduleRow{ID: "s", Scope: ScopeUser, Enabled: true, Timing: Timing{Kind: KindEvent, EventKey: "e"},
		LastRunAt: new(now.Add(-time.Hour)), PendingEvent: []byte(`{"bboxes":[[1,2,3,4]]}`)}
	for _, o := range []outcome{
		{kind: outcomeSuccess},
		{kind: outcomeSkipped, skip: &SkippedError{Reason: "r", Final: true}},
		{kind: outcomeFailed, text: "x", permanent: true},
	} {
		u := planCompletion(s, def, o, runInfo{}, now)
		if u.next == nil || !u.next.Equal(now.Add(23*time.Hour)) || u.nextTrigger == nil || *u.nextTrigger != TriggerEvent {
			t.Errorf("outcome %v: next %v, trigger %v", o.kind, u.next, u.nextTrigger)
		}
	}
	// A request made during the run still wins.
	s.RerunRequested, s.IgnoreWindowOnce = true, true
	if u := planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now); *u.nextTrigger != TriggerManual || !u.next.Equal(now) {
		t.Errorf("rerun = %+v", u)
	}
	// Without a pending event nothing is due.
	s.RerunRequested, s.PendingEvent = false, nil
	if u := planCompletion(s, def, outcome{kind: outcomeSuccess}, runInfo{}, now); u.next != nil || u.nextTrigger != nil {
		t.Errorf("idle = %+v", u)
	}
}

// An event schedule switched off during its run keeps no payload.
func TestPlanCompletionDisabledEventScheduleDropsPayload(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	def := &Definition{Key: "t", Retry: []time.Duration{time.Hour}}
	s := scheduleRow{ID: "s", Scope: ScopeUser, Enabled: false, Timing: Timing{Kind: KindEvent, EventKey: "e"},
		PendingEvent: []byte(`{"bboxes":[[5,6,7,8]]}`)}
	run := runInfo{triggeredBy: TriggerEvent, event: []byte(`{"bboxes":[[1,2,3,4]]}`)}
	for _, o := range []outcome{{kind: outcomeShutdown}, {kind: outcomeFailed, text: "x"}, {kind: outcomeSuccess}} {
		if u := planCompletion(s, def, o, run, now); u.pendingEvent != nil || u.next != nil {
			t.Errorf("outcome %v: pending %s, next %v", o.kind, u.pendingEvent, u.next)
		}
	}
	// Other kinds keep what they have.
	s.Timing = Timing{Kind: KindInterval, IntervalSeconds: 3600}
	if u := planCompletion(s, def, outcome{kind: outcomeSuccess}, run, now); string(u.pendingEvent) != `{"bboxes":[[5,6,7,8]]}` {
		t.Errorf("interval: pending %s", u.pendingEvent)
	}
}

func TestUserRunNotice(t *testing.T) {
	ev := []byte(`{"bboxes":[[1,2,3,4]]}`)
	cases := []struct {
		name         string
		o            outcome
		run          runInfo
		finalFailure bool
		send, failed bool
	}{
		{"scheduled success", outcome{kind: outcomeSuccess}, runInfo{triggeredBy: TriggerSchedule}, false, true, false},
		{"manual success", outcome{kind: outcomeSuccess}, runInfo{triggeredBy: TriggerManual}, false, true, false},
		{"event success", outcome{kind: outcomeSuccess}, runInfo{triggeredBy: TriggerEvent, event: ev}, false, false, false},
		{"event retry success", outcome{kind: outcomeSuccess}, runInfo{triggeredBy: TriggerRetry, event: ev}, false, false, false},
		{"event restart success", outcome{kind: outcomeSuccess}, runInfo{triggeredBy: TriggerStart, event: ev}, false, false, false},
		{"run-now with pending event", outcome{kind: outcomeSuccess}, runInfo{triggeredBy: TriggerManual, event: ev}, false, true, false},
		{"skip", outcome{kind: outcomeSkipped, skip: &SkippedError{Final: true}}, runInfo{}, false, false, false},
		{"final failure", outcome{kind: outcomeFailed, text: "x"}, runInfo{}, true, true, true},
		{"event final failure", outcome{kind: outcomeFailed, text: "x"}, runInfo{triggeredBy: TriggerEvent, event: ev}, true, true, true},
		{"failure with retry left", outcome{kind: outcomeFailed, text: "x"}, runInfo{}, false, false, true},
		{"shutdown", outcome{kind: outcomeShutdown}, runInfo{}, false, false, false},
		{"nothing to do", outcome{kind: outcomeSuccess, traceless: true}, runInfo{triggeredBy: TriggerManual}, false, false, false},
	}
	for _, c := range cases {
		if send, failed := userRunNotice(&Definition{}, c.o, c.run, c.finalFailure); send != c.send || (send && failed != c.failed) {
			t.Errorf("%s: send=%v failed=%v, want %v %v", c.name, send, failed, c.send, c.failed)
		}
		if send, _ := userRunNotice(&Definition{OwnNotices: true}, c.o, c.run, c.finalFailure); send {
			t.Errorf("%s: sent for a task that tells its owner itself", c.name)
		}
	}
}

func TestNormalizeEventPayload(t *testing.T) {
	for _, in := range []string{"", "null", "  "} {
		if got, err := normalizeEventPayload(json.RawMessage(in)); err != nil || string(got) != `{}` {
			t.Errorf("%q = %s, %v", in, got, err)
		}
	}
	if got, err := normalizeEventPayload(json.RawMessage(` {"bboxes": [[1, 2, 3, 4]]} `)); err != nil || string(got) != `{"bboxes":[[1,2,3,4]]}` {
		t.Errorf("object = %s, %v", got, err)
	}
	for _, in := range []string{`[1]`, `"x"`, `1`, `{`} {
		if _, err := normalizeEventPayload(json.RawMessage(in)); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestDisabledRunNowCompletion(t *testing.T) {
	s := intervalSchedule(600)
	s.Enabled = false
	def := &Definition{Retry: []time.Duration{time.Minute}}
	for _, out := range []outcome{
		{kind: outcomeSuccess}, {kind: outcomeFailed, text: "failed"}, {kind: outcomeSkipped, skip: &SkippedError{RetryAfter: time.Minute}},
		{kind: outcomeFailed, code: CodeCancelled}, {kind: outcomeShutdown},
	} {
		u := planCompletion(s, def, out, runInfo{triggeredBy: TriggerManual}, time.Now())
		if u.enabled || u.next != nil || u.nextTrigger != nil || u.retryAttempt != 0 || u.ignoreWindowOnce || u.rerunRequested {
			t.Errorf("outcome %+v left a pending run: %+v", out, u)
		}
	}
}
