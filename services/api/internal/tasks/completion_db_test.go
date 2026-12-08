package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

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
