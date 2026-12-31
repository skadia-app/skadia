package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// replicationProber answers plans with the current sequence of a source's
// replication feed (one small state request).
type replicationProber struct{ client *httpfetch.Client }

func (p replicationProber) CurrentSequence(ctx context.Context, replicationURL string) (int64, error) {
	st, err := osm.FetchReplicationState(ctx, p.client, replicationURL)
	if err != nil {
		return 0, err
	}
	return int64(st.Sequence), nil
}

// geodataDeps are the parts of the server the geodata wiring connects.
type geodataDeps struct {
	cfg      *config.Config
	db       *database.DB
	settings *settings.SettingsStore
	demSvc   *dem.Service
	// graphMgr builds and serves routing tiles; nil when the deployment
	// profile has no tiled routing.
	graphMgr       *routing.GraphManager
	tileDir        string
	tileCacheBytes int64
	// coverage is the coverage grid handle; nil when the deployment profile
	// has no coverage. pngCache caches rendered coverage tiles.
	coverage *coverage.Reloadable
	pngCache *coverage.PNGCache
	// offlineStore is the process's offline map store (the one the API
	// serves from).
	offlineStore offlinemap.Store
	// offlineLegacy reports the valid legacy archive in TILES_DIR, checked
	// at most every few seconds (the router's check, offlinemap.Server.Legacy);
	// nil: none.
	offlineLegacy func(ctx context.Context) (offlinemap.LegacyInfo, bool)
}

// geodataRuntime is the wired geodata subsystem of the server process.
type geodataRuntime struct {
	reloader   *geodata.Reloader
	reconciler *geodata.Reconciler
	refresher  *geodata.Refresher
	rebuilder  *geodata.DerivedRebuilder
	formatter  *geodata.SegmentFormatter
	changer    *geodata.AreaChanger
	gate       *geodata.AdoptionGate
	// offline builds the offline map (geodata.offline_map); nil when its
	// upstream URL is unusable. upstream is the process's one client of the
	// upstream build host, shared with the offline map's estimates.
	offline  *geodata.OfflineBuilder
	upstream *offlinemap.Upstream
	// inventory records grid files geo_artifacts does not know yet; one
	// instance for the reconcile run start and, on the process that adopts
	// the installation, the storage listing.
	inventory *geodata.InventoryPass
	handler   *handler.GeodataHandler
	adoptEnv  geodata.AdoptEnv
}

// newGeodataRuntime wires the reload hooks, the steps of applying areas,
// the geodata tasks and the API handler.
//
// The map pool carries the map work alone: imports, the steps of a run and
// the reader of the geodata version. The requests of the API, the state of
// jobs and settings, and work that joins them to the areas in one
// transaction use the main pool.
func newGeodataRuntime(d geodataDeps) geodataRuntime {
	maps, main := d.db.MapPool(), d.db.Pool
	dirs := geodata.DirsFromVolumes(taskVolumeDirs(d.cfg))
	volumes := geodata.Volumes{Dirs: dirs, Settings: d.settings}
	configured := capabilityConfiguredFunc(d.cfg)
	download := osm.NewDownloadClient()

	reloader := geodata.NewReloader(geodata.ReloaderConfig{DB: maps})
	reloader.Register(geodata.ReloadElevation, "elevation cells", func(context.Context) error {
		if n := d.demSvc.ForgetMissing(); n > 0 {
			slog.Info("geodata: elevation cells looked up again", "cells", n)
		}
		return nil
	})
	if d.coverage != nil {
		reloader.Register(geodata.ReloadCoverage, "coverage grids", func(context.Context) error {
			_, err := d.coverage.Reload()
			if d.pngCache != nil {
				d.pngCache.Reset()
			}
			return err
		})
	}
	if d.graphMgr != nil {
		reloader.Register(geodata.ReloadRouting, "routing tiles", func(context.Context) error {
			_, err := d.graphMgr.Reload(d.tileDir, d.tileCacheBytes)
			return err
		})
	}
	reloader.Register(geodata.ReloadOSM, "place search cache", func(context.Context) error {
		handler.ClearGeoSearchCache()
		return nil
	})

	stepsCfg := geodata.StepsConfig{
		DB:   maps,
		Dirs: dirs,
		Pool: maps,
		Pipeline: &osm.Pipeline{
			Pool:    maps,
			DataDir: d.cfg.OSMDataDir,
			DBURL:   d.cfg.Database.Maps,
			CheckSchema: func(ctx context.Context, tx pgx.Tx) error {
				return migrate.RequireCurrentSchema(ctx, tx)
			},
		},
		Sources:        geodata.HTTPSourceFetcher{Client: download},
		Reload:         reloader.Reload,
		OSMRemoved:     d.db.RefreshCountryBoundaryIndexInBackground,
		DatabaseSize:   geodata.DatabaseSizeFunc(maps),
		TileCacheBytes: d.tileCacheBytes,
		// The segment mode is the run's policy (geodata.brouter_mode); the
		// builder's jar is osm.BRouterJarPath.
		Segments: geodata.SegmentStepConfig{ProfilesDir: d.cfg.BRouterProfilesDir},
	}
	// Interface fields stay nil (not a typed nil) when the part is missing:
	// the steps refuse their work then.
	if d.coverage != nil {
		stepsCfg.Coverage = d.coverage
	}
	if d.graphMgr != nil {
		stepsCfg.Tiles = d.graphMgr
	}
	steps := geodata.NewSteps(stepsCfg)
	// One version environment for the steps, the run, the work preview and
	// the monthly rebuild: they compare stored cells with the same inputs.
	versions := steps.VersionEnv()
	policy := geodata.PolicyReader(d.settings, configured)
	// One inventory pass for the run start and the storage view (its
	// throttle is per process). The storage view runs it only on the
	// process that adopts the installation (storageInventory).
	inventory := geodata.NewInventoryPass(main, dirs)
	env := geodata.PlanEnv{
		DB:          maps,
		Volumes:     volumes,
		Sizes:       geodata.HeadSizeProber{Client: download},
		Replication: replicationProber{client: download},
		Versions:    versions,
		Policy:      policy,
	}
	rc := geodata.NewReconcileConfig(maps, steps, env, d.settings)
	rc.VersionChanged = reloader.VersionBumped
	// Both tasks that serve features of an area check the same condition
	// before they tell a requester that the area finished its first run.
	firstRun := geodataFirstRunChecks()
	rc.FirstRunChecks = firstRun
	rc.InventoryPass = inventory
	// The areas whose map data changed go to the users' "after map updates"
	// schedules (geodata.changed).
	rc.EmitEvent = emitTaskEvent
	// After the areas: the deletions admins asked for, then the landmark
	// data once over all tiles. The landmark phase is a LastPhase, so it
	// runs after the cleanup wherever it stands in the list and sees the
	// routing tiles the cleanup deleted.
	var landmarks geodata.LandmarkBuilder
	if d.graphMgr != nil {
		landmarks = d.graphMgr
	}
	cleanup := &geodata.Cleanup{DB: maps, Dirs: dirs, Reload: reloader.Reload}
	rc.Phases = []geodata.RunPhase{cleanup.Phase, steps.LandmarksPhase(landmarks)}
	gate := geodata.NewAdoptionGate(main)
	upstream, offline := newOfflineBuilder(d, firstRun)
	// One check of an area gaining offline_map for the API and planned
	// changes.
	areaGate := offlineGate(main, d.offlineLegacy)

	return geodataRuntime{
		reloader:   reloader,
		reconciler: geodata.NewReconciler(rc),
		refresher:  geodata.NewRefresher(geodata.RefreshConfig{DB: maps}),
		rebuilder: geodata.NewDerivedRebuilder(geodata.RebuildDerivedConfig{
			DB: maps, Policy: policy, Versions: versions,
		}),
		formatter: geodata.NewSegmentFormatter(geodata.SegmentFormatConfig{
			DB: maps, Steps: steps, Policy: policy, VersionChanged: reloader.VersionBumped,
		}),
		changer: geodata.NewAreaChanger(geodata.ChangeAreaConfig{
			DB: main, Configured: configured, OfflineGate: areaGate,
		}),
		gate:      gate,
		offline:   offline,
		upstream:  upstream,
		inventory: inventory,
		handler: &handler.GeodataHandler{
			DB:             main,
			Volumes:        volumes,
			Configured:     configured,
			Settings:       d.settings,
			Sizes:          env.Sizes,
			Replication:    env.Replication,
			Adopted:        geodataAdopted(gate, main),
			Versions:       versions,
			Policy:         policy,
			InventoryPass:  storageInventory(d.cfg, inventory),
			FirstRunChecks: firstRun,
			Offline: handler.GeodataOffline{
				Gate:     areaGate,
				Legacy:   d.offlineLegacy,
				Upstream: upstream,
				Store:    d.cfg.OfflineMapStoreKind(), // offlinemap.StoreKindLocal or StoreKindS3
			},
		},
		adoptEnv: geodata.AdoptEnv{Dirs: dirs, Configured: configured},
	}
}

// geodataFirstRunChecks returns the checks of the features that
// geodata.reconcile does not serve (the offline map), applied by every task
// that tells requesters about the first run of their areas and by the
// request lists.
func geodataFirstRunChecks() []geodata.FirstRunCheck {
	return []geodata.FirstRunCheck{geodata.OfflineFirstRunCheck}
}

// offlineAfterRun returns the AfterRun hook of the offline map: it tells
// the requesters of approved areas that finished their first run
// (geodata.NotifyRequestedAreasReady with checks, the checks of
// geodata.reconcile). It works on db, not on the querier of the hook: the
// notification needs a transaction of its own, with the row locks that
// keep a concurrent reconcile run from notifying twice. It checks every
// request still due, so that a notification that failed at the end of an
// earlier run is sent by the next one.
func offlineAfterRun(db geodata.DB, checks []geodata.FirstRunCheck) func(context.Context, geodata.Querier) error {
	return func(ctx context.Context, _ geodata.Querier) error {
		n, err := geodata.NotifyRequestedAreasReady(ctx, db, nil, checks...)
		if err != nil {
			return err
		}
		if n > 0 {
			slog.Info("geodata: requesters told that their areas finished the first run", "requests", n)
		}
		return nil
	}
}

// newOfflineBuilder returns the process's upstream client and the builder
// of the offline map; its runs end with offlineAfterRun.
// config.Load validated the upstream URL with the same rule; should it
// still be refused, the builder is missing and the run is not registered.
func newOfflineBuilder(d geodataDeps, checks []geodata.FirstRunCheck) (*offlinemap.Upstream, *geodata.OfflineBuilder) {
	up, err := offlinemap.NewUpstream(offlinemap.UpstreamConfig{BaseURL: d.cfg.OfflineMapUpstreamURL})
	if err != nil {
		slog.Error("geodata: offline map upstream unusable; the offline map is not built", "error", err)
		return nil, nil
	}
	maps := d.db.MapPool()
	cfg := geodata.OfflineConfig{
		DB:         maps,
		Jobs:       d.db.Pool,
		Store:      d.offlineStore,
		ScratchDir: offlinemap.ScratchDir(d.cfg.OfflineMapDir),
		Upstream:   up,
		Invalidate: capabilities.InvalidateCache,
		AfterRun:   offlineAfterRun(maps, checks),
	}
	// A nil settings store stays a nil source (the registered defaults),
	// not a typed nil.
	if d.settings != nil {
		cfg.Settings = geodata.OfflineSettings{Source: d.settings}
	}
	return up, geodata.NewOfflineBuilder(cfg)
}

// offlineGate returns the state an area gaining offline_map is checked
// against: whether some worker can build the offline map, and whether a
// manually placed archive lies in the tiles directory (legacy; nil: none).
func offlineGate(q geodata.Querier,
	legacy func(context.Context) (offlinemap.LegacyInfo, bool)) func(context.Context) (*geodata.OfflineGate, error) {
	return func(ctx context.Context) (*geodata.OfflineGate, error) {
		state, err := geodata.OfflineWorkerState(ctx, q)
		if err != nil {
			return nil, err
		}
		g := &geodata.OfflineGate{Unavailable: state}
		if legacy != nil {
			_, g.LegacyArchive = legacy(ctx)
		}
		return g, nil
	}
}

// emitTaskEvent records an event for the event schedules of the installed
// task engine (tasks.EmitEvent); the number of schedules it reached does
// not matter to the reconcile run.
func emitTaskEvent(ctx context.Context, key string, payload json.RawMessage) error {
	_, err := tasks.EmitEvent(ctx, key, payload)
	return err
}

// geodataAdopted reports whether the existing installation was adopted
// into areas, for the geodata API. The gate answers from memory once it saw
// the marker; before that the marker is read on every call (the gate itself
// reads it at most every 30 seconds), and a marker found opens the gate.
func geodataAdopted(gate *geodata.AdoptionGate, q geodata.Querier) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		if ok, _ := gate.Enabled(); ok {
			return true, nil
		}
		_, ok, err := geodata.ReadAdopted(ctx, q)
		if err != nil {
			return false, err
		}
		if ok {
			gate.SetAdopted()
		}
		return ok, nil
	}
}

// registerGeodataTasks registers geodata.reconcile, geodata.refresh,
// geodata.rebuild_derived, geodata.segment_format, geodata.change_area and,
// with a builder, geodata.offline_map; all stay disabled until the existing installation
// was adopted.
func registerGeodataTasks(add func(tasks.Definition), rec *geodata.Reconciler, ref *geodata.Refresher,
	reb *geodata.DerivedRebuilder, fmtr *geodata.SegmentFormatter, chg *geodata.AreaChanger,
	off *geodata.OfflineBuilder, gate *geodata.AdoptionGate) {
	register := func(def tasks.Definition) {
		def.Work = dbaccount.WorkOrigin{Source: dbaccount.Instance, Purpose: dbaccount.Maps}
		add(def)
	}
	register(geodata.ReconcileDefinition(rec, gate))
	register(geodata.RefreshDefinition(ref, gate))
	register(geodata.RebuildDerivedDefinition(reb, gate))
	register(geodata.SegmentFormatDefinition(fmtr, gate))
	register(geodata.ChangeAreaDefinition(chg, gate))
	if off != nil {
		register(geodata.OfflineMapDefinition(off, gate))
	}
}

// adoptsGeodata reports whether this process adopts the existing
// installation: a task worker that mounts every geodata volume (the
// adoption scans all data directories).
func adoptsGeodata(runsTasks bool, volumes []string) bool {
	if !runsTasks {
		return false
	}
	for _, v := range geodata.VolumesFor(geodata.AllFeatures) {
		if !slices.Contains(volumes, v) {
			return false
		}
	}
	return true
}

// adoptsGeodataConfig is adoptsGeodata for the task worker mode and volumes
// of cfg, read as the task engine reads them (taskEngineConfig). A value
// the engine refuses counts as false.
func adoptsGeodataConfig(cfg *config.Config) bool {
	runsTasks, err := tasks.ParseWorkerMode(cfg.TaskWorker)
	if err != nil {
		return false
	}
	volumes, err := tasks.ParseVolumes(cfg.TaskVolumes)
	if err != nil {
		return false
	}
	return adoptsGeodata(runsTasks, volumes)
}

// storageInventory returns the inventory pass GET /storage runs: p on the
// process that adopts the installation (a task worker with every geodata
// volume), nil elsewhere. Another process may see other directories (a
// volume not mounted, an empty directory of the image), and a pass there
// would record what it sees; it reads the storage view from the database
// only.
func storageInventory(cfg *config.Config, p *geodata.InventoryPass) *geodata.InventoryPass {
	if !adoptsGeodataConfig(cfg) {
		slog.Info("geodata: the storage view reads recorded cells only; the inventory pass runs on the task worker with every geodata volume")
		return nil
	}
	return p
}

// geodataAdoptionCheckTimeout bounds the read of the adoption marker at
// startup.
const geodataAdoptionCheckTimeout = 5 * time.Second

// warnGeodataAdoption logs a warning on a task worker that does not adopt
// the existing installation while it has not been adopted yet: unless some
// task worker mounts every geodata volume, the geodata tasks stay disabled
// and areas cannot be changed. It reports whether it warned.
func warnGeodataAdoption(ctx context.Context, q geodata.Querier, runsTasks bool, volumes []string) bool {
	if !runsTasks || adoptsGeodata(runsTasks, volumes) {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, geodataAdoptionCheckTimeout)
	_, adopted, err := geodata.ReadAdopted(rctx, q)
	cancel()
	if err == nil && adopted {
		return false
	}
	need := geodata.VolumesFor(geodata.AllFeatures)
	args := []any{"needs", strings.Join(need, ", "), "this_worker", strings.Join(volumes, ", ")}
	if err != nil {
		args = append(args, "marker_error", err)
	}
	slog.Warn("geodata adoption needs a task worker that mounts the volumes "+strings.Join(need, ", ")+
		"; this worker does not adopt, geodata tasks stay disabled and areas cannot be changed until one does", args...)
	return true
}

// segmentFormatAttempts are the waits before the checks after a start that
// request a run of geodata.segment_format. The later ones repeat a failed run
// (an unreachable segment server) without waiting for the maintenance window
// and notice a lookups.dat that was replaced after the start; after them the
// daily schedule goes on.
var segmentFormatAttempts = []time.Duration{0, 10 * time.Minute, time.Hour, 6 * time.Hour}

// segmentFormatRuns is what requestSegmentFormat needs to know and do.
type segmentFormatRuns struct {
	due     func(context.Context) (bool, error)
	state   func(ctx context.Context, since time.Time) (running, cancelled bool, err error)
	request func(context.Context) error
}

// requestSegmentFormat checks once per wait in attempts whether the router
// cannot read an installed segment and then requests a run of
// geodata.segment_format. It asks for none while one works, because a
// request would start another right after it, also after a cancellation, and
// for none at all once an admin cancelled one after the first check.
func requestSegmentFormat(ctx context.Context, runs segmentFormatRuns, attempts []time.Duration) {
	started := time.Now()
	for _, wait := range attempts {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		due, err := runs.due(ctx)
		if err != nil {
			slog.Warn("geodata: checking the BRouter segment versions failed", "error", err)
			continue
		}
		if !due {
			continue
		}
		running, cancelled, err := runs.state(ctx, started)
		switch {
		case err != nil:
			slog.Warn("geodata: reading the state of the BRouter segment replacement failed", "error", err)
			continue
		case running:
			continue
		case cancelled:
			return
		}
		slog.Info("geodata: the router cannot read installed BRouter segments; replacing them")
		if err := runs.request(ctx); err != nil {
			slog.Warn("geodata: requesting the BRouter segment replacement failed", "error", err)
		}
	}
}

// geodataAdoptionRetry is the wait after a failed adoption.
const geodataAdoptionRetry = time.Minute

// runGeodataAdoption adopts the existing installation into areas once
// (idempotent; other instances wait on the advisory lock and find the
// marker) and opens the gate of the geodata tasks. A failure is retried
// until it succeeds or ctx ends.
func runGeodataAdoption(ctx context.Context, db geodata.DB, env geodata.AdoptEnv, gate *geodata.AdoptionGate,
	retry time.Duration) {
	for {
		env.Now = time.Now()
		res, err := geodata.Adopt(ctx, db, env)
		if err == nil {
			gate.SetAdopted()
			if res.Already {
				slog.Debug("geodata: existing installation already adopted")
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		slog.Error("geodata: adopting the existing installation failed; geodata tasks stay disabled",
			"error", err, "retry_in", retry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}
