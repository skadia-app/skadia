package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func noopBody(context.Context) error { return nil }

func fullMaintenanceDeps() maintenanceDeps {
	return maintenanceDeps{
		importLogCleanup:    noopBody,
		gdprArtifacts:       noopBody,
		localTransferFiles:  noopBody,
		tokenCleanup:        noopBody,
		purgeDeletedUsers:   noopBody,
		purgeNeedsLibrary:   true,
		osmIndexes:          noopBody,
		osmIndexMaintenance: true,
		jobRetention:        noopBody,
		jobRetentionEnabled: true,
		shadowfsReconcile:   noopBody,
		readinessReconcile:  noopBody,
		readinessInterval:   6 * time.Hour,
		deviceOrphanCleanup: noopBody,
		idempotencyKeys:     noopBody,
		agentRateLimits:     noopBody,
	}
}

func buildMaintenanceCatalog(t *testing.T, d maintenanceDeps) *tasks.Catalog {
	t.Helper()
	if err := validateMaintenanceDeps(d); err != nil {
		t.Fatalf("validateMaintenanceDeps: %v", err)
	}
	cat := tasks.NewCatalog()
	registerMaintenanceTasks(cat.Register, d)
	return cat
}

func TestRegisterMaintenanceTasks_KeysAndSchedules(t *testing.T) {
	cat := buildMaintenanceCatalog(t, fullMaintenanceDeps())

	type want struct {
		locality      tasks.Locality
		timing        tasks.Timing
		runAtStart    bool
		instanceEvery time.Duration
	}
	interval := func(d time.Duration) tasks.Timing {
		return tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: int(d / time.Second)}
	}
	daily := func(hhmm string) tasks.Timing {
		return tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqDaily, Time: hhmm}
	}
	wants := map[string]want{
		"maintenance.import_log_stale_cleanup": {tasks.Cluster, interval(10 * time.Minute), false, 0},
		"maintenance.gdpr_artifacts":           {tasks.Cluster, interval(5 * time.Minute), false, 0},
		"maintenance.local_transfer_files":     {tasks.Instance, tasks.Timing{}, false, 5 * time.Minute},
		"maintenance.token_cleanup":            {tasks.Cluster, daily("03:30"), true, 0},
		"maintenance.purge_deleted_users":      {tasks.Cluster, daily("03:40"), true, 0},
		"maintenance.osm_required_indexes":     {tasks.Cluster, daily("04:00"), true, 0},
		"maintenance.job_retention":            {tasks.Cluster, daily("04:30"), false, 0},
		"maintenance.shadowfs_reconcile":       {tasks.Cluster, daily("05:00"), true, 0},
		"maintenance.readiness_reconcile":      {tasks.Cluster, interval(6 * time.Hour), true, 0},
		"maintenance.device_orphan_cleanup": {tasks.Cluster,
			tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqWeekly, Weekday: 7, Time: "05:30"}, false, 0},
		"maintenance.idempotency_keys":  {tasks.Cluster, interval(time.Hour), false, 0},
		"maintenance.agent_rate_limits": {tasks.Cluster, interval(time.Hour), false, 0},
	}

	var got []string
	for _, def := range cat.All() {
		got = append(got, def.Key)
		if origin := def.Origin(); origin.Purpose == "" || (origin.Source != dbaccount.WorkRow && origin.Source != dbaccount.Instance) {
			t.Errorf("%s: missing maintenance origin", def.Key)
		}
	}
	var keys []string
	for k := range wants {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(got, keys) {
		t.Fatalf("registered keys = %v, want %v", got, keys)
	}

	for key, w := range wants {
		def, _ := cat.Lookup(key)
		if def.JobType != key {
			t.Errorf("%s: job type %q, want the task key", key, def.JobType)
		}
		if def.Scope != tasks.ScopeSystem {
			t.Errorf("%s: scope %q, want system", key, def.Scope)
		}
		if !def.Hidden {
			t.Errorf("%s: not hidden", key)
		}
		if def.Resource != tasks.ResourceNone {
			t.Errorf("%s: resource %q, want none", key, def.Resource)
		}
		if def.Locality != w.locality {
			t.Errorf("%s: locality %v, want %v", key, def.Locality, w.locality)
		}
		if w.locality == tasks.Instance {
			if def.Builtin != nil {
				t.Errorf("%s: instance task with a built-in schedule", key)
			}
			if def.InstanceEvery != w.instanceEvery {
				t.Errorf("%s: every %v, want %v", key, def.InstanceEvery, w.instanceEvery)
			}
			continue
		}
		wantMax := 15 * time.Minute
		switch key {
		case "maintenance.purge_deleted_users", "maintenance.shadowfs_reconcile":
			wantMax = 6 * time.Hour
		}
		if def.MaxRuntime != wantMax {
			t.Errorf("%s: max runtime %v, want %v", key, def.MaxRuntime, wantMax)
		}
		if def.Builtin == nil {
			t.Fatalf("%s: no built-in schedule", key)
		}
		if def.Builtin.Key != key {
			t.Errorf("%s: built-in key %q", key, def.Builtin.Key)
		}
		if def.Builtin.Timing != w.timing {
			t.Errorf("%s: timing %+v, want %+v", key, def.Builtin.Timing, w.timing)
		}
		if def.Builtin.RunAtStart != w.runAtStart {
			t.Errorf("%s: RunAtStart %v, want %v", key, def.Builtin.RunAtStart, w.runAtStart)
		}
		if def.Builtin.Required {
			t.Errorf("%s: required", key)
		}
		if got := def.Builtin.TimingFromConfig; got != (key == "maintenance.readiness_reconcile") {
			t.Errorf("%s: TimingFromConfig %v", key, got)
		}
		norm := def.Builtin.Timing.Normalize("UTC", time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC))
		if err := norm.Validate(); err != nil {
			t.Errorf("%s: timing invalid: %v", key, err)
		}
		if def.Enabled != nil {
			if ok, reason := def.Enabled(); !ok {
				t.Errorf("%s: disabled (%s) with every switch on", key, reason)
			}
		}
	}
}

// unitRecorder records the units a run begins.
type unitRecorder struct {
	tasks.Reporter
	limits []time.Duration
}

func (u *unitRecorder) BeginUnit(_ string, limit time.Duration) { u.limits = append(u.limits, limit) }

func TestRegisterMaintenanceTasks_OSMIndexesRunWithoutLimit(t *testing.T) {
	var bodyLimits []time.Duration
	rec := &unitRecorder{}
	d := fullMaintenanceDeps()
	d.osmIndexes = func(context.Context) error {
		bodyLimits = slices.Clone(rec.limits)
		return nil
	}
	cat := buildMaintenanceCatalog(t, d)
	def, _ := cat.Lookup("maintenance.osm_required_indexes")
	if err := def.Run(context.Background(), tasks.RunContext{Reporter: rec}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !slices.Equal(bodyLimits, []time.Duration{tasks.NoLimit}) {
		t.Fatalf("units begun before the index build = %v, want one without limit", bodyLimits)
	}
	// Without a reporter (never the case for a cluster run) the body still runs.
	if err := def.Run(context.Background(), tasks.RunContext{}); err != nil {
		t.Fatalf("run without reporter: %v", err)
	}
}

func TestRegisterMaintenanceTasks_Flags(t *testing.T) {
	cat := buildMaintenanceCatalog(t, fullMaintenanceDeps())

	idx, _ := cat.Lookup("maintenance.osm_required_indexes")
	if !slices.Equal(idx.BuildCapabilities, []string{capabilities.KeyOSMImport}) {
		t.Errorf("index maintenance capabilities = %v", idx.BuildCapabilities)
	}
	if !slices.Equal(idx.Retry, []time.Duration{10 * time.Minute}) {
		t.Errorf("index maintenance retry = %v", idx.Retry)
	}
	if idx.RetryInterrupted {
		t.Error("index maintenance retries interrupted runs")
	}

	for _, key := range []string{"maintenance.purge_deleted_users", "maintenance.shadowfs_reconcile"} {
		def, _ := cat.Lookup(key)
		if !slices.Equal(def.NeedsVolumes, []string{tasks.VolumeLibrary}) {
			t.Errorf("%s: volumes %v, want library", key, def.NeedsVolumes)
		}
	}
	for _, def := range cat.All() {
		switch def.Key {
		case "maintenance.purge_deleted_users", "maintenance.shadowfs_reconcile":
		default:
			if len(def.NeedsVolumes) != 0 {
				t.Errorf("%s: unexpected volumes %v", def.Key, def.NeedsVolumes)
			}
		}
	}
}

func TestRegisterMaintenanceTasks_ConfigSwitches(t *testing.T) {
	d := fullMaintenanceDeps()
	d.osmIndexMaintenance = false
	d.jobRetentionEnabled = false
	d.purgeNeedsLibrary = false
	d.shadowfsReconcile = nil
	d.readinessReconcile = nil
	cat := buildMaintenanceCatalog(t, d)

	for _, key := range []string{"maintenance.shadowfs_reconcile", "maintenance.readiness_reconcile"} {
		if _, ok := cat.Lookup(key); ok {
			t.Errorf("%s registered without its dependency", key)
		}
	}
	purge, _ := cat.Lookup("maintenance.purge_deleted_users")
	if len(purge.NeedsVolumes) != 0 {
		t.Errorf("purge needs %v without a local store", purge.NeedsVolumes)
	}
	for key, wantReason := range map[string]string{
		"maintenance.osm_required_indexes": "SKADIA_OSM_INDEX_MAINTENANCE=off",
		"maintenance.job_retention":        "BACKGROUND_JOB_RETENTION_DAYS=0 and BACKGROUND_JOB_REPORT_RETENTION_DAYS=0",
	} {
		def, ok := cat.Lookup(key)
		if !ok {
			t.Fatalf("%s not registered while switched off", key)
		}
		if def.Enabled == nil {
			t.Fatalf("%s: no Enabled func", key)
		}
		if ok, reason := def.Enabled(); ok || reason != wantReason {
			t.Errorf("%s: Enabled() = %v, %q; want false, %q", key, ok, reason, wantReason)
		}
	}
}

func TestValidateMaintenanceDeps(t *testing.T) {
	d := fullMaintenanceDeps()
	d.gdprArtifacts = nil
	if err := validateMaintenanceDeps(d); err == nil {
		t.Error("missing body accepted")
	}
	d = fullMaintenanceDeps()
	d.readinessInterval = 30 * time.Second
	if err := validateMaintenanceDeps(d); err == nil {
		t.Error("readiness interval below one minute accepted")
	}
}

func TestTaskEngineConfig(t *testing.T) {
	cfg := &config.Config{
		Database:           config.DatabaseLogins{Server: "postgres://example/db"},
		OSMDataDir:         "/data/osm",
		DEMDataDir:         "/data/dem",
		BRouterSegmentsDir: "/data/brouter/segments",
		RoutingGraphPath:   "/data/routing/graph.bin",
		LibraryBasePath:    "/data/library",
		OfflineMapDir:      "/data/offline-map",
		TaskWorker:         "none",
		TaskVolumes:        "osm,library",
		DeploymentProfile:  "full",
		StorageBackend:     "local",
		StorageMode:        "local",
	}
	tc, err := taskEngineConfig(cfg, "worker-1", nil)
	if err != nil {
		t.Fatalf("taskEngineConfig: %v", err)
	}
	if tc.WorkerID != "worker-1" || tc.RunsTasks || tc.DatabaseURL != cfg.Database.Server {
		t.Errorf("config = %+v", tc)
	}
	if !slices.Equal(tc.Volumes, []string{"osm", "library"}) {
		t.Errorf("volumes = %v", tc.Volumes)
	}
	wantDirs := map[string]string{
		"osm": "/data/osm", "dem": "/data/dem", "brouter": "/data/brouter/segments",
		"routing": "/data/routing/tiles", "coverage": "/data/routing/coverage", "library": "/data/library",
		"offline_map": "/data/offline-map",
	}
	if len(tc.VolumeDirs) != len(wantDirs) {
		t.Errorf("volume dirs = %v", tc.VolumeDirs)
	}
	for v, dir := range wantDirs {
		if tc.VolumeDirs[v] != dir {
			t.Errorf("volume %s dir = %q, want %q", v, tc.VolumeDirs[v], dir)
		}
	}
	if p, ok := tc.VolumeProbes[tasks.VolumeOfflineMap]; !ok || p.Probe == nil || p.Record == nil || len(tc.VolumeProbes) != 1 {
		t.Errorf("volume probes = %v", tc.VolumeProbes)
	}
	if !tc.CapabilityConfigured(capabilities.KeyOSMImport) {
		t.Error("osm_import not configured on a full profile")
	}
	if tc.CapabilityConfigured("no_such_capability") {
		t.Error("unknown capability reported configured")
	}

	cfg.DeploymentProfile = "core"
	core, err := taskEngineConfig(cfg, "worker-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if core.CapabilityConfigured(capabilities.KeyOSMImport) {
		t.Error("osm_import configured on the core profile")
	}

	for _, bad := range []struct{ worker, volumes string }{{"some", ""}, {"", "osm,tiles"}} {
		cfg.TaskWorker, cfg.TaskVolumes = bad.worker, bad.volumes
		if _, err := taskEngineConfig(cfg, "worker-1", nil); err == nil {
			t.Errorf("worker=%q volumes=%q accepted", bad.worker, bad.volumes)
		}
	}
}

func TestLegacyResumeHooksForwardAfterInstall(t *testing.T) {
	l := &legacyResumeHooks{}
	hooks := l.hooks()
	job := tasks.LegacyJob{ID: "j1", JobType: "segment_recompute"}
	if hooks.Resumable(job) {
		t.Fatal("resumable before install")
	}
	hooks.Resume(job) // no-op before install
	if err := hooks.CanResume(t.Context(), job); err != nil {
		t.Fatalf("CanResume before install: %v", err)
	}

	var resumed string
	l.resumable = func(j tasks.LegacyJob) bool { return j.JobType == "segment_recompute" }
	l.resume = func(j tasks.LegacyJob) { resumed = j.ID }
	if !hooks.Resumable(job) {
		t.Fatal("hook not forwarded")
	}
	l.canResume = func(context.Context, tasks.LegacyJob) error { return tasks.ErrNotThisWorker }
	if err := hooks.CanResume(t.Context(), job); !errors.Is(err, tasks.ErrNotThisWorker) {
		t.Fatalf("CanResume = %v, want the installed answer", err)
	}
	hooks.Resume(job)
	if resumed != "j1" {
		t.Fatalf("resumed %q", resumed)
	}
	if hooks.NotifySystemFailure == nil {
		t.Fatal("no system failure notification hook")
	}
}

// The production hooks refuse the runs of an inactive or deleted owner at
// the claim and tell the owner when a user run ended.
func TestEngineHooksCheckAndNotifyTheOwner(t *testing.T) {
	ctx := context.Background()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	userID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_active)
		VALUES ($1, $2, $3, true, 'test', true)`,
		userID, "hooks_"+userID[:8], "hooks_"+userID[:8]+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	hooks := (&legacyResumeHooks{}).hooks()
	if hooks.UserPermitted == nil || hooks.NotifyUserRun == nil {
		t.Fatal("owner hooks not set")
	}
	permitted := func() bool {
		t.Helper()
		ok, err := hooks.UserPermitted(ctx, tx, userID, nil)
		if err != nil {
			t.Fatalf("UserPermitted: %v", err)
		}
		return ok
	}
	if !permitted() {
		t.Fatal("active owner refused")
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET is_active = false WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if permitted() {
		t.Fatal("inactive owner permitted")
	}

	for _, failed := range []bool{false, true} {
		if err := hooks.NotifyUserRun(ctx, tx, tasks.UserRun{
			JobID: uuid.NewString(), UserID: userID, TaskKey: "activities.recompute",
			JobType: "activity_recompute_all", Failed: failed,
		}); err != nil {
			t.Fatalf("NotifyUserRun(failed=%v): %v", failed, err)
		}
	}
	rows, err := tx.Query(ctx, `SELECT category, data FROM notifications WHERE user_id = $1 ORDER BY created_at, category`, userID)
	if err != nil {
		t.Fatal(err)
	}
	type note struct {
		Key    string         `json:"key"`
		Params map[string]any `json:"params"`
	}
	got := map[string]note{}
	for rows.Next() {
		var category string
		var data []byte
		if err := rows.Scan(&category, &data); err != nil {
			t.Fatal(err)
		}
		var n note
		if err := json.Unmarshal(data, &n); err != nil {
			t.Fatalf("notification data %s: %v", data, err)
		}
		got[category] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for category, key := range map[string]string{"job": "notifications.jobs.completed", "job_error": "notifications.jobs.failed"} {
		n, ok := got[category]
		if !ok || n.Key != key || n.Params["jobType"] != "activity_recompute_all" {
			t.Errorf("%s notification = %+v (found %v), want key %s for activity_recompute_all", category, n, ok, key)
		}
	}
	if len(got) != 2 {
		t.Errorf("notifications = %v, want one job and one job_error", got)
	}
}

func TestRegisterGarminTasks(t *testing.T) {
	cat := tasks.NewCatalog()
	registerGarminTasks(cat.Register, new(handler.Handler))
	// No one can plan a fetch: the connection knows when it is due.
	fetch, ok := cat.Lookup(handler.GarminFetchTaskKey)
	if !ok || fetch.Scope != tasks.ScopeUser || fetch.Locality != tasks.Cluster || fetch.Resource != tasks.ResourceUserFetch || !fetch.OwnNotices || fetch.Builtin != nil || fetch.UserSchedulable {
		t.Errorf("fetch: %+v", fetch)
	}
	due, ok := cat.Lookup(taskGarminDue)
	if !ok || due.Scope != tasks.ScopeSystem || !due.Hidden || due.Origin().Purpose != dbaccount.Jobs || due.Builtin == nil ||
		!due.Builtin.RunAtStart || due.Builtin.Timing.IntervalSeconds != 300 {
		t.Errorf("timer: %+v", due)
	}
}

func TestRegisterAgentImportTasks(t *testing.T) {
	cat := tasks.NewCatalog()
	registerAgentImportTasks(cat.Register, new(handler.Handler))
	run, ok := cat.Lookup("agent.import")
	if !ok || run.Scope != tasks.ScopeUser || run.Locality != tasks.Cluster || run.Resource != tasks.ResourceUserFetch || !run.OwnNotices || run.Builtin != nil || run.UserSchedulable {
		t.Errorf("run: %+v", run)
	}
	timer, ok := cat.Lookup("agent.due")
	if !ok || !timer.Hidden || timer.Origin().Purpose != dbaccount.Jobs || timer.Builtin == nil || !timer.Builtin.RunAtStart || timer.Builtin.Timing.IntervalSeconds != 300 {
		t.Errorf("timer: %+v", timer)
	}
}
