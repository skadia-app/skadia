package tasks

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"
)

// A task that offers only once schedules refuses other kinds in create and
// patch with 422 schedule_kind_not_offered, and lists its kinds.
func TestService_ScheduleKindsOffered(t *testing.T) {
	env := newEngineTestEnv(t)
	once := env.register("onceonly", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.ScheduleKinds = []string{KindOnce}
	})
	free := env.register("anykind", func(context.Context, RunContext) error { return nil })
	a := env.engine("a")
	ctx := context.Background()

	refused := func(what string, err error) {
		t.Helper()
		te, ok := AsError(err)
		if !ok || te.Code != ErrCodeKindNotOffered || te.HTTPStatus() != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: once.Key, Timing: Timing{Kind: KindInterval, IntervalSeconds: 3600}})
	refused("interval", err)
	_, err = a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: once.Key,
		Timing: Timing{Kind: KindCalendar, Frequency: FreqDaily, Every: 1, Time: "03:00"}})
	refused("calendar", err)

	at := time.Now().Add(48 * time.Hour)
	s, err := a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: once.Key, Timing: Timing{Kind: KindOnce, RunAt: &at}})
	if err != nil {
		t.Fatalf("once: %v", err)
	}
	_, err = a.PatchSchedule(ctx, s.ID, PatchScheduleInput{Timing: &Timing{Kind: KindInterval, IntervalSeconds: 3600}})
	refused("patch to interval", err)
	later := at.Add(time.Hour)
	if _, err := a.PatchSchedule(ctx, s.ID, PatchScheduleInput{Timing: &Timing{Kind: KindOnce, RunAt: &later}}); err != nil {
		t.Errorf("patch once: %v", err)
	}
	if got := env.schedule(s.ID); got.Timing.Kind != KindOnce {
		t.Errorf("stored kind = %s", got.Timing.Kind)
	}

	if _, err := a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: free.Key, Timing: Timing{Kind: KindInterval, IntervalSeconds: 3600}}); err != nil {
		t.Errorf("unrestricted task: %v", err)
	}
	for _, ti := range a.ListTasks() {
		switch ti.Key {
		case once.Key:
			if !slices.Equal(ti.ScheduleKinds, []string{KindOnce}) {
				t.Errorf("kinds of %s = %v", ti.Key, ti.ScheduleKinds)
			}
		case free.Key:
			if !slices.Equal(ti.ScheduleKinds, []string{KindOnce, KindInterval, KindCalendar}) {
				t.Errorf("kinds of %s = %v", ti.Key, ti.ScheduleKinds)
			}
		}
	}
}

func TestCatalog_ScheduleKindsValidated(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("event kind accepted")
		}
	}()
	NewCatalog().Register(Definition{Key: "k", Run: func(context.Context, RunContext) error { return nil },
		MaxRuntime: time.Minute, ScheduleKinds: []string{KindEvent}})
}
