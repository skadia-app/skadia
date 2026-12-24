package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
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
	store := settings.NewSettingsStore(&database.DB{Pool: env.pool}, nil, "local")
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key LIKE 'tasks.%'`)
	})
	a := env.engine("a", func(c *Config) { c.Settings = store })
	ctx := context.Background()
	got := a.GetSettings()
	if got.Timezone != "UTC" || got.MinFreeDiskGB != 10 || !got.DatabaseOnDataVolume || got.GeodataMaxRuntimeHours != 24 || got.MaintenanceWindow.Enabled {
		t.Fatalf("defaults = %+v", got)
	}
	body, _ := json.Marshal(got)
	want := `{"tasks.timezone":"UTC","tasks.maintenance_window":{"enabled":false,"start":"00:00","end":"06:00"},"tasks.min_free_disk_gb":10,"tasks.database_on_data_volume":true,"tasks.geodata_max_runtime_hours":24}`
	if string(body) != want {
		t.Fatalf("GET body = %s", body)
	}
	var in SettingsInput
	if err := json.Unmarshal([]byte(`{"tasks.timezone":"Europe/Berlin","tasks.maintenance_window":{"enabled":true,"start":"22:00","end":"05:00"},"tasks.min_free_disk_gb":20,"tasks.database_on_data_volume":false,"tasks.geodata_max_runtime_hours":0}`), &in); err != nil {
		t.Fatal(err)
	}
	got, err := a.PutSettings(ctx, in, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Timezone != "Europe/Berlin" || !got.MaintenanceWindow.Enabled || got.MinFreeDiskGB != 20 || got.DatabaseOnDataVolume || got.GeodataMaxRuntimeHours != 0 {
		t.Fatalf("after PUT = %+v", got)
	}
	bad := in
	bad.MaintenanceWindow = &settings.MaintenanceWindow{Enabled: true, Start: "02:00", End: "02:00"}
	if _, err := a.PutSettings(ctx, bad, ""); err == nil {
		t.Fatal("window start = end accepted")
	} else if te, ok := AsError(err); !ok || te.HTTPStatus() != 400 {
		t.Fatalf("invalid window = %v", err)
	}
	partial := in
	partial.Timezone = nil
	if te, ok := AsError(func() error { _, err := a.PutSettings(ctx, partial, ""); return err }()); !ok || te.HTTPStatus() != 400 {
		t.Fatalf("partial body = %v", te)
	}
}

func TestService_RunMessageCodeFallsBackToEngineCode(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("mc", func(ctx context.Context, _ RunContext) error { <-ctx.Done(); return ctx.Err() })
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	ctx := context.Background()
	a.claimPass(ctx)
	waitFor(t, "run", func() bool { return len(env.runs(id)) == 1 })
	if err := a.CancelRun(ctx, env.runs(id)[0].id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "cancelled", func() bool { return env.runs(id)[0].status == "failed" })
	runs, err := a.ListRuns(ctx, RunFilter{TaskKey: def.Key, IncludeHidden: true})
	if err != nil || len(runs) != 1 || runs[0].MessageCode == nil || *runs[0].MessageCode != CodeCancelled {
		t.Fatalf("runs = %+v %v", runs, err)
	}
}

func TestService_ContractFields(t *testing.T) {
	env := newEngineTestEnv(t)
	ctx := context.Background()
	skip := env.register("skips", func(context.Context, RunContext) error {
		return &SkippedError{RetryAfter: time.Hour, Reason: "nothing to do"}
	})
	msg := env.register("msg", func(_ context.Context, rc RunContext) error {
		rc.Reporter.SetMessage("tasks.messages.sample", map[string]any{"n": 3})
		return nil
	})
	off := env.register("off", func(context.Context, RunContext) error { return nil },
		func(d *Definition) { d.Enabled = func() (bool, string) { return false, "SOME_SETTING=off" } })
	coded := env.register("coded", func(context.Context, RunContext) error { return nil },
		func(d *Definition) {
			d.Enabled = func() (bool, string) { return false, "OTHER_SETTING=0" }
			d.DisabledCode = "other_setting_off"
		})
	sID := env.insertSchedule(skip.Key, Timing{}, dueNow())
	mID := env.insertSchedule(msg.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.claimPass(ctx)
	waitFor(t, "runs done", func() bool {
		s, m := env.runs(sID), env.runs(mID)
		return len(s) == 1 && s[0].status == "completed" && len(m) == 1 && m[0].status == "completed"
	})

	runs, err := a.ListRuns(ctx, RunFilter{TaskKey: skip.Key, IncludeHidden: true})
	if err != nil || len(runs) != 1 || !runs[0].Skipped || runs[0].SkipReason == nil || *runs[0].SkipReason != "nothing to do" {
		t.Fatalf("skipped run = %+v %v", runs, err)
	}
	sched, err := a.GetSchedule(ctx, mID)
	if err != nil || sched.LastMessageCode == nil || *sched.LastMessageCode != "tasks.messages.sample" || string(sched.LastParams) != `{"n": 3}` {
		t.Fatalf("schedule message = %v %s %v", sched.LastMessageCode, sched.LastParams, err)
	}
	list, err := a.ListSchedules(ctx, ScopeSystem)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == sID && (s.LastMessageCode != nil || string(s.LastParams) != "{}") {
			t.Fatalf("schedule without a message = %v %s", s.LastMessageCode, s.LastParams)
		}
	}

	// A cancellation requested for a run on another worker shows until that
	// worker stops it.
	peer := env.engine("peer")
	runID := env.insertEngineRun(peer.WorkerID(), msg.Key, mID)
	if err := a.CancelRun(ctx, runID); err != nil {
		t.Fatal(err)
	}
	runs, _ = a.ListRuns(ctx, RunFilter{TaskKey: msg.Key, Status: "running", IncludeHidden: true})
	if len(runs) != 1 || !runs[0].CancelRequested {
		t.Fatalf("running run = %+v", runs)
	}

	for _, ti := range a.ListTasks() {
		if ti.Key == off.Key && (ti.Enabled || ti.DisabledReasonCode != DisabledByServerConfig || ti.DisabledReason != "SOME_SETTING=off") {
			t.Fatalf("disabled task = %+v", ti)
		}
		if ti.Key == coded.Key && (ti.Enabled || ti.DisabledReasonCode != "other_setting_off" || ti.DisabledReason != "OTHER_SETTING=0") {
			t.Fatalf("disabled task with its own code = %+v", ti)
		}
		if ti.Key == msg.Key && ti.DisabledReasonCode != "" {
			t.Fatalf("enabled task = %+v", ti)
		}
	}
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, runID)
}

// A retired built-in schedule whose task this server no longer registers
// (a job type removed in a later version) stays listed and readable, is
// never claimed, and every change or run request is refused as retired.
func TestService_RetiredScheduleOfUnregisteredTask(t *testing.T) {
	env := newEngineTestEnv(t)
	env.register("kept", func(context.Context, RunContext) error { return nil })
	gone := env.key("gone")
	id := env.insertSchedule(gone, Timing{}, dueNow(), gone)
	if _, err := env.pool.Exec(context.Background(), `UPDATE task_schedules SET retired = true WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	a := env.engine("a")
	ctx := context.Background()

	a.claimPass(ctx)
	if runs := env.runs(id); len(runs) != 0 {
		t.Fatalf("retired schedule of an unregistered task was claimed: %+v", runs)
	}

	list, err := a.ListSchedules(ctx, ScopeSystem)
	if err != nil {
		t.Fatal(err)
	}
	var listed *Schedule
	for i := range list {
		if list[i].ID == id {
			listed = &list[i]
		}
	}
	if listed == nil || !listed.Retired || !listed.Builtin || listed.TimingLocked || listed.Required || listed.TaskKey != gone {
		t.Fatalf("listed = %+v", listed)
	}
	if s, err := a.GetSchedule(ctx, id); err != nil || !s.Retired {
		t.Fatalf("get = %+v %v", s, err)
	}

	code := func(err error) string {
		if te, ok := AsError(err); ok {
			return te.Code
		}
		return ""
	}
	f := false
	if _, err := a.PatchSchedule(ctx, id, PatchScheduleInput{Enabled: &f}); code(err) != ErrCodeRetired {
		t.Fatalf("patch = %v, want %s", err, ErrCodeRetired)
	}
	if _, err := a.AdminRunNow(ctx, id, ""); code(err) != ErrCodeRetired {
		t.Fatalf("run now = %v, want %s", err, ErrCodeRetired)
	}
	if _, err := a.RequestRun(ctx, gone, Manual); code(err) != ErrCodeRetired {
		t.Fatalf("manual request = %v, want %s", err, ErrCodeRetired)
	}
	if _, err := a.RequestRun(ctx, gone, Automatic); err != nil {
		t.Fatalf("automatic request = %v, want ignored", err)
	}
	if s := env.schedule(id); s.RunningJobID != nil || s.RerunRequested {
		t.Fatalf("schedule after requests = %+v", s)
	}
}

// The admin run list filters by scope and by user and names the owner of
// user runs.
func TestService_ListRunsScopeAndOwner(t *testing.T) {
	env := newEngineTestEnv(t)
	sys := env.register("scopesys", func(context.Context, RunContext) error { return nil })
	usr := env.registerUserTask("scopeusr", func(context.Context, RunContext) error { return nil })
	a := env.engine("a")
	ctx := context.Background()
	u := env.addUser("UTC")
	if _, err := env.pool.Exec(ctx, `UPDATE users SET display_name = 'Synthetic Owner' WHERE id = $1::uuid`, u); err != nil {
		t.Fatal(err)
	}
	sysRun := env.insertEngineRun(a.WorkerID(), sys.Key, env.insertSchedule(sys.Key, Timing{}, nil))
	usrRun := env.insertEngineRun(a.WorkerID(), usr.Key, env.insertSchedule(usr.Key, Timing{}, nil))
	if _, err := env.pool.Exec(ctx, `UPDATE background_jobs SET user_id = $2 WHERE id = $1::uuid`, usrRun, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'failed' WHERE id = ANY($1::uuid[])`,
			[]string{sysRun, usrRun})
	})
	ids := func(f RunFilter) map[string]*Owner {
		t.Helper()
		f.IncludeHidden, f.Limit = true, 200
		runs, err := a.ListRuns(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*Owner{}
		for _, r := range runs {
			if r.ID == sysRun || r.ID == usrRun {
				out[r.ID] = r.Owner
			}
		}
		return out
	}
	all := ids(RunFilter{})
	if len(all) != 2 || all[sysRun] != nil {
		t.Fatalf("all runs = %v", all)
	}
	if o := all[usrRun]; o == nil || o.ID != u || o.Username != env.prefix+"_"+u[:8] || o.DisplayName == nil || *o.DisplayName != "Synthetic Owner" {
		t.Fatalf("owner = %+v", o)
	}
	if got := ids(RunFilter{Scope: ScopeSystem}); len(got) != 1 || !mapHas(got, sysRun) {
		t.Fatalf("system scope = %v", got)
	}
	if got := ids(RunFilter{Scope: ScopeUser}); len(got) != 1 || !mapHas(got, usrRun) {
		t.Fatalf("user scope = %v", got)
	}
	if got := ids(RunFilter{UserID: u}); len(got) != 1 || !mapHas(got, usrRun) {
		t.Fatalf("user filter = %v", got)
	}
	if _, err := a.ListRuns(ctx, RunFilter{Scope: "nobody"}); errCode(err) != ErrCodeInvalidRequest {
		t.Fatalf("invalid scope = %v", err)
	}
}

func mapHas(m map[string]*Owner, k string) bool { _, ok := m[k]; return ok }
