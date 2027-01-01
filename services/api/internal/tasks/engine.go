package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// ParseWorkerMode parses SKADIA_TASK_WORKER: "all" (default, also empty) or
// "none". It returns whether the instance runs cluster tasks.
func ParseWorkerMode(v string) (bool, error) {
	switch strings.TrimSpace(strings.ToLower(v)) {
	case "", "all":
		return true, nil
	case "none":
		return false, nil
	}
	return false, fmt.Errorf("SKADIA_TASK_WORKER must be 'all' or 'none', got %q", v)
}

// ParseVolumes parses SKADIA_TASK_VOLUMES, a comma list of volume names.
// Empty means all volumes; a list of only commas and blanks is rejected, as
// it would silently exclude the instance from every volume job.
func ParseVolumes(v string) ([]string, error) {
	if strings.TrimSpace(v) == "" {
		return slices.Clone(AllVolumes), nil
	}
	var out []string
	for part := range strings.SplitSeq(v, ",") {
		name := strings.TrimSpace(strings.ToLower(part))
		if name == "" {
			continue
		}
		if !slices.Contains(AllVolumes, name) {
			return nil, fmt.Errorf("SKADIA_TASK_VOLUMES: unknown volume %q (known: %s)", name, strings.Join(AllVolumes, ", "))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("SKADIA_TASK_VOLUMES: %q names no volume (leave it empty for all volumes)", v)
	}
	return out, nil
}

// Spawner starts tracked background goroutines; the shutdown package's
// default manager is used when Config.Spawner is nil.
type Spawner interface {
	Go(id string, fn func(ctx context.Context))
	IsClosed() bool
}

type defaultSpawner struct{}

func (defaultSpawner) Go(id string, fn func(ctx context.Context)) { shutdown.Go(id, fn) }
func (defaultSpawner) IsClosed() bool                             { return shutdown.IsClosed() }

// EngineTiming holds the engine's intervals; zero fields take the defaults
// of §4.4/§4.7. Tests shorten them.
type EngineTiming struct {
	Heartbeat       time.Duration // 15 s
	Claim           time.Duration // 30 s
	ClaimJitter     time.Duration // 5 s
	Reaper          time.Duration // 60 s
	DiskGuard       time.Duration // 30 s
	Lease           time.Duration // 90 s: a worker is alive while its heartbeat is younger
	FenceAfter      time.Duration // 60 s without a successful heartbeat
	PeerWindow      time.Duration // 10 min: peers counted for self-fencing
	TakeoverAfter   time.Duration // 180 s before resumable jobs are taken over
	WorkerRetention time.Duration // 24 h: dead worker rows are deleted after
	StartJitter     time.Duration // 2 min: RunAtStart jitter
	StartRecent     time.Duration // 10 min: RunAtStart skipped when the last run is younger
	ProgressEvery   time.Duration // 1 s: progress write throttle
	StatementTO     time.Duration // StatementTimeout: timeout of single engine statements
	VolumeProbe     time.Duration // 1 min: retry of a failed volume write probe
	// ReapSettle is how long the reaper waits after this worker's
	// heartbeat (re)started before it judges other workers: default
	// Heartbeat + StatementTO + 0.5 s; negative = no wait (tests).
	ReapSettle time.Duration
}

// StatementTimeout limits a single statement that keeps the state of a job,
// including the wait for a free connection. Such a statement does not end
// with the job, so without a limit a full pool would hold the job up.
const StatementTimeout = 15 * time.Second

func (t *EngineTiming) applyDefaults() {
	def := func(p *time.Duration, d time.Duration) {
		if *p <= 0 {
			*p = d
		}
	}
	def(&t.Heartbeat, 15*time.Second)
	def(&t.Claim, 30*time.Second)
	if t.ClaimJitter < 0 {
		t.ClaimJitter = 0
	} else if t.ClaimJitter == 0 {
		t.ClaimJitter = 5 * time.Second
	}
	def(&t.Reaper, 60*time.Second)
	def(&t.DiskGuard, 30*time.Second)
	def(&t.Lease, DefaultLease)
	def(&t.FenceAfter, 60*time.Second)
	def(&t.PeerWindow, 10*time.Minute)
	def(&t.TakeoverAfter, 180*time.Second)
	def(&t.WorkerRetention, 24*time.Hour)
	if t.StartJitter < 0 {
		t.StartJitter = 0
	} else if t.StartJitter == 0 {
		t.StartJitter = 2 * time.Minute
	}
	def(&t.StartRecent, 10*time.Minute)
	def(&t.ProgressEvery, time.Second)
	def(&t.StatementTO, StatementTimeout)
	def(&t.VolumeProbe, time.Minute)
	// A peer's heartbeat attempt that started while the database was
	// unreachable can take up to StatementTO to fail, and the peer then
	// sleeps one Heartbeat before it tries again.
	if t.ReapSettle < 0 {
		t.ReapSettle = 0
	} else if t.ReapSettle == 0 {
		t.ReapSettle = t.Heartbeat + t.StatementTO + reapDueSlack
	}
}

// Config configures an Engine.
type Config struct {
	// WorkerID identifies this process; empty = random UUID.
	WorkerID string
	// Hostname is shown in the workers list; empty = os.Hostname().
	Hostname string
	// RunsTasks is false for SKADIA_TASK_WORKER=none (ParseWorkerMode).
	RunsTasks bool
	// Volumes this instance mounts read-write (ParseVolumes).
	Volumes []string
	// VolumeProbes are the write probes of volumes a task worker lists only
	// while it can write them. RegisterWorker runs the probe of every listed
	// volume that has one; a volume whose probe fails is left out of the
	// worker's list (task_workers.volumes and the claim) and probed again
	// every EngineTiming.VolumeProbe until a probe succeeds. Instances that
	// run no cluster tasks probe nothing.
	VolumeProbes map[string]VolumeProbe
	// VolumeDirs resolves volume names to directories for CheckDisk and the disk guard.
	VolumeDirs map[string]string
	// DatabaseURL is used for the dedicated heartbeat connection.
	DatabaseURL string
	Accounts    *dbaccount.Switch
	// Catalog nil = the default catalogue (Register).
	Catalog *Catalog
	// Settings reads the tasks.* settings; *settings.SettingsStore. It must
	// also implement SettingsWriter for PutSettings.
	Settings SettingsSource
	// CapabilityConfigured reports whether a build capability is configured
	// on this worker; nil = every capability counts as configured.
	CapabilityConfigured func(key string) bool
	// LegacyGeodataJobTypes are job types of handler-started jobs that hold
	// the geodata resource; nil = database.LegacyGeodataJobTypes.
	LegacyGeodataJobTypes []string
	// Spawner nil = the shutdown package's default manager.
	Spawner Spawner
	// Metrics nil = observability.DefaultTaskMetrics().
	Metrics *observability.TaskMetrics
	// FSProbe nil = statfs.
	FSProbe FSProbe
	Timing  EngineTiming
	// Now is the local clock for unit timeouts and fencing; nil = time.Now.
	Now func() time.Time

	// manualHeartbeat keeps RegisterWorker from starting the heartbeat and
	// fencing loops (tests drive heartbeatOnce themselves).
	manualHeartbeat bool
}

// VolumeProbe checks that this instance can write a volume (Config.VolumeProbes).
type VolumeProbe struct {
	// Probe writes to the volume and removes what it wrote. It runs with a
	// timeout of volumeProbeTimeout.
	Probe func(ctx context.Context) error
	// Record stores the outcome for the other instances. It runs inside the
	// transaction that writes this worker's volume list, in a savepoint: err
	// is the failed probe's error, or nil after a success. A failure is
	// logged and rolled back to the savepoint. Optional.
	Record func(ctx context.Context, tx pgx.Tx, workerID string, err error) error
}

// volumeProbeTimeout bounds one volume write probe, so an unreachable store
// delays the start of the instance by at most this long.
const volumeProbeTimeout = 30 * time.Second

// LegacyJob is a running background_jobs row without task_key, as seen by
// the reaper.
type LegacyJob struct {
	ID        string
	UserID    string
	JobType   string
	StartedAt time.Time
	Metadata  []byte
}

// SystemFailure describes the final failure of a system-scope run.
type SystemFailure struct {
	JobID     string
	TaskKey   string
	JobType   string
	ErrorText string
}

// UserRun describes the end of a user-scope run its owner is told about.
type UserRun struct {
	JobID   string
	UserID  string
	TaskKey string
	JobType string
	Failed  bool // final failure; false = completed
}

// Hooks are injected by main.go.
type Hooks struct {
	// NotifySystemFailure runs inside the completion transaction on the
	// final failure of a system run (not for admin cancellations, retries or
	// shutdowns). An error rolls the completion back and is retried by the
	// caller only through the reaper, so implementations should not fail
	// for best-effort reasons.
	NotifySystemFailure func(ctx context.Context, tx pgx.Tx, f SystemFailure) error
	// NotifyUserRun runs inside the completion transaction when a user-scope
	// run ends in a way its owner is told about: a success, unless an event
	// started the run without the owner asking, and a final failure (not a
	// cancellation, a retry, a skip or a shutdown, and not a failure the
	// task reported as NotifiedError). It runs in a savepoint: an error is
	// logged and rolled back without rolling back the completion.
	NotifyUserRun func(ctx context.Context, tx pgx.Tx, r UserRun) error
	// Resumable reports whether an orphaned legacy job may be resumed
	// (type list, age limit, capabilities). nil = none.
	Resumable func(job LegacyJob) bool
	// CanResume says whether this worker may take over a job that Resumable
	// accepts; nil = always. An error leaves the row for another worker or a
	// later pass, as an error of Definition.VolumesFn leaves a schedule due:
	// ErrNotThisWorker without a warning.
	CanResume func(ctx context.Context, job LegacyJob) error
	// Resume starts the resume function of a job the reaper has taken over,
	// through GoJob. Called after the takeover committed.
	Resume func(job LegacyJob)
	// UserPermitted reports whether the owner of a user-scope schedule may
	// still run def. nil = permitted.
	UserPermitted func(ctx context.Context, tx pgx.Tx, userID string, def *Definition) (bool, error)
}

// NotifyAdminsOfSystemFailure is the production NotifySystemFailure hook:
// one job_error notification per active admin, deduplicated per job type.
func NotifyAdminsOfSystemFailure(ctx context.Context, tx pgx.Tx, f SystemFailure) error {
	return database.NotifyAdminsOfSystemJobFailure(ctx, tx, f.JobType, nil, f.ErrorText)
}

// Engine runs the catalogue for one API process.
type Engine struct {
	pool    *pgxpool.Pool
	cfg     Config
	cat     *Catalog
	hooks   Hooks
	disk    *DiskChecker
	metrics *observability.TaskMetrics
	spawner Spawner
	now     func() time.Time
	t       EngineTiming

	mu          sync.Mutex
	jobs        map[string]*localJob
	prevMissing map[string]bool

	// volMu guards the volumes this worker lists now (Config.Volumes
	// without those whose write probe failed) and the failed ones awaiting
	// their next probe.
	volMu     sync.RWMutex
	volumes   []string
	probeWait []string

	registered atomic.Bool
	started    atomic.Bool
	closing    atomic.Bool
	fenced     atomic.Bool
	peersKnown atomic.Bool
	lastHB     atomic.Int64 // unix nanos (local clock) at which the last successful heartbeat was sent
	// hbSince is the sending time (unix nanos, local clock) of the first
	// heartbeat of the current run of successful ones; 0 after a failure.
	hbSince   atomic.Int64
	hbStarted atomic.Bool
	// clockOffset is the database clock minus the local clock in
	// nanoseconds, measured at every heartbeat (dbNow).
	clockOffset atomic.Int64

	claimMu sync.Mutex
	pokeCh  chan struct{}

	loopsCtx    context.Context
	loopsCancel context.CancelCauseFunc
	hbCtx       context.Context
	hbCancel    context.CancelFunc
	loopsWG     sync.WaitGroup
	hbWG        sync.WaitGroup

	hbMu   sync.Mutex
	hbConn *pgx.Conn
	// hbFault makes every heartbeat statement fail, on the heartbeat
	// connection and through the pool (tests).
	hbFault atomic.Bool

	instMu        sync.Mutex
	instFailRowAt map[string]time.Time

	// skipRegionReset disables the importing → failed reset of the reaper
	// (tests share the database with other packages).
	skipRegionReset bool
}

// New builds an engine. It does not touch the database.
func New(pool *pgxpool.Pool, cfg Config, hooks Hooks) (*Engine, error) {
	if pool == nil {
		return nil, errors.New("tasks: nil pool")
	}
	if cfg.WorkerID == "" {
		cfg.WorkerID = uuid.NewString()
	}
	if len(database.WorkerApplicationName(cfg.WorkerID)) > 63 {
		return nil, fmt.Errorf("tasks: worker id %q too long for application_name", cfg.WorkerID)
	}
	if cfg.Hostname == "" {
		cfg.Hostname, _ = os.Hostname()
	}
	for _, v := range cfg.Volumes {
		if !slices.Contains(AllVolumes, v) {
			return nil, fmt.Errorf("tasks: unknown volume %q", v)
		}
	}
	for v, p := range cfg.VolumeProbes {
		if !slices.Contains(AllVolumes, v) {
			return nil, fmt.Errorf("tasks: probe of unknown volume %q", v)
		}
		if p.Probe == nil {
			return nil, fmt.Errorf("tasks: probe of volume %q has no Probe function", v)
		}
	}
	if cfg.Catalog == nil {
		cfg.Catalog = defaultCatalog
	}
	if cfg.Spawner == nil {
		cfg.Spawner = defaultSpawner{}
	}
	if cfg.Metrics == nil {
		cfg.Metrics = observability.DefaultTaskMetrics()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.Timing.applyDefaults()
	loopsCtx, loopsCancel := context.WithCancelCause(dbaccount.System(context.Background(), dbaccount.Jobs))
	hbCtx, hbCancel := context.WithCancel(context.Background())
	e := &Engine{
		pool:          pool,
		cfg:           cfg,
		cat:           cfg.Catalog,
		hooks:         hooks,
		disk:          NewDiskChecker(cfg.VolumeDirs, cfg.Settings, cfg.FSProbe),
		metrics:       cfg.Metrics,
		spawner:       cfg.Spawner,
		now:           cfg.Now,
		t:             cfg.Timing,
		jobs:          map[string]*localJob{},
		prevMissing:   map[string]bool{},
		pokeCh:        make(chan struct{}, 1),
		loopsCtx:      loopsCtx,
		loopsCancel:   loopsCancel,
		hbCtx:         hbCtx,
		hbCancel:      hbCancel,
		instFailRowAt: map[string]time.Time{},
		volumes:       slices.Clone(cfg.Volumes),
	}
	return e, nil
}

// WorkerID returns this process's worker id (stamped on its job rows).
func (e *Engine) WorkerID() string { return e.cfg.WorkerID }

// ApplicationName is the PostgreSQL application_name of this worker's sessions.
func (e *Engine) ApplicationName() string { return ApplicationName(e.cfg.WorkerID) }

// ApplicationName returns the application_name of the worker's sessions
// (database.WorkerApplicationName).
func ApplicationName(workerID string) string { return database.WorkerApplicationName(workerID) }

// RunsTasks reports whether this instance claims cluster tasks.
func (e *Engine) RunsTasks() bool { return e.cfg.RunsTasks }

// Catalog returns the engine's catalogue.
func (e *Engine) Catalog() *Catalog { return e.cat }

// DefaultLease is how long a worker counts as alive after its last
// heartbeat (EngineTiming.Lease default). Code outside the engine that
// judges task_workers rows uses the same value.
const DefaultLease = database.WorkerAliveLease

// RegisterWorker runs the volume write probes (Config.VolumeProbes),
// inserts this process's task_workers row with the volumes that passed and
// starts the heartbeat at once, so the row stays alive through the rest of
// the startup. The outcomes of the probes are recorded in the same
// transaction as the row. main.go calls it synchronously after the
// migrations and before the HTTP listener starts or any job row can be
// inserted. When the startup fails after it, Deregister removes the row
// again.
func (e *Engine) RegisterWorker(ctx context.Context) error {
	probes := e.probeVolumes(ctx)
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	vols := e.currentVolumes()
	if vols == nil {
		vols = []string{}
	}
	sent := e.now()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("tasks: register worker: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var dbNow time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (worker_id) DO UPDATE
		   SET heartbeat_at = now(), runs_tasks = EXCLUDED.runs_tasks, volumes = EXCLUDED.volumes
		RETURNING now()`,
		e.cfg.WorkerID, e.cfg.Hostname, e.cfg.RunsTasks, vols).Scan(&dbNow)
	if err != nil {
		return fmt.Errorf("tasks: register worker: %w", err)
	}
	received := e.now()
	for _, p := range probes {
		e.recordProbe(ctx, tx, p.volume, p.err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("tasks: register worker: %w", err)
	}
	e.noteHeartbeat(sent, received, dbNow)
	e.hbSince.CompareAndSwap(0, sent.UnixNano())
	e.registered.Store(true)
	if !e.cfg.manualHeartbeat && e.hbStarted.CompareAndSwap(false, true) {
		e.hbWG.Go(e.heartbeatLoop)
		e.hbWG.Go(e.fenceLoop)
	}
	return nil
}

// Deregister undoes RegisterWorker when the startup fails after it: it
// stops the heartbeat and every loop and deletes the own task_workers row,
// so peers do not count a worker that never ran. It is FinishShutdown with
// nothing to drain.
func (e *Engine) Deregister(ctx context.Context) {
	e.FinishShutdown(ctx, true)
}

// Start seeds the built-in schedules and starts the loops: reaper (first
// pass now), claim (task workers only) and the instance-local tasks. The
// heartbeat already runs since RegisterWorker, which must have succeeded.
func (e *Engine) Start(ctx context.Context) error {
	if !e.registered.Load() {
		return errors.New("tasks: Start before RegisterWorker")
	}
	if e.closing.Load() {
		return errors.New("tasks: Start after shutdown")
	}
	if !e.started.CompareAndSwap(false, true) {
		return errors.New("tasks: engine already started")
	}
	if err := e.seedBuiltins(dbaccount.System(ctx, dbaccount.Jobs)); err != nil {
		slog.Warn("tasks: seeding built-in schedules failed", "error", err)
	}
	e.loopsWG.Go(e.reaperLoop)
	if e.cfg.RunsTasks {
		e.loopsWG.Go(e.claimLoop)
		if e.probesWaiting() {
			e.loopsWG.Go(e.volumeProbeLoop)
		}
	}
	for _, def := range e.cat.All() {
		if def.Locality == Instance {
			e.loopsWG.Go(func() { e.instanceLoop(def) })
		}
	}
	slog.Info("tasks: engine started", "worker_id", e.cfg.WorkerID, "runs_tasks", e.cfg.RunsTasks, "volumes", e.currentVolumes())
	return nil
}

// Poke runs a claim pass on this instance now (no-op when closing or not a
// task worker).
func (e *Engine) Poke() {
	if e.closing.Load() || !e.cfg.RunsTasks {
		return
	}
	select {
	case e.pokeCh <- struct{}{}:
	default:
	}
}

// WindowOpen reports whether the maintenance window is open now (always
// true when it is disabled).
func (e *Engine) WindowOpen() bool {
	_, loc := EffectiveTimezone(e.cfg.Settings)
	return WindowOpenAt(effectiveWindow(e.cfg.Settings), loc, e.dbNow())
}

// currentVolumes returns the volumes this worker lists now.
func (e *Engine) currentVolumes() []string {
	e.volMu.RLock()
	defer e.volMu.RUnlock()
	return slices.Clone(e.volumes)
}

// hasVolume reports whether this worker lists volume now.
func (e *Engine) hasVolume(volume string) bool {
	e.volMu.RLock()
	defer e.volMu.RUnlock()
	return slices.Contains(e.volumes, volume)
}

// probesWaiting reports whether a failed volume probe awaits its retry.
func (e *Engine) probesWaiting() bool {
	e.volMu.RLock()
	defer e.volMu.RUnlock()
	return len(e.probeWait) > 0
}

// probeOutcome is the result of one volume write probe.
type probeOutcome struct {
	volume string
	err    error
}

// probeVolumes runs the write probe of every configured volume that has one
// (task workers only) and sets the volumes this worker lists: the
// configured ones, in their order, without those whose probe failed.
func (e *Engine) probeVolumes(ctx context.Context) []probeOutcome {
	var out []probeOutcome
	vols := make([]string, 0, len(e.cfg.Volumes))
	var wait []string
	for _, v := range e.cfg.Volumes {
		p, ok := e.cfg.VolumeProbes[v]
		if !ok || !e.cfg.RunsTasks {
			vols = append(vols, v)
			continue
		}
		err := runVolumeProbe(ctx, p)
		out = append(out, probeOutcome{volume: v, err: err})
		if err != nil {
			slog.Warn("tasks: volume write probe failed; this worker leaves the volume out until a later probe succeeds",
				"volume", v, "error", err, "retry_every", e.t.VolumeProbe)
			wait = append(wait, v)
			continue
		}
		vols = append(vols, v)
	}
	e.volMu.Lock()
	e.volumes = vols
	e.probeWait = wait
	e.volMu.Unlock()
	return out
}

func runVolumeProbe(ctx context.Context, p VolumeProbe) error {
	pctx, cancel := context.WithTimeout(ctx, volumeProbeTimeout)
	defer cancel()
	return p.Probe(pctx)
}

// recordProbe calls the Record hook of volume's probe in a savepoint of tx.
func (e *Engine) recordProbe(ctx context.Context, tx pgx.Tx, volume string, probeErr error) {
	rec := e.cfg.VolumeProbes[volume].Record
	if rec == nil {
		return
	}
	sp, err := tx.Begin(ctx)
	if err == nil {
		if err = rec(ctx, sp, e.cfg.WorkerID, probeErr); err == nil {
			err = sp.Commit(ctx)
		} else {
			_ = sp.Rollback(ctx)
		}
	}
	if err != nil {
		slog.Warn("tasks: recording a volume write probe failed", "volume", volume, "error", err)
	}
}

// volumeProbeLoop probes the volumes whose write probe failed again every
// EngineTiming.VolumeProbe until each one succeeded.
func (e *Engine) volumeProbeLoop() {
	ctx := e.loopsCtx
	for e.probesWaiting() {
		if !sleepCtx(ctx, e.t.VolumeProbe) {
			return
		}
		e.retryVolumeProbes(ctx)
	}
}

// retryVolumeProbes probes every waiting volume once and lists those whose
// probe succeeds.
func (e *Engine) retryVolumeProbes(ctx context.Context) {
	e.volMu.RLock()
	wait := slices.Clone(e.probeWait)
	e.volMu.RUnlock()
	for _, v := range wait {
		if ctx.Err() != nil || e.closing.Load() {
			return
		}
		if err := runVolumeProbe(ctx, e.cfg.VolumeProbes[v]); err != nil {
			slog.Debug("tasks: volume write probe still failing", "volume", v, "error", err)
			continue
		}
		if err := e.listVolume(ctx, v); err != nil {
			if ctx.Err() == nil {
				slog.Warn("tasks: listing a volume after its write probe succeeded failed; retrying", "volume", v, "error", err)
			}
			continue
		}
		slog.Info("tasks: volume write probe succeeded; this worker lists the volume", "volume", v)
	}
}

// listVolume adds volume to this worker's list: first in task_workers,
// together with the probe's recorded success, then locally.
func (e *Engine) listVolume(ctx context.Context, volume string) error {
	e.volMu.RLock()
	vols := make([]string, 0, len(e.cfg.Volumes))
	for _, v := range e.cfg.Volumes {
		if v == volume || slices.Contains(e.volumes, v) {
			vols = append(vols, v)
		}
	}
	e.volMu.RUnlock()
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	tx, err := e.pool.Begin(sctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(sctx)) }()
	if _, err := tx.Exec(sctx, `UPDATE task_workers SET volumes = $2 WHERE worker_id = $1`, e.cfg.WorkerID, vols); err != nil {
		return err
	}
	e.recordProbe(sctx, tx, volume, nil)
	if err := tx.Commit(sctx); err != nil {
		return err
	}
	e.volMu.Lock()
	e.volumes = vols
	e.probeWait = slices.DeleteFunc(e.probeWait, func(v string) bool { return v == volume })
	e.volMu.Unlock()
	return nil
}

// noteHeartbeat records a successful heartbeat sent at sent (local clock)
// and answered at received, whose statement saw dbNow. lastHB is the
// sending time: the database stamped heartbeat_at no earlier, so the local
// fencing clock never runs behind the lease peers judge by.
func (e *Engine) noteHeartbeat(sent, received, dbNow time.Time) {
	e.lastHB.Store(sent.UnixNano())
	if !dbNow.IsZero() {
		mid := sent.Add(received.Sub(sent) / 2)
		e.clockOffset.Store(int64(dbNow.Sub(mid)))
	}
}

// dbNow estimates the database clock from the local one, so decisions a run
// makes agree with those the claim made on the database clock.
func (e *Engine) dbNow() time.Time {
	return e.now().Add(time.Duration(e.clockOffset.Load()))
}

// CheckDisk checks need against the free space of this instance's volumes.
func (e *Engine) CheckDisk(ctx context.Context, need DiskNeed) DiskCheck {
	return e.disk.Check(ctx, need)
}

func (e *Engine) stmtCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, e.t.StatementTO)
}

func (e *Engine) leaseSeconds() float64 { return e.t.Lease.Seconds() }

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func jitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(max)))
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// ---------------------------------------------------------------------------
// Package-level default engine, used by code that cannot receive the engine
// (tasks.GoJob, tasks.RequestRun, tasks.WindowOpen, tasks.CheckDisk).
// ---------------------------------------------------------------------------

var defaultEngine atomic.Pointer[Engine]

// SetDefault installs e as the engine behind the package-level functions.
func SetDefault(e *Engine) { defaultEngine.Store(e) }

// Default returns the installed engine or nil.
func Default() *Engine { return defaultEngine.Load() }

// ErrNoEngine is returned by package-level functions before SetDefault.
var ErrNoEngine = errors.New("tasks: no engine installed")

// GoJob runs fn for a legacy job row through the default engine's local job
// set (cancellable, ownership-checked). Without an engine it falls back to
// shutdown.Go.
func GoJob(jobID string, fn func(ctx context.Context)) {
	GoJobContext(context.Background(), jobID, fn)
}

// GoJobContext keeps the initiating identity with or without a local engine.
// Only the worker controls cancellation after registration.
func GoJobContext(parent context.Context, jobID string, fn func(context.Context)) {
	if e := defaultEngine.Load(); e != nil {
		e.GoJob(jobID, func(worker context.Context) { fn(dbaccount.InheritWork(worker, parent)) })
		return
	}
	dbaccount.GoManaged(parent, jobID, fn)
}

// RequestRun requests a run of the built-in schedule builtinKey through the
// default engine (§4.5).
func RequestRun(ctx context.Context, builtinKey string, mode RequestMode) (RequestResult, error) {
	e := defaultEngine.Load()
	if e == nil {
		return RequestResult{}, ErrNoEngine
	}
	return e.RequestRun(ctx, builtinKey, mode)
}

// WindowOpen reports whether the maintenance window is open (true without
// an engine).
func WindowOpen() bool {
	if e := defaultEngine.Load(); e != nil {
		return e.WindowOpen()
	}
	return true
}

// CheckDisk checks need through the default engine.
func CheckDisk(ctx context.Context, need DiskNeed) DiskCheck {
	if e := defaultEngine.Load(); e != nil {
		return e.CheckDisk(ctx, need)
	}
	return DiskCheck{OK: false, Errors: []string{ErrNoEngine.Error()}}
}

// Poke runs a claim pass of the default engine now.
func Poke() {
	if e := defaultEngine.Load(); e != nil {
		e.Poke()
	}
}
