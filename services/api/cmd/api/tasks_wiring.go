package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// newTaskWorkerID returns the id of this server process in task_workers. It
// is created once per process start and used for both the stamped database
// pool and the engine.
func newTaskWorkerID() string { return uuid.NewString() }

// taskEngineConfig builds the engine configuration of the server process
// from the environment (SKADIA_TASK_WORKER, SKADIA_TASK_VOLUMES), the
// configured data directories and the write probe of the offline map volume.
func taskEngineConfig(cfg *config.Config, workerID string, st tasks.SettingsSource) (tasks.Config, error) {
	runsTasks, err := tasks.ParseWorkerMode(cfg.TaskWorker)
	if err != nil {
		return tasks.Config{}, err
	}
	volumes, err := tasks.ParseVolumes(cfg.TaskVolumes)
	if err != nil {
		return tasks.Config{}, err
	}
	return tasks.Config{
		WorkerID:             workerID,
		RunsTasks:            runsTasks,
		Volumes:              volumes,
		VolumeDirs:           taskVolumeDirs(cfg),
		DatabaseURL:          cfg.Database.Server,
		Settings:             st,
		CapabilityConfigured: capabilityConfiguredFunc(cfg),
		VolumeProbes:         taskVolumeProbes(cfg),
	}, nil
}

// taskVolumeDirs resolves the shared data volumes to the directories this
// process uses for them (disk checks and the disk guard).
func taskVolumeDirs(cfg *config.Config) map[string]string {
	dirs := map[string]string{}
	set := func(volume, dir string) {
		if dir != "" {
			dirs[volume] = dir
		}
	}
	set(tasks.VolumeOSM, cfg.OSMDataDir)
	set(tasks.VolumeDEM, cfg.DEMDataDir)
	set(tasks.VolumeBRouter, cfg.BRouterSegmentsDir)
	if cfg.RoutingGraphPath != "" {
		base := filepath.Dir(cfg.RoutingGraphPath)
		set(tasks.VolumeRouting, filepath.Join(base, "tiles"))
		set(tasks.VolumeCoverage, filepath.Join(base, "coverage"))
	}
	set(tasks.VolumeLibrary, cfg.LibraryBasePath)
	set(tasks.VolumeOfflineMap, cfg.OfflineMapDir)
	return dirs
}

// Codes of a failed write probe of the offline map volume, recorded in
// geo_offline_state.store_probe_errors.
const (
	offlineProbeScratchUnwritable = "scratch_unwritable"
	offlineProbeStoreUnwritable   = "store_unwritable"
	// offlineProbeUpstreamUnusable: this process has no usable upstream URL,
	// so it registers no builder (newOfflineBuilder). Not recorded: the
	// store is not at fault, and without a listing worker the API reports
	// that no worker can build the offline map.
	offlineProbeUpstreamUnusable = "upstream_unusable"
)

// offlineProbeError is a failed write probe of the offline map volume.
type offlineProbeError struct {
	code string
	err  error
}

func (e *offlineProbeError) Error() string { return e.code + ": " + e.err.Error() }
func (e *offlineProbeError) Unwrap() error { return e.err }

// taskVolumeProbes returns the write probes the engine runs before a task
// worker lists a volume (tasks.Config.VolumeProbes). The offline map volume
// needs one: its builds write into the scratch directory and publish into
// the configured store, a directory or a bucket that may be missing or
// read-only although the volume is listed. A worker whose probe fails does
// not list the volume, so it never claims the offline map build, and its
// failure lets the API tell an unwritable store from a missing worker. The
// probe also fails when the process has no usable upstream URL: it then
// registers no builder (newOfflineBuilder, same rule), and a worker that
// listed the volume anyway would make the API offer the feature and keep
// requested areas waiting for a run that never comes.
func taskVolumeProbes(cfg *config.Config) map[string]tasks.VolumeProbe {
	storeCfg := offlineMapStoreConfig(cfg)
	store := sync.OnceValues(func() (offlinemap.Store, error) { return offlinemap.NewStore(storeCfg) })
	dir, upstreamURL := cfg.OfflineMapDir, cfg.OfflineMapUpstreamURL
	return map[string]tasks.VolumeProbe{
		tasks.VolumeOfflineMap: {
			Probe: func(ctx context.Context) error {
				if _, err := offlinemap.NewUpstream(offlinemap.UpstreamConfig{BaseURL: upstreamURL}); err != nil {
					return &offlineProbeError{code: offlineProbeUpstreamUnusable, err: err}
				}
				st, err := store()
				if err != nil {
					return &offlineProbeError{code: offlineProbeStoreUnwritable, err: err}
				}
				return probeOfflineMap(ctx, dir, st)
			},
			Record: recordOfflineMapProbe,
		},
	}
}

// probeOfflineMap checks that this worker can build the offline map: it
// creates, syncs and removes a file in the scratch directory below dir, then
// lets the store write and remove a probe object.
func probeOfflineMap(ctx context.Context, dir string, store offlinemap.Store) error {
	if err := probeScratch(offlinemap.ScratchDir(dir)); err != nil {
		return &offlineProbeError{code: offlineProbeScratchUnwritable, err: err}
	}
	if err := store.Probe(ctx); err != nil {
		return &offlineProbeError{code: offlineProbeStoreUnwritable, err: err}
	}
	return nil
}

// probeScratch creates, syncs and removes a file in scratch, creating the
// directory when it is missing.
func probeScratch(scratch string) error {
	if !filepath.IsAbs(scratch) {
		return fmt.Errorf("offline map scratch directory %q is not absolute", scratch)
	}
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(scratch, ".probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_, werr := f.Write([]byte("probe\n"))
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	rerr := os.Remove(name)
	if errors.Is(rerr, os.ErrNotExist) {
		rerr = nil
	}
	return errors.Join(werr, cerr, rerr)
}

// recordOfflineMapProbe records the outcome of this worker's write probe in
// geo_offline_state.store_probe_errors, {worker_id: {code, at}}: a failure
// sets the worker's entry, a success or an unusable upstream URL
// (offlineProbeUpstreamUnusable) removes it. Entries of workers without a
// task_workers row are dropped on the way; readers ignore them anyway.
func recordOfflineMapProbe(ctx context.Context, tx pgx.Tx, workerID string, probeErr error) error {
	var code *string
	if probeErr != nil {
		c := offlineProbeStoreUnwritable
		if pe, ok := errors.AsType[*offlineProbeError](probeErr); ok {
			c = pe.code
		}
		if c != offlineProbeUpstreamUnusable {
			code = &c
		}
	}
	return dbaccount.InSystem(ctx, tx, dbaccount.Maps, func(ctx context.Context) error {
		// Lock the row first: the update then runs with a snapshot taken after
		// the lock, so it sees the worker rows of every registration that
		// recorded before it and keeps their entries.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM geo_offline_state FOR UPDATE`); err != nil {
			return fmt.Errorf("lock offline map state: %w", err)
		}
		if _, err := tx.Exec(ctx, `
		UPDATE geo_offline_state
		   SET store_probe_errors = COALESCE((
		           SELECT jsonb_object_agg(e.key, e.value)
		             FROM jsonb_each(store_probe_errors) AS e
		            WHERE e.key <> $1
		              AND EXISTS (SELECT 1 FROM task_workers w WHERE w.worker_id = e.key)), '{}'::jsonb)
		       || CASE WHEN $2::text IS NULL THEN '{}'::jsonb
		               ELSE jsonb_build_object($1::text, jsonb_build_object('code', $2::text, 'at', now()))
		          END,
		       updated_at = now()`, workerID, code); err != nil {
			return fmt.Errorf("record offline map probe: %w", err)
		}
		return nil
	})
}

// capabilityConfiguredFunc reports whether a build capability is configured
// on this worker. "Configured" depends only on the deployment profile and the
// storage settings, so it is computed once without runtime probes (which
// would block a claim transaction on network calls).
func capabilityConfiguredFunc(cfg *config.Config) func(string) bool {
	caps := capabilities.BuildFromRuntime(capabilities.DetectInput{
		DeploymentProfile:    cfg.DeploymentProfile,
		DeploymentProfileSrc: cfg.DeploymentProfileSource,
		StorageMode:          cfg.StorageMode,
		StorageBackend:       cfg.StorageBackend,
		ImportAllowedDirs:    cfg.ImportAllowedDirs,
	}, capabilities.RuntimeProbeState{})
	return func(key string) bool {
		state, ok := caps.Features[key]
		return ok && state.Configured
	}
}

// geodataSegmentBuildRetry is the wait after a failed recording of the
// segment build capability.
const geodataSegmentBuildRetry = time.Minute

// geodataSegmentBuildSignOff bounds the sign-off at shutdown.
const geodataSegmentBuildSignOff = 5 * time.Second

// segmentBuildRecorder records and drops the segment build capability of
// this worker (geodata.RecordSegmentBuild, geodata.ForgetSegmentBuild).
type segmentBuildRecorder struct {
	record func(ctx context.Context, available bool) error
	forget func(ctx context.Context) error
}

// newSegmentBuildRecorder records for worker workerID on this host into db.
func newSegmentBuildRecorder(db geodata.DB, workerID string) segmentBuildRecorder {
	host, _ := os.Hostname()
	return segmentBuildRecorder{
		record: func(ctx context.Context, available bool) error {
			return geodata.RecordSegmentBuild(ctx, db, workerID, host, available)
		},
		forget: func(ctx context.Context) error { return geodata.ForgetSegmentBuild(ctx, db, workerID) },
	}
}

// recordGeodataSegmentBuild records whether this process, a task worker
// that runs the geodata work, can build segments: every process answers
// the offered segment modes from the records of all geodata workers
// instead of its own configuration. A failure is retried until it succeeds
// or ctx ends. Once recorded it waits for ctx to end (the orderly shutdown)
// and then drops its record, so that a restart with another configuration
// counts at once; a process that dies keeps its record until it ages out.
func recordGeodataSegmentBuild(ctx context.Context, r segmentBuildRecorder, configured func(string) bool, retry time.Duration) {
	available := configured(capabilities.KeyBRouterSegmentBuild)
	for {
		err := r.record(ctx, available)
		if err == nil {
			slog.Info("geodata: segment build capability recorded", "available", available)
			break
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("geodata: recording the segment build capability failed", "error", err, "retry_in", retry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), geodataSegmentBuildSignOff)
	defer cancel()
	if err := r.forget(sctx); err != nil {
		slog.Warn("geodata: dropping the segment build capability at shutdown failed", "error", err)
	}
}

// legacyResumeHooks forwards the reaper's resume hooks to the functions
// installed once the handler exists. The engine is built right after the
// migrations (its worker row must exist before any job row is written), the
// handler much later; the reaper calls the hooks only after Engine.Start,
// which runs after install.
type legacyResumeHooks struct {
	resumable func(tasks.LegacyJob) bool
	canResume func(context.Context, tasks.LegacyJob) error
	resume    func(tasks.LegacyJob)
}

// hooks returns the engine hooks of the server process: the notifications
// of failed system runs and of ended user runs, the owner check at the
// claim of a user schedule (an inactive or deleted account runs nothing),
// and the forwarded resume hooks.
func (l *legacyResumeHooks) hooks() tasks.Hooks {
	return tasks.Hooks{
		NotifySystemFailure: tasks.NotifyAdminsOfSystemFailure,
		NotifyUserRun:       notifyUserRunOwner,
		UserPermitted:       tasks.OwnerActive,
		Resumable: func(j tasks.LegacyJob) bool {
			return l.resumable != nil && l.resumable(j)
		},
		CanResume: func(ctx context.Context, j tasks.LegacyJob) error {
			if l.canResume == nil {
				return nil
			}
			return l.canResume(ctx, j)
		},
		Resume: func(j tasks.LegacyJob) {
			if l.resume != nil {
				l.resume(j)
			}
		},
	}
}

// notifyUserRunOwner is the production NotifyUserRun hook: the owner of a
// user-scope run gets the completion notification of the run's job type,
// the same notification a finished background job of the user produces.
func notifyUserRunOwner(ctx context.Context, tx pgx.Tx, r tasks.UserRun) error {
	return database.NotifyJobOwner(ctx, tx, r.UserID, r.JobType, nil, r.Failed)
}

// Builtin schedule helpers.

func intervalTiming(d time.Duration) tasks.Timing {
	return tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: int(d / time.Second)}
}

func dailyTiming(hhmm string) tasks.Timing {
	return tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqDaily, Time: hhmm}
}

func weeklyTiming(isoWeekday int, hhmm string) tasks.Timing {
	return tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqWeekly, Weekday: isoWeekday, Time: hhmm}
}

// isoSunday is Sunday in the ISO numbering of task_schedules.cal_weekday.
const isoSunday = 7

// lightMaintenanceMaxRuntime is the time limit of light maintenance runs.
const lightMaintenanceMaxRuntime = 15 * time.Minute

// heavyMaintenanceMaxRuntime is the time limit of maintenance runs whose work
// grows with the library: the storage reconcile walks every file and object,
// the purge deletes the stored files of every user due for deletion.
const heavyMaintenanceMaxRuntime = 6 * time.Hour

// osmIndexRetry is the wait after a skipped or failed index maintenance run.
const osmIndexRetry = 10 * time.Minute

// maintenanceDeps are the bodies and switches of the maintenance tasks.
// A nil body of an optional task leaves the task unregistered.
type maintenanceDeps struct {
	importLogCleanup   func(context.Context) error
	gdprArtifacts      func(context.Context) error
	localTransferFiles func(context.Context) error
	tokenCleanup       func(context.Context) error
	purgeDeletedUsers  func(context.Context) error
	// purgeNeedsLibrary: the purge deletes files of a local store, so only a
	// worker that mounts the library volume may run it.
	purgeNeedsLibrary bool
	// osmIndexes returns *tasks.SkippedError when the run could not start
	// (lock busy, import running, schema not current).
	osmIndexes          func(context.Context) error
	osmIndexMaintenance bool // SKADIA_OSM_INDEX_MAINTENANCE
	jobRetention        func(context.Context) error
	jobRetentionEnabled bool                        // false when both retention values are 0
	shadowfsReconcile   func(context.Context) error // nil without LibraryBasePath
	readinessReconcile  func(context.Context) error // nil without NATS
	readinessInterval   time.Duration
	deviceOrphanCleanup func(context.Context) error
	idempotencyKeys     func(context.Context) error
	agentRateLimits     func(context.Context) error
}

// maintenance task keys.
const (
	taskImportLogStaleCleanup = "maintenance.import_log_stale_cleanup"
	taskGDPRArtifacts         = "maintenance.gdpr_artifacts"
	taskLocalTransferFiles    = "maintenance.local_transfer_files"
	taskTokenCleanup          = "maintenance.token_cleanup"
	taskPurgeDeletedUsers     = "maintenance.purge_deleted_users"
	taskOSMRequiredIndexes    = "maintenance.osm_required_indexes"
	taskJobRetention          = "maintenance.job_retention"
	taskShadowfsReconcile     = "maintenance.shadowfs_reconcile"
	taskReadinessReconcile    = "maintenance.readiness_reconcile"
	taskDeviceOrphanCleanup   = "maintenance.device_orphan_cleanup"
	taskIdempotencyKeys       = "maintenance.idempotency_keys"
	taskAgentRateLimits       = "maintenance.agent_rate_limits"
)

// Reasons shown for maintenance tasks switched off by configuration.
const (
	reasonOSMIndexMaintenanceOff = "SKADIA_OSM_INDEX_MAINTENANCE=off"
	reasonJobRetentionDisabled   = "BACKGROUND_JOB_RETENTION_DAYS=0 and BACKGROUND_JOB_REPORT_RETENTION_DAYS=0"
)

// runOnly adapts a plain body to tasks.Definition.Run.
func runOnly(fn func(context.Context) error) func(context.Context, tasks.RunContext) error {
	return func(ctx context.Context, _ tasks.RunContext) error { return fn(ctx) }
}

// runWithoutLimit adapts a plain body whose duration has no useful bound and
// switches the run's time limit off before the body starts.
func runWithoutLimit(fn func(context.Context) error) func(context.Context, tasks.RunContext) error {
	return func(ctx context.Context, rc tasks.RunContext) error {
		if rc.Reporter != nil {
			rc.Reporter.BeginUnit("", tasks.NoLimit)
		}
		return fn(ctx)
	}
}

// lightClusterTask is a hidden, cluster-wide maintenance task with the
// light-maintenance time limit and a built-in schedule under its own key.
func lightClusterTask(key string, origin dbaccount.WorkOrigin, timing tasks.Timing, runAtStart bool, body func(context.Context) error) tasks.Definition {
	return tasks.Definition{
		Key:        key,
		Work:       origin,
		Scope:      tasks.ScopeSystem,
		Locality:   tasks.Cluster,
		MaxRuntime: lightMaintenanceMaxRuntime,
		Hidden:     true,
		Run:        runOnly(body),
		Builtin:    &tasks.BuiltinSchedule{Key: key, Timing: timing, RunAtStart: runAtStart},
	}
}

// registerMaintenanceTasks registers the maintenance tasks that replace the
// former background loops of the server process.
func registerMaintenanceTasks(register func(tasks.Definition), d maintenanceDeps) {
	jobs := dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Jobs}
	cleanup := dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Cleanup}
	maps := dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps}
	upkeep := dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Upkeep}
	removal := dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Removal}
	register(lightClusterTask(taskImportLogStaleCleanup, jobs, intervalTiming(10*time.Minute), false, d.importLogCleanup))
	register(lightClusterTask(taskGDPRArtifacts, jobs, intervalTiming(5*time.Minute), false, d.gdprArtifacts))

	// Local export and import files live in each instance's temp dir: every
	// instance cleans up its own.
	register(tasks.Definition{
		Key:           taskLocalTransferFiles,
		Work:          jobs,
		Scope:         tasks.ScopeSystem,
		Locality:      tasks.Instance,
		Hidden:        true,
		InstanceEvery: 5 * time.Minute,
		Run:           runOnly(d.localTransferFiles),
	})

	register(lightClusterTask(taskTokenCleanup, cleanup, dailyTiming("03:30"), true, d.tokenCleanup))

	purge := lightClusterTask(taskPurgeDeletedUsers, removal, dailyTiming("03:40"), true, d.purgeDeletedUsers)
	purge.MaxRuntime = heavyMaintenanceMaxRuntime
	if d.purgeNeedsLibrary {
		purge.NeedsVolumes = []string{tasks.VolumeLibrary}
	}
	register(purge)

	// A missing index on the large OSM tables is built concurrently with no
	// statement timeout; on a big import that takes hours. The run therefore
	// has no time limit, as the index build before it had none.
	indexes := lightClusterTask(taskOSMRequiredIndexes, maps, dailyTiming("04:00"), true, d.osmIndexes)
	indexes.Run = runWithoutLimit(d.osmIndexes)
	indexes.BuildCapabilities = []string{capabilities.KeyOSMImport}
	indexes.Retry = []time.Duration{osmIndexRetry}
	if !d.osmIndexMaintenance {
		indexes.Enabled = func() (bool, string) { return false, reasonOSMIndexMaintenanceOff }
		indexes.DisabledCode = "osm_index_maintenance_off"
	}
	register(indexes)

	retention := lightClusterTask(taskJobRetention, jobs, dailyTiming("04:30"), false, d.jobRetention)
	if !d.jobRetentionEnabled {
		retention.Enabled = func() (bool, string) { return false, reasonJobRetentionDisabled }
		retention.DisabledCode = "job_retention_off"
	}
	register(retention)

	if d.shadowfsReconcile != nil {
		reconcile := lightClusterTask(taskShadowfsReconcile, upkeep, dailyTiming("05:00"), true, d.shadowfsReconcile)
		reconcile.MaxRuntime = heavyMaintenanceMaxRuntime
		reconcile.NeedsVolumes = []string{tasks.VolumeLibrary}
		register(reconcile)
	}

	// The readiness reconcile also runs shortly after every start, as the
	// former loop did after its start delay.
	if d.readinessReconcile != nil {
		readiness := lightClusterTask(taskReadinessReconcile, upkeep, intervalTiming(d.readinessInterval), true, d.readinessReconcile)
		readiness.Builtin.TimingFromConfig = true
		register(readiness)
	}

	register(lightClusterTask(taskDeviceOrphanCleanup, upkeep, weeklyTiming(isoSunday, "05:30"), false, d.deviceOrphanCleanup))
	register(lightClusterTask(taskIdempotencyKeys, cleanup, intervalTiming(time.Hour), false, d.idempotencyKeys))
	register(lightClusterTask(taskAgentRateLimits, cleanup, intervalTiming(time.Hour), false, d.agentRateLimits))
}

// taskGarminDue starts the fetches from Garmin that are due.
const taskGarminDue = "garmin.due"

// registerGarminTasks registers the fetch of one account and the timer that
// starts it.
func registerGarminTasks(register func(tasks.Definition), h *handler.Handler) {
	register(h.GarminFetchTaskDefinition())
	jobs := dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Jobs}
	register(lightClusterTask(taskGarminDue, jobs, intervalTiming(5*time.Minute), true, h.StartDueGarminFetches))
}

// validateMaintenanceDeps reports a missing body of an always-registered task
// (a wiring error).
func validateMaintenanceDeps(d maintenanceDeps) error {
	for name, fn := range map[string]func(context.Context) error{
		taskImportLogStaleCleanup: d.importLogCleanup,
		taskGDPRArtifacts:         d.gdprArtifacts,
		taskLocalTransferFiles:    d.localTransferFiles,
		taskTokenCleanup:          d.tokenCleanup,
		taskPurgeDeletedUsers:     d.purgeDeletedUsers,
		taskOSMRequiredIndexes:    d.osmIndexes,
		taskJobRetention:          d.jobRetention,
		taskDeviceOrphanCleanup:   d.deviceOrphanCleanup,
		taskIdempotencyKeys:       d.idempotencyKeys,
		taskAgentRateLimits:       d.agentRateLimits,
	} {
		if fn == nil {
			return fmt.Errorf("maintenance task %s has no body", name)
		}
	}
	if d.readinessReconcile != nil && d.readinessInterval < time.Minute {
		return fmt.Errorf("maintenance task %s: interval %s below one minute", taskReadinessReconcile, d.readinessInterval)
	}
	return nil
}

// installLegacyResumeHooks connects the reaper's resume hooks to the
// handler: resumable orphaned jobs are taken over and restarted through
// their resume functions, every other orphan ends as interrupted.
func installLegacyResumeHooks(l *legacyResumeHooks, h *handler.Handler) {
	l.resumable = h.IsResumableJob
	l.canResume = h.CanResumeJob
	l.resume = h.ResumeJob
}

func registerAgentImportTasks(register func(tasks.Definition), h *handler.Handler) {
	register(h.AgentImportTaskDefinition())
	jobs := dbaccount.WorkOrigin{Source: dbaccount.WorkRow, Purpose: dbaccount.Jobs}
	register(lightClusterTask("agent.due", jobs, intervalTiming(5*time.Minute), true, h.StartDueAgentImports))
}
