package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// workerVolumes returns the volumes of worker's task_workers row.
func (env *engineTestEnv) workerVolumes(worker string) []string {
	env.t.Helper()
	var vols []string
	if err := env.pool.QueryRow(context.Background(),
		`SELECT volumes FROM task_workers WHERE worker_id = $1`, worker).Scan(&vols); err != nil {
		env.t.Fatalf("worker %s: %v", worker, err)
	}
	return vols
}

func (env *engineTestEnv) runningRuns(scheduleID string) int {
	n := 0
	for _, r := range env.runs(scheduleID) {
		if r.status == "running" {
			n++
		}
	}
	return n
}

// Two offline map runs never run at once, on one worker or on two, while an
// offline map run and a geodata run do not hold each other up.
func TestEngine_OfflineMapClassRule(t *testing.T) {
	env := newEngineTestEnv(t)
	geoRun, offRun := newBlocker(true), newBlocker(true)
	geo := env.register("geo", geoRun.run, func(d *Definition) { d.Resource = ResourceGeodata })
	off1 := env.register("off1", offRun.run, func(d *Definition) { d.Resource = ResourceOfflineMap })
	off2 := env.register("off2", offRun.run, func(d *Definition) { d.Resource = ResourceOfflineMap })
	now := time.Now()
	geoID := env.insertSchedule(geo.Key, Timing{}, new(now.Add(-3*time.Minute)))
	off1ID := env.insertSchedule(off1.Key, Timing{}, new(now.Add(-2*time.Minute)))
	off2ID := env.insertSchedule(off2.Key, Timing{}, new(now.Add(-time.Minute)))
	a := env.engine("a")
	b := env.engine("b")
	ctx := context.Background()

	// The geodata run is claimed first; the offline map run follows next to it.
	a.claimPass(ctx)
	geoRun.waitStart(t)
	offRun.waitStart(t)
	b.claimPass(ctx)
	if env.runningRuns(geoID) != 1 || env.runningRuns(off1ID) != 1 {
		t.Fatalf("geodata runs %d, first offline runs %d; want one each", env.runningRuns(geoID), env.runningRuns(off1ID))
	}
	if n := len(env.runs(off2ID)); n != 0 {
		t.Fatalf("second offline map run started while the first runs (%d runs)", n)
	}

	// The geodata run ends; another geodata run starts while the offline
	// map run still holds its class.
	geoRun.release <- struct{}{}
	waitFor(t, "geodata run completed", func() bool { r := env.runs(geoID); return len(r) == 1 && r[0].status == "completed" })
	geo2 := env.register("geo2", geoRun.run, func(d *Definition) { d.Resource = ResourceGeodata })
	geo2ID := env.insertSchedule(geo2.Key, Timing{}, dueNow())
	b.claimPass(ctx)
	geoRun.waitStart(t)
	if env.runningRuns(geo2ID) != 1 || env.runningRuns(off1ID) != 1 {
		t.Fatal("a geodata run waited for the offline map run")
	}
	if n := len(env.runs(off2ID)); n != 0 {
		t.Fatalf("second offline map run started while the first runs (%d runs)", n)
	}

	// Once the first offline map run ended, the second one is claimed.
	offRun.release <- struct{}{}
	waitFor(t, "first offline run completed", func() bool { r := env.runs(off1ID); return len(r) == 1 && r[0].status == "completed" })
	a.claimPass(ctx)
	offRun.waitStart(t)
	if env.runningRuns(off2ID) != 1 {
		t.Fatal("second offline map run not claimed after the first ended")
	}
}

// Requests that arrive while an offline map run works (three area edits)
// collapse into exactly one more run.
func TestEngine_OfflineMapRequestsDuringARunCollapse(t *testing.T) {
	env := newEngineTestEnv(t)
	run := newBlocker(true)
	timing := Timing{Kind: KindInterval, IntervalSeconds: 86400}
	def := env.register("off", run.run, func(d *Definition) {
		d.Resource = ResourceOfflineMap
		d.Builtin = &BuiltinSchedule{Key: env.key("off"), Timing: timing}
	})
	id := env.insertSchedule(def.Key, timing, dueNow(), def.Builtin.Key)
	a := env.engine("a")
	ctx := context.Background()
	a.claimPass(ctx)
	run.waitStart(t)
	for range 3 {
		if _, err := a.RequestRun(ctx, def.Builtin.Key, Automatic); err != nil {
			t.Fatal(err)
		}
	}
	run.release <- struct{}{}
	waitFor(t, "first run completed", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })

	a.claimPass(ctx)
	run.waitStart(t)
	run.release <- struct{}{}
	waitFor(t, "second run completed", func() bool { r := env.runs(id); return len(r) == 2 && r[1].status == "completed" })

	a.claimPass(ctx)
	if n := len(env.runs(id)); n != 2 {
		t.Fatalf("runs = %d, want the run and exactly one more", n)
	}
}

// The maintenance window holds back offline map runs no admin requested,
// and lets those an admin requested through.
func TestEngine_WindowAppliesToOfflineMap(t *testing.T) {
	env := newEngineTestEnv(t)
	now := time.Now().UTC()
	start := now.Add(2 * time.Hour).Format("15:04")
	end := now.Add(3 * time.Hour).Format("15:04")
	env.set[SettingMaintenanceWindow] = fmt.Sprintf(`{"enabled":true,"start":%q,"end":%q}`, start, end)
	var ran atomic.Int32
	off := env.register("off", func(context.Context, RunContext) error { ran.Add(1); return nil },
		func(d *Definition) { d.Resource = ResourceOfflineMap })
	plain := env.register("plain", func(context.Context, RunContext) error { return nil })
	offID := env.insertSchedule(off.Key, Timing{}, dueNow())
	plainID := env.insertSchedule(plain.Key, Timing{}, dueNow())
	a := env.engine("a")
	ctx := context.Background()

	a.claimPass(ctx)
	waitFor(t, "run of the task without a class", func() bool { r := env.runs(plainID); return len(r) == 1 && r[0].status == "completed" })
	s := env.schedule(offID)
	if len(env.runs(offID)) != 0 || s.NextRunAt == nil {
		t.Fatalf("offline map run not deferred: runs %d, schedule %+v", len(env.runs(offID)), s)
	}
	if got := s.NextRunAt.UTC().Format("15:04"); got != start {
		t.Fatalf("deferred to %s, want window start %s", got, start)
	}

	// An admin's request ignores the window.
	if _, err := env.pool.Exec(ctx, `
		UPDATE task_schedules SET ignore_window_once = true, next_trigger = 'manual',
		       next_run_at = now() - interval '1 second' WHERE id = $1::uuid`, offID); err != nil {
		t.Fatal(err)
	}
	a.claimPass(ctx)
	waitFor(t, "admin-requested offline map run", func() bool { r := env.runs(offID); return len(r) == 1 && r[0].status == "completed" })
	if ran.Load() != 1 {
		t.Fatalf("offline map runs = %d", ran.Load())
	}
}

// fakeProbe is a VolumeProbe whose outcome the test switches and whose
// recorded outcomes it collects.
type fakeProbe struct {
	ok      atomic.Bool
	probes  atomic.Int32
	mu      sync.Mutex
	records []error
	workers []string
}

func (f *fakeProbe) probe() VolumeProbe {
	return VolumeProbe{
		Probe: func(ctx context.Context) error {
			f.probes.Add(1)
			if _, ok := ctx.Deadline(); !ok {
				return errors.New("probe without a deadline")
			}
			if f.ok.Load() {
				return nil
			}
			return errors.New("store unwritable")
		},
		Record: func(ctx context.Context, tx pgx.Tx, worker string, err error) error {
			// The record runs inside the registration's transaction.
			var n int
			if qerr := tx.QueryRow(ctx, `SELECT count(*) FROM task_workers WHERE worker_id = $1`, worker).Scan(&n); qerr != nil {
				return qerr
			}
			if n != 1 {
				return fmt.Errorf("worker row not visible to the record (%d rows)", n)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.records = append(f.records, err)
			f.workers = append(f.workers, worker)
			return nil
		},
	}
}

func (f *fakeProbe) recorded() []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.records)
}

// A failed write probe drops the volume from the worker's list, so the
// worker does not claim a task that needs it, and records the failure; a
// later successful probe lists the volume again and records the success.
func TestEngine_VolumeProbeDropsVolumeUntilItSucceeds(t *testing.T) {
	env := newEngineTestEnv(t)
	var ran atomic.Int32
	def := env.register("off", func(context.Context, RunContext) error { ran.Add(1); return nil }, func(d *Definition) {
		d.Resource = ResourceOfflineMap
		d.NeedsVolumes = []string{VolumeOfflineMap}
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	fp := &fakeProbe{}
	a := env.engine("a", func(c *Config) {
		c.VolumeProbes = map[string]VolumeProbe{VolumeOfflineMap: fp.probe()}
		c.Timing.VolumeProbe = 20 * time.Millisecond
	})
	ctx := context.Background()

	want := slices.DeleteFunc(slices.Clone(AllVolumes), func(v string) bool { return v == VolumeOfflineMap })
	if got := env.workerVolumes(a.WorkerID()); !slices.Equal(got, want) {
		t.Fatalf("registered volumes = %v, want %v", got, want)
	}
	if recs := fp.recorded(); len(recs) != 1 || recs[0] == nil || fp.workers[0] != a.WorkerID() {
		t.Fatalf("records after the failed probe = %v (workers %v)", recs, fp.workers)
	}
	if a.hasVolume(VolumeOfflineMap) || !a.probesWaiting() {
		t.Fatal("volume listed locally after a failed probe")
	}
	a.claimPass(ctx)
	if len(env.runs(id)) != 0 {
		t.Fatal("task claimed by a worker whose probe failed")
	}
	if s := env.schedule(id); s.NextRunAt == nil {
		t.Fatal("schedule not left due")
	}
	// The heartbeat re-registers a lost row with the probed list.
	if _, err := env.pool.Exec(ctx, `DELETE FROM task_workers WHERE worker_id = $1`, a.WorkerID()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if got := env.workerVolumes(a.WorkerID()); !slices.Equal(got, want) {
		t.Fatalf("re-registered volumes = %v, want %v", got, want)
	}

	// Still failing: the retry changes nothing and records nothing.
	a.retryVolumeProbes(ctx)
	if len(fp.recorded()) != 1 || a.hasVolume(VolumeOfflineMap) {
		t.Fatal("a failing retry changed the worker")
	}

	// The probe succeeds at a retry of the loop, which then ends.
	fp.ok.Store(true)
	done := make(chan struct{})
	go func() { a.volumeProbeLoop(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("probe loop did not end after the volume was listed")
	}
	if got := env.workerVolumes(a.WorkerID()); !slices.Equal(got, AllVolumes) {
		t.Fatalf("volumes after the successful probe = %v, want %v", got, AllVolumes)
	}
	if recs := fp.recorded(); len(recs) != 2 || recs[1] != nil {
		t.Fatalf("records = %v, want the failure and then the success", recs)
	}
	if !a.hasVolume(VolumeOfflineMap) || a.probesWaiting() {
		t.Fatal("volume not listed locally after the successful probe")
	}
	a.claimPass(ctx)
	waitFor(t, "run on the worker with the volume", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })
}

// A worker whose probe succeeds lists the volume at once and records the
// success; an instance that runs no cluster tasks probes nothing.
func TestEngine_VolumeProbeSuccessAndNonWorker(t *testing.T) {
	env := newEngineTestEnv(t)
	ok := &fakeProbe{}
	ok.ok.Store(true)
	a := env.engine("a", func(c *Config) {
		c.VolumeProbes = map[string]VolumeProbe{VolumeOfflineMap: ok.probe()}
	})
	if got := env.workerVolumes(a.WorkerID()); !slices.Equal(got, AllVolumes) {
		t.Fatalf("volumes = %v", got)
	}
	if recs := ok.recorded(); len(recs) != 1 || recs[0] != nil {
		t.Fatalf("records = %v, want one success", recs)
	}

	failing := &fakeProbe{}
	b := env.engine("b", func(c *Config) {
		c.RunsTasks = false
		c.VolumeProbes = map[string]VolumeProbe{VolumeOfflineMap: failing.probe()}
	})
	if failing.probes.Load() != 0 || len(failing.recorded()) != 0 {
		t.Fatal("an instance without cluster tasks ran the probe")
	}
	if got := env.workerVolumes(b.WorkerID()); !slices.Equal(got, AllVolumes) {
		t.Fatalf("volumes of an instance without cluster tasks = %v", got)
	}

	// A volume not in the list is not probed.
	unlisted := &fakeProbe{}
	c := env.engine("c", func(c *Config) {
		c.Volumes = []string{VolumeOSM}
		c.VolumeProbes = map[string]VolumeProbe{VolumeOfflineMap: unlisted.probe()}
	})
	if unlisted.probes.Load() != 0 {
		t.Fatal("an unlisted volume was probed")
	}
	if got := env.workerVolumes(c.WorkerID()); !slices.Equal(got, []string{VolumeOSM}) {
		t.Fatalf("volumes = %v", got)
	}
}

// A failing record neither fails the registration nor aborts its
// transaction.
func TestEngine_VolumeProbeRecordFailureKeepsRegistration(t *testing.T) {
	env := newEngineTestEnv(t)
	p := VolumeProbe{
		Probe: func(context.Context) error { return errors.New("unwritable") },
		Record: func(ctx context.Context, tx pgx.Tx, _ string, _ error) error {
			_, err := tx.Exec(ctx, `SELECT 1/0`)
			return err
		},
	}
	a := env.engine("a", func(c *Config) { c.VolumeProbes = map[string]VolumeProbe{VolumeOfflineMap: p} })
	if got := env.workerVolumes(a.WorkerID()); slices.Contains(got, VolumeOfflineMap) || len(got) != len(AllVolumes)-1 {
		t.Fatalf("volumes = %v", got)
	}
}

func TestNew_RejectsInvalidVolumeProbes(t *testing.T) {
	env := newEngineTestEnv(t)
	probe := func(context.Context) error { return nil }
	for name, probes := range map[string]map[string]VolumeProbe{
		"unknown volume": {"tiles": {Probe: probe}},
		"no probe":       {VolumeOfflineMap: {}},
	} {
		if _, err := New(env.pool, Config{VolumeProbes: probes}, Hooks{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
