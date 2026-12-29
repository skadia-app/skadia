package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// offlineMapStoreConfig selects the offline map store from the configuration:
// the kind OFFLINE_MAP_STORE resolves to (auto: the bundled object store's
// bucket, else the local directory), OFFLINE_MAP_DIR, and the S3 endpoint and
// credentials with S3_BUCKET_OFFLINE_MAP.
func offlineMapStoreConfig(cfg *config.Config) offlinemap.StoreConfig {
	return offlinemap.StoreConfig{
		Kind: cfg.OfflineMapStoreKind(),
		Dir:  cfg.OfflineMapDir,
		S3: offlinemap.S3Config{
			Endpoint:       cfg.S3Endpoint,
			AccessKey:      cfg.S3AccessKey,
			SecretKey:      cfg.S3SecretKey,
			Region:         cfg.S3Region,
			ForcePathStyle: cfg.S3ForcePathStyle,
			Bucket:         cfg.S3BucketOfflineMap,
		},
	}
}

func wireOfflineMap(h *handler.Handler, cfg *config.Config) (offlinemap.Store, error) {
	offlineMapStore, err := offlinemap.NewStore(offlineMapStoreConfig(cfg))
	if err != nil {
		return nil, err
	}
	h.OfflineMap = offlinemap.NewServer(offlinemap.ServerConfig{
		DB:         h.DB.Pool,
		Store:      offlineMapStore,
		LegacyPath: offlinemap.LegacyPath(cfg.TilesDir),
	})
	return offlineMapStore, nil
}

func wireRouting(h *handler.Handler, cfg *config.Config, settingsStore *settings.SettingsStore, demSvc *dem.Service, offlineMapStore offlinemap.Store) geodataRuntime {
	// Routing graph manager — initialize tiled routing (UnifiedRouter).
	// DEMSvc is forwarded so UnifiedRouter can perform off-graph DEM lookups.
	graphMgr := &routing.GraphManager{DEMSvc: demSvc}
	h.GraphManager = graphMgr
	tileDir := filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "tiles")
	tileCacheBytes := int64(4_000_000_000) // 4 GB default
	if v := os.Getenv("TILE_CACHE_BYTES"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			tileCacheBytes = n
		}
	}
	if cfg.DeploymentProfile == "core" {
		slog.Info("routing: tiled BadRouter reader disabled by deployment profile")
	} else if unified, err := graphMgr.InitTiledReader(tileDir, tileCacheBytes); err != nil {
		slog.Warn("unified tiled reader init failed", "error", err)
	} else if unified {
		slog.Info("routing: unified router active")
	}

	// Wire the graph into the import service so surface enrichment can use
	// the tiled graph during initial import (graph path preferred over SQL).
	// It is read per import: tiles may appear or change while the process
	// runs.
	h.ImportService.GraphReader = graphMgr.Reader

	h.CoverageBaseDir = filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage")

	// Coverage grids: one handle for the life of the process. It loads the
	// grids when their directory exists and is reloaded when areas add or
	// rebuild them, here or on another instance.
	var coverageHandle *coverage.Reloadable
	if cfg.DeploymentProfile == "core" {
		slog.Info("disk coverage reader disabled by deployment profile")
	} else {
		coverageHandle = coverage.NewReloadable(h.CoverageBaseDir, 256)
		h.CoverageReader = coverageHandle
		graphMgr.CoverageReader = coverageHandle
		slog.Info("coverage grids", "dir", h.CoverageBaseDir, "loaded", coverageHandle.Loaded())
	}
	var coverageTimestamp string
	if coverageHandle != nil {
		coverageTimestamp = coverageHandle.BuildTimestamp()
	}
	h.PNGCache = coverage.NewPNGCache(10_000, coverageTimestamp)

	// Geodata areas: reload hooks, the steps of applying areas, the API.
	geodataGraph := graphMgr
	if cfg.DeploymentProfile == "core" {
		geodataGraph = nil
	}
	geo := newGeodataRuntime(geodataDeps{
		cfg:            cfg,
		db:             h.DB,
		settings:       settingsStore,
		demSvc:         demSvc,
		graphMgr:       geodataGraph,
		tileDir:        tileDir,
		tileCacheBytes: tileCacheBytes,
		coverage:       coverageHandle,
		pngCache:       h.PNGCache,
		offlineStore:   offlineMapStore,
		offlineLegacy:  h.OfflineMap.Legacy,
	})
	h.Geodata = geo.handler
	h.GeodataReloader = geo.reloader
	shutdown.Go("geodata-reloader", geo.reloader.Run)
	return geo
}

func startGeodataAdoption(cfg *config.Config, db *database.DB, taskCfg tasks.Config, geo geodataRuntime) {
	if adoptsGeodata(taskCfg.RunsTasks, taskCfg.Volumes) {
		// Every worker that runs the geodata work tells every process
		// whether it can build segments.
		shutdown.Go("geodata-segment-build", func(ctx context.Context) {
			recordGeodataSegmentBuild(dbaccount.System(ctx, dbaccount.Maps), newSegmentBuildRecorder(db.MapPool(), taskCfg.WorkerID), capabilityConfiguredFunc(cfg),
				geodataSegmentBuildRetry)
		})
		shutdown.Go("geodata-adoption", func(ctx context.Context) {
			runGeodataAdoption(dbaccount.System(ctx, dbaccount.Maps), db.MapPool(), geo.adoptEnv, geo.gate, geodataAdoptionRetry)
		})
	} else {
		warnGeodataAdoption(dbaccount.System(context.Background(), dbaccount.Maps), db.MapPool(), taskCfg.RunsTasks, taskCfg.Volumes)
	}
}

// startSegmentFormat replaces BRouter segments the router cannot read, which
// an update that changes the lookup version leaves behind. It needs the
// started task engine; the run waits for the adoption by itself.
func startSegmentFormat(taskCfg tasks.Config, geo geodataRuntime) {
	if !adoptsGeodata(taskCfg.RunsTasks, taskCfg.Volumes) {
		return
	}
	shutdown.Go("geodata-segment-format", func(ctx context.Context) {
		requestSegmentFormat(dbaccount.System(ctx, dbaccount.Maps), segmentFormatRuns{
			due: geo.formatter.Due, state: geo.formatter.RunState,
			request: func(ctx context.Context) error {
				_, err := tasks.RequestRun(ctx, geodata.SegmentFormatKey, tasks.Manual)
				return err
			},
		}, segmentFormatAttempts)
	})
}

func seedRoutingProfiles(ctx context.Context, cfg *config.Config, h *handler.Handler) {
	// Load built-in profiles from JSON files into memory.
	profileDir := os.Getenv("BADROUTER_PROFILE_DIR")
	if profileDir == "" {
		profileDir = "config/badrouter"
	}
	profileStatus := loadBadRouterProfilesForStartup(cfg.DeploymentProfile, cfg.DeploymentProfileSource, profileDir)
	h.Config.BadRouterProfilesKnown = true
	h.Config.BadRouterProfilesConfigured = profileStatus.Configured
	h.Config.BadRouterProfilesAvailable = profileStatus.Available
	h.Config.BadRouterProfilesReason = profileStatus.Reason
	if profileStatus.Error != "" {
		slog.Warn("built-in profile load issue", "dir", profileDir, "reason", profileStatus.Reason, "error", profileStatus.Error)
	}
	if profileStatus.Available {
		slog.Info("built-in profiles loaded", "count", profileStatus.Count, "dir", profileDir)
	} else {
		slog.Warn("BadRouter profiles unavailable", "dir", profileDir, "deployment_profile", cfg.DeploymentProfile, "reason", profileStatus.Reason)
	}

	// Seed profiles into DB: config/badrouter/ as system, data/profiles/ as filesystem.
	// Order matters: filesystem overrides system on name collision (ON CONFLICT).
	if profileStatus.Count > 0 {
		if n, err := handler.SeedProfiles(ctx, profileDir, h.DB, routing.SourceSystem); err != nil {
			slog.Warn("system profile seed failed", "error", err)
		} else if n > 0 {
			slog.Info("system profiles seeded", "count", n)
		}
	}

	// Filesystem profile scan — import BadRouter JSON profiles from data/profiles/badrouter/
	if n, err := handler.SeedProfiles(ctx, "data/profiles/badrouter", h.DB, routing.SourceFilesystem); err != nil {
		slog.Warn("filesystem profile scan failed", "error", err)
	} else if n > 0 {
		slog.Info("filesystem profiles imported", "count", n)
	}
}
