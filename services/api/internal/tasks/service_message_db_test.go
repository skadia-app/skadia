package tasks

import (
	"context"
	"errors"
	"testing"
)

// runMessageOf returns the message of the only run of the schedule, as
// ListRuns and GetSchedule report it, once the run ended.
func (env *engineTestEnv) runMessageOf(e *testEngine, def *Definition, scheduleID string) (Run, Schedule) {
	env.t.Helper()
	ctx := context.Background()
	waitFor(env.t, "run ended", func() bool {
		r := env.runs(scheduleID)
		return len(r) == 1 && r[0].status != "running"
	})
	runs, err := e.ListRuns(ctx, RunFilter{TaskKey: def.Key, IncludeHidden: true})
	if err != nil || len(runs) != 1 {
		env.t.Fatalf("runs = %+v %v", runs, err)
	}
	sched, err := e.GetSchedule(ctx, scheduleID)
	if err != nil {
		env.t.Fatal(err)
	}
	return runs[0], sched
}

func TestService_EngineCodeBeatsAnEarlierRunMessage(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("info_then_cancel", func(ctx context.Context, rc RunContext) error {
		rc.Reporter.SetMessage("tasks.messages.sample", map[string]any{"n": 3})
		<-ctx.Done()
		return ctx.Err()
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	ctx := context.Background()
	a.claimPass(ctx)
	waitFor(t, "message set", func() bool {
		r := env.runs(id)
		return len(r) == 1 && r[0].meta["message_code"] == "tasks.messages.sample"
	})
	if err := a.CancelRun(ctx, env.runs(id)[0].id); err != nil {
		t.Fatal(err)
	}
	run, sched := env.runMessageOf(a, def, id)
	if run.Status != "failed" || run.MessageCode == nil || *run.MessageCode != CodeCancelled || string(run.Params) != "{}" {
		t.Fatalf("run = %s %v %s", run.Status, run.MessageCode, run.Params)
	}
	if sched.LastMessageCode == nil || *sched.LastMessageCode != CodeCancelled || string(sched.LastParams) != "{}" {
		t.Fatalf("schedule message = %v %s", sched.LastMessageCode, sched.LastParams)
	}
}

func TestService_FailureMessageReplacesAnEarlierRunMessage(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("info_then_failure", func(_ context.Context, rc RunContext) error {
		rc.Reporter.SetMessage("tasks.messages.sample", map[string]any{"n": 3})
		rc.Reporter.SetMessage("tasks.messages.sample_failed", map[string]any{"failed": 1})
		return errors.New("raw failure detail")
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.claimPass(context.Background())
	run, sched := env.runMessageOf(a, def, id)
	if run.Status != "failed" || run.MessageCode == nil || *run.MessageCode != "tasks.messages.sample_failed" ||
		string(run.Params) != `{"failed": 1}` || run.Error == nil || *run.Error != "raw failure detail" {
		t.Fatalf("run = %s %v %s %v", run.Status, run.MessageCode, run.Params, run.Error)
	}
	if sched.LastMessageCode == nil || *sched.LastMessageCode != "tasks.messages.sample_failed" || string(sched.LastParams) != `{"failed": 1}` {
		t.Fatalf("schedule message = %v %s", sched.LastMessageCode, sched.LastParams)
	}
}

func TestService_EmptyMessageRemovesTheRunMessage(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("info_then_cleared", func(_ context.Context, rc RunContext) error {
		rc.Reporter.SetMessage("tasks.messages.sample", map[string]any{"n": 3})
		rc.Reporter.SetMessage("", nil)
		return errors.New("raw failure detail")
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.claimPass(context.Background())
	run, sched := env.runMessageOf(a, def, id)
	if run.Status != "failed" || run.MessageCode != nil || string(run.Params) != "{}" ||
		run.Error == nil || *run.Error != "raw failure detail" {
		t.Fatalf("run = %s %v %s %v", run.Status, run.MessageCode, run.Params, run.Error)
	}
	if sched.LastMessageCode != nil || string(sched.LastParams) != "{}" {
		t.Fatalf("schedule message = %v %s", sched.LastMessageCode, sched.LastParams)
	}
	if meta := env.runs(id)[0].meta; meta["message_code"] != nil || meta["params"] != nil {
		t.Fatalf("metadata keeps the message: %v", meta)
	}
}
