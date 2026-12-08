package tasks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestService_ScheduleLifecycle(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("svc", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.ParamFields = []ParamField{{Key: "mode", Kind: ParamKindEnum, Options: []string{"a", "b"}, Default: "a"}}
	})
	a := env.engine("a")
	ctx := context.Background()
	if _, err := a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: env.key("nope"), Timing: Timing{Kind: KindInterval, IntervalSeconds: 600}}); err == nil {
		t.Fatal("unknown task accepted")
	} else if te, _ := AsError(err); te.HTTPStatus() != 404 {
		t.Fatalf("unknown task = %v", err)
	}
	if _, err := a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindInterval, IntervalSeconds: 5}}); err == nil {
		t.Fatal("invalid timing accepted")
	}
	s, err := a.CreateSchedule(ctx, CreateScheduleInput{TaskKey: def.Key, Timing: Timing{Kind: KindCalendar, Frequency: FreqWeekly, Every: 2, Weekday: 3, Time: "04:15"}})
	if err != nil {
		t.Fatal(err)
	}
	if s.Timing.Anchor == "" || s.Timing.Timezone != "UTC" || s.NextRunAt == nil || s.Builtin {
		t.Fatalf("created = %+v", s)
	}
	f, tr := false, true
	s, err = a.PatchSchedule(ctx, s.ID, PatchScheduleInput{Enabled: &f})
	if err != nil || s.Enabled || s.NextRunAt != nil {
		t.Fatalf("disable = %+v %v", s, err)
	}
	if te, ok := AsError(func() error { _, err := a.AdminRunNow(ctx, s.ID, ""); return err }()); !ok || te.Code != ErrCodeDisabled {
		t.Fatalf("run-now disabled = %v", te)
	}
	s, err = a.PatchSchedule(ctx, s.ID, PatchScheduleInput{Enabled: &tr})
	if err != nil || !s.Enabled || s.NextRunAt == nil || s.NextRunAt.Before(time.Now()) {
		t.Fatalf("enable = %+v %v", s, err)
	}
	past := time.Now().Add(-time.Hour)
	if _, err := a.PatchSchedule(ctx, s.ID, PatchScheduleInput{Timing: &Timing{Kind: KindOnce, RunAt: &past}}); err == nil {
		t.Fatal("once in the past accepted")
	}
	runs, err := a.PreviewTiming(Timing{Kind: KindInterval, IntervalSeconds: 600})
	if err != nil || len(runs) != 3 {
		t.Fatalf("preview = %v %v", runs, err)
	}
	list, err := a.ListSchedules(ctx, ScopeSystem)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range list {
		found = found || x.ID == s.ID
	}
	if !found {
		t.Fatal("created schedule not listed")
	}
	if err := a.DeleteSchedule(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetSchedule(ctx, s.ID); err == nil {
		t.Fatal("deleted schedule still there")
	}
}

func TestService_ListRunsKeysetAndHidden(t *testing.T) {
	env := newEngineTestEnv(t)
	vis := env.register("vis", func(context.Context, RunContext) error { return nil })
	hid := env.register("hid", func(context.Context, RunContext) error { return errors.New("x") }, func(d *Definition) { d.Hidden = true })
	hidOK := env.register("hidok", func(context.Context, RunContext) error { return nil }, func(d *Definition) { d.Hidden = true })
	ctx := context.Background()
	a := env.engine("a")
	for _, k := range []string{vis.Key, hid.Key, hidOK.Key} {
		env.insertSchedule(k, Timing{Kind: KindInterval, IntervalSeconds: 7200}, dueNow())
	}
	a.claimPass(ctx)
	waitFor(t, "three runs", func() bool {
		var n int
		_ = env.pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE task_key LIKE $1 AND status <> 'running'`, env.prefix+"%").Scan(&n)
		return n == 3
	})
	all, err := a.ListRuns(ctx, RunFilter{IncludeHidden: true, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	mine := func(rs []Run) []Run {
		var out []Run
		for _, r := range rs {
			if strings.HasPrefix(r.TaskKey, env.prefix) {
				out = append(out, r)
			}
		}
		return out
	}
	if n := len(mine(all)); n != 3 {
		t.Fatalf("include_hidden runs = %d", n)
	}
	vis2, _ := a.ListRuns(ctx, RunFilter{Limit: 200})
	for _, r := range mine(vis2) {
		if r.TaskKey == hidOK.Key {
			t.Fatal("successful hidden run listed")
		}
	}
	if n := len(mine(vis2)); n != 2 {
		t.Fatalf("visible runs = %d (failed hidden runs stay visible)", n)
	}
	page1, _ := a.ListRuns(ctx, RunFilter{IncludeHidden: true, TaskKey: vis.Key, Limit: 1})
	if len(page1) != 1 {
		t.Fatal("page 1")
	}
	page2, _ := a.ListRuns(ctx, RunFilter{IncludeHidden: true, TaskKey: vis.Key, Limit: 1, Before: RunCursor(page1[0])})
	if len(page2) != 0 {
		t.Fatalf("page 2 = %+v", page2)
	}
	workers, err := a.ListWorkers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ok := false
	for _, w := range workers {
		ok = ok || (w.WorkerID == a.WorkerID() && w.Alive && w.RunsTasks)
	}
	if !ok {
		t.Fatal("own worker not listed as alive")
	}
}

func TestService_BuiltinRefusals(t *testing.T) {
	env := newEngineTestEnv(t)
	req := env.register("req", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("req"), Required: true,
			Timing: Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "03:30"}}
		d.ParamFields = []ParamField{{Key: "full", Kind: ParamKindBool, Default: false}}
	})
	locked := env.register("locked", func(context.Context, RunContext) error { return nil }, func(d *Definition) {
		d.Builtin = &BuiltinSchedule{Key: env.key("locked"), TimingFromConfig: true,
			Timing: Timing{Kind: KindInterval, IntervalSeconds: 7200}}
	})
	a := env.engine("a")
	ctx := context.Background()
	if err := a.seedBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	idOf := func(key string) string {
		var id string
		if err := env.pool.QueryRow(ctx, `SELECT id::text FROM task_schedules WHERE builtin_key = $1`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	reqID, lockedID := idOf(req.Builtin.Key), idOf(locked.Builtin.Key)
	code := func(err error) string {
		if te, ok := AsError(err); ok {
			return te.Code
		}
		return ""
	}
	f := false
	if _, err := a.PatchSchedule(ctx, reqID, PatchScheduleInput{Enabled: &f}); code(err) != ErrCodeRequired {
		t.Fatalf("disable required = %v", err)
	}
	label := "x"
	if _, err := a.PatchSchedule(ctx, reqID, PatchScheduleInput{Label: &label}); code(err) != ErrCodeBuiltin {
		t.Fatalf("label on built-in = %v", err)
	}
	if _, err := a.PatchSchedule(ctx, reqID, PatchScheduleInput{Params: []byte(`{"other":1}`)}); code(err) != ErrCodeBuiltin {
		t.Fatalf("undeclared param = %v", err)
	}
	s, err := a.PatchSchedule(ctx, reqID, PatchScheduleInput{Params: []byte(`{"full":true}`),
		Timing: &Timing{Kind: KindCalendar, Frequency: FreqDaily, Time: "05:00", Timezone: "Europe/Berlin"}})
	if err != nil || string(s.Params) != `{"full": true}` && string(s.Params) != `{"full":true}` || s.Timing.Time != "05:00" {
		t.Fatalf("allowed built-in patch = %+v %v", s, err)
	}
	if !s.Required || s.TimingLocked || !s.Builtin {
		t.Fatalf("flags = %+v", s)
	}
	if _, err := a.PatchSchedule(ctx, lockedID, PatchScheduleInput{Timing: &Timing{Kind: KindInterval, IntervalSeconds: 3600}}); code(err) != ErrCodeTimingLocked {
		t.Fatalf("locked timing = %v", err)
	}
	if err := a.DeleteSchedule(ctx, lockedID); code(err) != ErrCodeBuiltin {
		t.Fatalf("delete built-in = %v", err)
	}
	if _, err := a.GetSchedule(ctx, lockedID); err != nil {
		t.Fatal(err)
	}
}

func TestService_SettingsRoundTrip(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a")
	got := a.GetSettings()
	if got.Timezone != "UTC" || got.MinFreeDiskGB != 10 || !got.DatabaseOnDataVolume || got.GeodataMaxRuntimeHours != 24 || got.MaintenanceWindow.Enabled {
		t.Fatalf("defaults = %+v", got)
	}
	if _, err := a.PutSettings(context.Background(), SettingsPatch{}, ""); err == nil {
		t.Fatal("a read-only settings source must be refused")
	}
}
