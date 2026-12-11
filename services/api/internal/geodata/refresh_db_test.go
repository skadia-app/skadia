package geodata

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const refreshWeek = 7 * 24 * time.Hour

// refreshRun runs geodata.refresh on the harness's transaction and returns
// the run requests it made.
func (h *recHarness) refreshRun(redownload, trigger string) []tasks.RequestMode {
	h.t.Helper()
	var modes []tasks.RequestMode
	f := NewRefresher(RefreshConfig{DB: h.tx, RequestRun: func(_ context.Context, m tasks.RequestMode) error {
		modes = append(modes, m)
		return nil
	}})
	params, _ := json.Marshal(map[string]string{RefreshParamRedownload: redownload})
	if err := f.Run(context.Background(), tasks.RunContext{
		JobID: h.newJob(RefreshKey, "running", "", time.Time{}), UserID: tasks.SystemUserID,
		Params: params, TriggeredBy: trigger, Period: refreshWeek,
	}); err != nil {
		h.t.Fatalf("refresh run: %v", err)
	}
	return modes
}

// importedArea adds an area with osm_data, applies it and dates its source's
// last update age back.
func (h *recHarness) importedArea(id string, age time.Duration) {
	h.t.Helper()
	h.addArea(id, FeatureOSMData)
	h.settle(id)
	h.exec(`UPDATE geo_sources SET fetched_at = now() - make_interval(secs => $2), patched_at = NULL WHERE id = $1`,
		id, age.Seconds())
}

func TestRefresh_WhichAreasAreFlagged(t *testing.T) {
	h := newRecHarness(t)
	h.importedArea("rf-due", 10*24*time.Hour)
	h.importedArea("rf-off", 10*24*time.Hour)
	h.importedArea("rf-fresh", 24*time.Hour)
	h.importedArea("rf-working", 10*24*time.Hour)
	h.importedArea("rf-deleting", 10*24*time.Hour)
	// A slow area: its last update took three days, which keeps it fresh for
	// six; without that figure five days would not be fresh under a weekly
	// schedule.
	h.importedArea("rf-slow", 5*24*time.Hour)
	h.exec(`UPDATE geo_areas SET last_run_stats = '{"osm_import":{"seconds":259200}}' WHERE id = 'rf-slow'`)
	h.addArea("rf-dem", FeatureElevation)
	h.settle("rf-dem")
	h.exec(`UPDATE geo_areas SET auto_update = false WHERE id = 'rf-off'`)
	h.exec(`UPDATE geo_areas SET working_job_id = $1 WHERE id = 'rf-working'`, h.newJob("x", "running", "", time.Time{}))
	h.exec(`UPDATE geo_areas SET requested_ops = '{delete}', desired_rev = desired_rev + 1 WHERE id = 'rf-deleting'`)
	h.addArea("rf-never", FeatureOSMData) // never imported

	modes := h.refreshRun(RedownloadNever, tasks.TriggerSchedule)
	flagged := func() []string {
		var out []string
		areas, err := ListAreas(context.Background(), h.tx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range areas {
			if a.RefreshRequestedAt != nil {
				out = append(out, a.ID)
			}
		}
		return out
	}
	if got := flagged(); !slices.Equal(got, []string{"rf-due"}) {
		t.Fatalf("flagged = %v", got)
	}
	if a := h.area("rf-due"); a.ManualRequestedAt != nil || len(a.RequestedOps) != 0 {
		t.Fatalf("scheduled refresh set marker %v ops %v", a.ManualRequestedAt, a.RequestedOps)
	}
	if !slices.Equal(modes, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("requests = %v", modes)
	}

	// An admin's run passes over nothing for freshness and sets the marker.
	modes = h.refreshRun(RedownloadNever, tasks.TriggerManual)
	if got := flagged(); !slices.Equal(got, []string{"rf-due", "rf-fresh", "rf-slow"}) {
		t.Fatalf("admin flagged = %v", got)
	}
	if h.area("rf-fresh").ManualRequestedAt == nil {
		t.Fatal("admin refresh did not set the marker")
	}
	if !slices.Equal(modes, []tasks.RequestMode{tasks.Manual}) {
		t.Fatalf("admin requests = %v", modes)
	}
}

func TestRefresh_WaitingFlagKeepsItsTimeButGetsTheOp(t *testing.T) {
	h := newRecHarness(t)
	h.importedArea("rf-wait", 10*24*time.Hour)
	h.exec(`UPDATE geo_areas SET refresh_requested_at = now() - interval '3 days' WHERE id = 'rf-wait'`)
	before := h.area("rf-wait").RefreshRequestedAt

	h.refreshRun(RedownloadWhenTooOld, tasks.TriggerSchedule)
	a := h.area("rf-wait")
	if !a.RefreshRequestedAt.Equal(*before) || !slices.Equal(a.RequestedOps, []Op{OpRedownloadIfTooOld}) {
		t.Fatalf("flag %v (was %v) ops %v", a.RefreshRequestedAt, before, a.RequestedOps)
	}
	h.refreshRun(RedownloadAlways, tasks.TriggerSchedule)
	if a := h.area("rf-wait"); !a.RefreshRequestedAt.Equal(*before) || !slices.Equal(a.RequestedOps, []Op{OpRedownload, OpRedownloadIfTooOld}) {
		t.Fatalf("ops after always = %v", a.RequestedOps)
	}
}

func TestRefresh_NothingFlaggedRequestsNothing(t *testing.T) {
	h := newRecHarness(t)
	h.importedArea("rf-fresh", time.Hour)
	if modes := h.refreshRun(RedownloadNever, tasks.TriggerSchedule); len(modes) != 0 {
		t.Fatalf("requests = %v", modes)
	}
}

// TestRefresh_TooOldSourceByMode runs a scheduled refresh and the reconcile
// run it requests against a source too old to patch, for each value of the
// redownload param.
func TestRefresh_TooOldSourceByMode(t *testing.T) {
	cases := []struct {
		mode     string
		code     string // expected last_error code; "" = applied
		download bool
	}{
		{RedownloadNever, CodeSourceTooOld, false},
		{RedownloadWhenTooOld, "", true},
		{RedownloadAlways, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			h := newRecHarness(t)
			h.importedArea("rf-old", 100*24*time.Hour)
			var downloaded bool
			h.override[StepSourceFetch] = func(_ context.Context, in StepInput) (StepResult, error) {
				// A patch is too old; a download happens with redownload, or
				// with redownload_if_too_old after the patch said so.
				if in.Work.HasOp(OpRedownload) || in.Work.HasOp(OpRedownloadIfTooOld) {
					downloaded = true
					h.setSource(in.Area.ID, 500)
					return StepResult{Wrote: true}, nil
				}
				return StepResult{}, &StepError{Code: CodeSourceTooOld, Params: map[string]any{"download_bytes": 1 << 30}}
			}
			h.refreshRun(tc.mode, tasks.TriggerSchedule)
			err := h.run(context.Background(), tasks.TriggerTask)
			a := h.area("rf-old")
			if downloaded != tc.download {
				t.Fatalf("downloaded = %v", downloaded)
			}
			if tc.code == "" {
				if err != nil || a.Pending() || len(a.RequestedOps) != 0 || a.OSMGeneration != 2 {
					t.Fatalf("not applied: %v ops %v gen %d", err, a.RequestedOps, a.OSMGeneration)
				}
				return
			}
			if err == nil || a.LastError == nil || a.LastError.Code != tc.code || a.NextAttemptAt != nil {
				t.Fatalf("run %v error %+v next %v", err, a.LastError, a.NextAttemptAt)
			}
			// It waits for a decision: the next scheduled refresh and run do
			// not try again by themselves.
			if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil || len(h.calls) != 0 {
				t.Fatalf("retried without a decision: %v %v", err, h.calls)
			}
			// "Neu laden" downloads.
			if _, err := RequestRedownload(context.Background(), h.tx, "rf-old", ActionOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := h.run(context.Background(), tasks.TriggerManual); err != nil || !downloaded {
				t.Fatalf("redownload run: %v downloaded %v", err, downloaded)
			}
			if a := h.area("rf-old"); a.Pending() || a.LastError != nil {
				t.Fatalf("after redownload: %+v", a.LastError)
			}
		})
	}
}

func TestAreaFresh(t *testing.T) {
	now := hwT0
	week := 7 * 24 * time.Hour
	src := func(fetched, patched *time.Time) map[string]Source {
		return map[string]Source{"f": {ID: "f", FetchedAt: fetched, PatchedAt: patched}}
	}
	a := Area{ID: "f", SourceIDs: []string{"f"}}
	never := RefreshParams{Redownload: RedownloadNever}
	always := RefreshParams{Redownload: RedownloadAlways}
	if !areaFresh(a, src(nil, new(now.Add(-3*24*time.Hour))), never, week, now) {
		t.Fatal("patched 3 days ago under a weekly schedule must be fresh")
	}
	if areaFresh(a, src(nil, new(now.Add(-4*24*time.Hour))), never, week, now) {
		t.Fatal("patched 4 days ago under a weekly schedule must not be fresh")
	}
	if areaFresh(a, src(new(now.Add(-30*24*time.Hour)), new(now.Add(-time.Hour))), always, week, now) {
		t.Fatal("with always only fetched_at counts")
	}
	if areaFresh(a, src(nil, nil), never, week, now) || areaFresh(a, map[string]Source{}, never, week, now) {
		t.Fatal("a source without dates (or without a row) is not fresh")
	}
	// A long update widens the threshold: twice its duration.
	slow := a
	slow.LastRunStats = map[string]StepStats{
		string(StepSourceFetch): {Seconds: 3600}, string(StepOSMImport): {Seconds: 2 * 86400}, string(StepOSMEnrich): {Seconds: 3600},
	}
	day := 24 * time.Hour
	if !areaFresh(slow, src(nil, new(now.Add(-3*day))), never, day, now) {
		t.Fatal("an update of two days keeps the area fresh for four days under a daily schedule")
	}
}

func TestParseRefreshParams(t *testing.T) {
	for raw, want := range map[string]string{
		``: RedownloadNever, `{}`: RedownloadNever, `null`: RedownloadNever,
		`{"redownload":"when_too_old"}`: RedownloadWhenTooOld, `{"redownload":"always"}`: RedownloadAlways,
	} {
		p, err := ParseRefreshParams(json.RawMessage(raw))
		if err != nil || p.Redownload != want {
			t.Fatalf("%q: %+v %v", raw, p, err)
		}
	}
	if _, err := ParseRefreshParams(json.RawMessage(`{"redownload":"sometimes"}`)); err == nil {
		t.Fatal("unknown value accepted")
	}
	if op, ok := (RefreshParams{Redownload: RedownloadWhenTooOld}).op(); !ok || op != OpRedownloadIfTooOld {
		t.Fatal("when_too_old op")
	}
	if op, ok := (RefreshParams{Redownload: RedownloadAlways}).op(); !ok || op != OpRedownload {
		t.Fatal("always op")
	}
	if _, ok := (RefreshParams{Redownload: RedownloadNever}).op(); ok {
		t.Fatal("never adds no op")
	}
}

func TestDefinitionsRegister(t *testing.T) {
	gate := NewAdoptionGate(nil)
	gate.SetAdopted()
	rec := NewReconciler(ReconcileConfig{Steps: StepSet{}})
	cat := tasks.NewCatalog()
	cat.Register(ReconcileDefinition(rec, gate))
	cat.Register(RefreshDefinition(NewRefresher(RefreshConfig{}), gate))
	d, ok := cat.Lookup(ReconcileKey)
	if !ok || d.Resource != tasks.ResourceGeodata || !d.DiskGuard || d.Retry != nil || d.RetryInterrupted ||
		d.RunNow == nil || d.VolumesFn == nil || d.Builtin == nil || !d.Builtin.Required ||
		d.Builtin.Timing.IntervalSeconds != 86400 || !slices.Equal(d.Requests, []string{ReconcileKey}) {
		t.Fatalf("reconcile definition: %+v", d)
	}
	f, ok := cat.Lookup(RefreshKey)
	if !ok || f.Resource != tasks.ResourceNone || !slices.Equal(f.Requests, []string{ReconcileKey}) ||
		len(f.ParamFields) != 1 || f.ValidateParams(json.RawMessage(`{"redownload":"x"}`)) == nil {
		t.Fatalf("refresh definition: %+v", f)
	}
	if ok, _ := d.Enabled(); !ok {
		t.Fatal("adopted gate must enable the tasks")
	}
}

func TestAdoptionGate(t *testing.T) {
	h := newRecHarness(t)
	g := NewAdoptionGate(h.tx)
	clock := time.Now()
	g.now = func() time.Time { return clock }
	if ok, reason := g.Enabled(); ok || reason == "" {
		t.Fatal("enabled before adoption")
	}
	if err := MarkAdopted(context.Background(), h.tx, "test"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := g.Enabled(); ok {
		t.Fatal("read again within the recheck interval")
	}
	clock = clock.Add(adoptionRecheck)
	if ok, _ := g.Enabled(); !ok {
		t.Fatal("adoption not seen after the recheck interval")
	}
}
