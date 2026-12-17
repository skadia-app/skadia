package geodata

import (
	"context"
	"encoding/json"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// DiskPlanner estimates the work an area has to do (the work preview
// restricted to the area as it stands): the run checks the need of the whole
// area (AreaPlan.DiskNeed) before its first step and the need of each
// previewed step (PlanStep.DiskNeed) before it starts.
type DiskPlanner interface {
	DiskPlan(ctx context.Context, a Area) (AreaPlan, error)
}

// TimeLimiter returns the time limit of one area from its estimate
// (tasks.NoLimit = none). The estimate is the area's AreaPlan, or an empty
// one when no DiskPlanner is wired or planning failed.
type TimeLimiter interface {
	TimeLimit(p AreaPlan) time.Duration
}

// InventoryScanner updates the geo_artifacts rows of the given kinds inside
// the area's bbox from the files on disk (finalize).
type InventoryScanner interface {
	ScanArea(ctx context.Context, a Area, kinds []CellKind) error
}

// ReconcileConfig wires a Reconciler. DB and Steps are required.
type ReconcileConfig struct {
	DB    DB
	Steps StepRunner
	// DiskPlanner provides the estimate of an area, computed once when the
	// area starts; nil skips the checks before the area and its steps (the
	// disk guard still applies).
	DiskPlanner DiskPlanner
	// TimeLimiter provides the time limit per area from its estimate; nil
	// uses the task's MaxRuntime.
	TimeLimiter TimeLimiter
	// Inventory is the finalize scan; nil skips it.
	Inventory InventoryScanner
	// CheckDisk defaults to tasks.CheckDisk.
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// WindowOpen defaults to tasks.WindowOpen.
	WindowOpen func() bool
	// RequestRun requests a further run of geodata.reconcile; defaults to
	// tasks.RequestRun of the built-in schedule.
	RequestRun func(ctx context.Context, mode tasks.RequestMode) error
	// VersionChanged is called after a run bumped geodata.version; defaults
	// to capabilities.InvalidateCache.
	VersionChanged func(ctx context.Context, version int64)
	// RefreshSourceURLs brings the stored download and update URLs of the
	// sources in line with the catalogue at every run start, before any
	// step reads them; it returns the rows changed. nil: none. A failure is
	// logged and the run goes on with the stored URLs.
	RefreshSourceURLs func(ctx context.Context, q Querier) (int, error)
	// Phases run after the areas, in order, also when no area was eligible;
	// a phase made with LastPhase (the landmark phase) runs after all the
	// others, wherever it stands. A stopped run skips them.
	Phases []RunPhase
	// Policy returns the derived data policy; the run reads it once at its
	// start, decides the has-work rules on it and hands it to every step
	// (StepInput.Policy). nil: manual, download.
	Policy func() Policy
	// Versions is the environment of the input versions the run compares
	// the stored cells with (its Mode follows the run's policy).
	Versions VersionEnv
	// InventoryPass records every data directory at the start of each run,
	// before the areas, so that the run and the storage view see the files
	// as they are; nil skips it. A failure is logged.
	InventoryPass *InventoryPass
	// EmitEvent emits a scheduler event (tasks.EmitEvent). After the grid
	// pass (and before the run phases), the run emits EventChanged once with
	// the bboxes of the areas whose OSM rows changed (osmChanges.areaEnded),
	// also when it failed or was stopped in order; nil emits nothing. A
	// failure is logged and does not fail the run.
	EmitEvent func(ctx context.Context, key string, payload json.RawMessage) error
	// FirstRunChecks are the checks of features other tasks serve that
	// NotifyRequestedAreasReady applies at the end of every run, so that a
	// requester learns that the approved area finished its first run only
	// when all of its features settled. nil: reconcile work only.
	FirstRunChecks []FirstRunCheck
}

// NewReconcileConfig returns the configuration of the apply run with the
// three estimate and inventory hooks over the work preview: NewDiskPlanner(env),
// NewTimeLimiter(settings) and NewInventoryScanner(db, env.Volumes.Dirs). The
// disk check is env.CheckDisk, the policy and the version environment are
// those of the preview (env.Policy, env.Versions), and the source URLs follow
// the catalogue at every run start (RefreshSourceURLs); the other hooks keep
// their defaults. env.DB defaults to db.
func NewReconcileConfig(db DB, steps StepRunner, env PlanEnv, settings tasks.SettingsSource) ReconcileConfig {
	if env.DB == nil {
		env.DB = db
	}
	return ReconcileConfig{
		DB: db, Steps: steps,
		DiskPlanner: NewDiskPlanner(env), TimeLimiter: NewTimeLimiter(settings),
		Inventory:         NewInventoryScanner(db, env.Volumes.Dirs),
		CheckDisk:         env.CheckDisk,
		RefreshSourceURLs: RefreshSourceURLs,
		Policy:            env.policy,
		Versions:          env.versionEnv(Policy{}),
	}
}

var (
	_ DiskPlanner      = PreviewPlanner{}
	_ TimeLimiter      = SettingsTimeLimiter{}
	_ InventoryScanner = AreaInventory{}
)

// NewReconciler returns a reconciler; missing hooks get their defaults.
func NewReconciler(cfg ReconcileConfig) *Reconciler {
	if cfg.CheckDisk == nil {
		cfg.CheckDisk = tasks.CheckDisk
	}
	if cfg.WindowOpen == nil {
		cfg.WindowOpen = tasks.WindowOpen
	}
	if cfg.RequestRun == nil {
		cfg.RequestRun = requestReconcile
	}
	if cfg.VersionChanged == nil {
		cfg.VersionChanged = func(context.Context, int64) { capabilities.InvalidateCache() }
	}
	if cfg.Policy == nil {
		cfg.Policy = func() Policy { return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload} }
	}
	return &Reconciler{cfg: cfg}
}

// requestReconcile requests a run of geodata.reconcile through its built-in
// schedule (tasks.RequestRun): the default RequestRun hook.
func requestReconcile(ctx context.Context, mode tasks.RequestMode) error {
	_, err := tasks.RequestRun(ctx, ReconcileKey, mode)
	return err
}
