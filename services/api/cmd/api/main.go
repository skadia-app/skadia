package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/areamap"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	mlpkg "github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/reencrypt"
	"github.com/skadia-app/skadia/services/api/internal/relief"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func main() {
	configureLogging()
	os.Exit(runAPI(os.Args[1:], runServer))
}

func configureLogging() {
	// Parse LOG_LEVEL before config.Load() so startup logs use the correct level.
	logLevel := slog.LevelInfo
	switch strings.ToLower(os.Getenv("LOG_LEVEL")) {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	})))
	log.SetOutput(outbound.LogWriter(log.Writer()))
}

func loadServerConfig() *config.Config {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}
	if cfg.LLMAllowedEndpointsErr != nil {
		slog.Error("invalid LLM_ALLOWED_ENDPOINTS configuration", "error", cfg.LLMAllowedEndpointsErr)
		os.Exit(1)
	}
	auth.ValidateConfig(cfg)
	if !cfg.Secrets.CanSeal() {
		slog.Warn("ENCRYPTION_KEY is not set, so passwords and keys cannot be stored. Generate: openssl rand -hex 32")
	}

	webhookPolicy, err := automation.ParseWebhookEndpointPolicy(cfg.WebhookAllowedEndpoints)
	if err != nil {
		slog.Error("invalid WEBHOOK_ALLOWED_ENDPOINTS — server cannot start", "error", err)
		os.Exit(1)
	}
	automation.SetDefaultWebhookPolicy(webhookPolicy)
	return cfg
}

func runServer() {
	startProfiler()
	cfg := loadServerConfig()
	serveWithAccounts(cfg.AccountMode, cfg)
}

// startServerDatabase sets the database up and opens it for the server. With
// identities switched on, the setup ends with the first pool; otherwise the
// server keeps that pool and prepareDatabase finishes the setup once the
// worker is registered.
func startServerDatabase(ctx context.Context, cfg *config.Config, workerID string, mode dbaccount.Mode) (*database.DB, *settings.SettingsStore, storageBackends, *shadowfs.UnifiedShadowFS) {
	if cfg.Database.OwnLogins() {
		return startWithOwnLogins(ctx, cfg, workerID, mode)
	}
	slog.Warn("the server works as the owner of the database, with more rights than it needs",
		"help", "With Compose, stop the services and run ./scripts/setup.sh --database-logins own. "+
			`Elsewhere set API_DATABASE_URL, MAPWORK_DATABASE_URL, ML_DATABASE_URL and SKADIA_ACCOUNT_MODE=strict, see .env.example, and run "api setup" before the servers.`)
	db, err := database.NewSetup(ctx, cfg.Database.Setup, workerID, mode)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	if !setUpSchema(ctx, db, false) {
		os.Exit(1)
	}

	settingsStore, backends, store := openServerStorage(ctx, cfg, db)
	if db.Accounts.Enabled() {
		if !prepareInstallation(ctx, db, cfg) {
			os.Exit(1)
		}
		if !openRuntime(ctx, db, cfg) {
			os.Exit(1)
		}
		store = backends.store(db.Pool, cfg, cfg.StorageBackend, settingsStore)
	}

	return db, settingsStore, backends, store
}

// startWithOwnLogins opens the database for a server whose processes do not
// work as its owner. With the address of the owner the server first does what
// "api setup" does, before it checks the file storage, and then forgets that
// address.
func startWithOwnLogins(ctx context.Context, cfg *config.Config, workerID string, mode dbaccount.Mode) (*database.DB, *settings.SettingsStore, storageBackends, *shadowfs.UnifiedShadowFS) {
	if cfg.Database.Setup != "" {
		if code := setUpDatabase(ctx, cfg); code != 0 {
			os.Exit(code)
		}
		cfg.Database.Setup = ""
	} else if err := database.CheckServerLogins("", cfg.Database.Server, cfg.Database.Maps, cfg.Database.ML); err != nil {
		slog.Error("the logins of the server are not configured correctly", "error", err)
		os.Exit(1)
	}
	db, err := database.NewSetup(ctx, cfg.Database.Server, workerID, mode)
	if err != nil {
		slog.Error("failed to connect to database", "error", err, "help", `The setup creates the login of the server. Run "api setup" first.`)
		os.Exit(1)
	}
	if !checkServerLogin(ctx, db, cfg) {
		os.Exit(1)
	}
	settingsStore, backends, _ := openServerStorage(ctx, cfg, db)
	if !startRuntime(ctx, db, cfg) || !openReadonly(ctx, db, cfg) {
		os.Exit(1)
	}
	return db, settingsStore, backends, backends.store(db.Pool, cfg, cfg.StorageBackend, settingsStore)
}

// openServerStorage opens the settings and the file storage. It ends the
// process when the storage does not fit the database. When the server works
// with one login, only the schema has changed by then; with logins of its own
// the whole setup has run.
func openServerStorage(ctx context.Context, cfg *config.Config, db *database.DB) (*settings.SettingsStore, storageBackends, *shadowfs.UnifiedShadowFS) {
	// Settings store — write-through cache over server_settings table.
	settingsStore := settings.NewSettingsStore(db, cfg.Secrets, cfg.StorageBackend)

	backends := newStorageBackends(cfg)
	store := backends.store(db.Pool, cfg, cfg.StorageBackend, settingsStore)
	if err := storageReady(dbaccount.System(ctx, dbaccount.Admin), cfg, store); err != nil {
		slog.Error("storage check failed, server cannot start", "error", storageFailure(cfg, err, "restart the API service"))
		os.Exit(1)
	}
	slog.Info("shadowfs: unified backend active", "target", cfg.StorageBackend)
	return settingsStore, backends, store
}

// uploadDebounce is how long uploads have to settle before the work that
// follows all of them. Zero is the default of the importer and the handler;
// the tests that run the whole server shorten it.
var uploadDebounce time.Duration

func serveWithAccounts(mode dbaccount.Mode, cfg *config.Config) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Database. The server's sessions carry its task worker id, so every job
	// row this process sets running names its owner (worker stamping).
	workerID := newTaskWorkerID()
	db, settingsStore, backends, store := startServerDatabase(ctx, cfg, workerID, mode)
	defer db.Close()
	if db.Accounts.Enabled() {
		prometheus.MustRegister(accountMetrics{db.Accounts})
		slog.Info("database work is bound to accounts and purposes", "mode", mode.String())
	}

	// Register the worker before any job can reference its ID. Claims
	// start only after all task definitions and resume hooks are installed.
	resumeHooks := &legacyResumeHooks{}
	taskCfg, err := taskEngineConfig(cfg, workerID, settingsStore)
	if err != nil {
		slog.Error("invalid task worker configuration", "error", err)
		os.Exit(1)
	}
	taskCfg.Accounts = db.Accounts
	taskEngine, err := tasks.New(db.Pool, taskCfg, resumeHooks.hooks())
	if err != nil {
		slog.Error("failed to create the task engine", "error", err)
		os.Exit(1)
	}
	if err := taskEngine.RegisterWorker(ctx); err != nil {
		slog.Error("failed to register the task worker", "error", err)
		os.Exit(1)
	}
	// From here on a failed startup removes the worker row again, so peers
	// do not count a worker that never ran.
	exitStartup := func(code int) {
		dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
		taskEngine.Deregister(dctx)
		dcancel()
		os.Exit(code)
	}
	tasks.SetDefault(taskEngine)

	if !prepareDatabase(ctx, db, cfg) {
		exitStartup(1)
	}
	exitIfMaintenanceMode(dbaccount.System(ctx, dbaccount.Settings), db.Pool, exitStartup)

	// Bootstrap admin from env vars (for headless/CI setup). An unusable
	// configuration stops the server instead of leaving first-user
	// registration open.
	if err := bootstrapAdminFromEnv(ctx, db, cfg); err != nil {
		slog.Error("bootstrap admin configuration is invalid — server cannot start; fix BOOTSTRAP_ADMIN_* in .env or remove it to create the first admin in the browser",
			"error", err)
		exitStartup(1)
	}

	pmcService := &pmc.Service{DB: db}
	bestEffortsService := &bestefforts.Service{Store: db}

	seedLibraryDefaults(dbaccount.System(ctx, dbaccount.Admin), settingsStore)

	artifactStore, err := buildGDPRArtifactStore(cfg)
	if err != nil {
		slog.Error("gdpr artifact store configuration failed", "error", err)
		exitStartup(1)
	}
	artifactLifecycleCtx, artifactLifecycleCancel := context.WithTimeout(ctx, 10*time.Second)
	if err := ensureGDPRArtifactLifecycle(artifactLifecycleCtx, artifactStore); err != nil {
		artifactLifecycleCancel()
		slog.Error("gdpr artifact store validation failed", "error", err)
		exitStartup(1)
	}
	artifactLifecycleCancel()

	pub, stopEvents := startEvents(cfg.NatsURL, pmcService)
	defer stopEvents()

	shadowFSCfg := newShadowFSConfig(cfg)
	handlerCfg := newHandlerConfig(cfg, backends, store)

	// Keep the shared DEM grids open until HTTP requests have drained.
	demSvc := dem.NewService(dem.HGTDirsForConfig(cfg.DEMDataDir))
	go demSvc.ScanTilesForDrift(cfg.TilesDir, 5)

	h := &handler.Handler{
		DB:             db,
		MartinBaseURL:  cfg.MartinURL,
		PMC:            pmcService,
		BestEfforts:    bestEffortsService,
		ShadowFS:       store,
		ShadowFSConfig: shadowFSCfg,
		DEMSvc:         demSvc,
		Relief:         relief.NewRenderer(demSvc),
		AreaMap:        areamap.NewReader(db.Pool),
		Config:         handlerCfg,
		Reencrypt:      reencrypt.New(db.Pool, cfg.Secrets),
		ML:             mlpkg.NewClient(cfg.MLServiceURL),
		GarminAPI:      garminapi.New(),

		FusionQueueDebounce: uploadDebounce,
	}
	h.ActivitySync = h.NewActivityReconciler()
	if err := wireMapProxy(h, cfg); err != nil {
		slog.Error("invalid MAP_PROXY_ALLOWED_ENDPOINTS — server cannot start", "error", err)
		exitStartup(1)
	}
	wireImporter(h, cfg, settingsStore)
	wireAgent(h, cfg)

	offlineMapStore, err := wireOfflineMap(h, cfg)
	if err != nil {
		slog.Error("invalid offline map store configuration", "error", err)
		exitStartup(1)
	}
	if counter, ok := artifactStore.(gdprartifacts.IncompleteMultipartCounter); ok {
		h.GDPRArtifactCounter = counter
	}

	wirePublishers(h, pub)
	if pub != nil {
		unsubscribe := subscribeDocuments(ctx, h, pub)
		defer unsubscribe()
	}

	geo := wireRouting(h, cfg, settingsStore, demSvc, offlineMapStore)
	if h.CoverageReader != nil {
		defer h.CoverageReader.Close()
	}

	db.GearWebhook = automation.EnqueueGearWebhook

	analyticsHandler := analyticshandler.NewHandlerWithML(db, h.AnalyticsInvalidator, h.ML)

	authHandler := wireAuth(ctx, h, cfg, settingsStore, artifactStore)
	startLocalWorkers(cfg, db, authHandler.Mailer)

	maintenance := newMaintenanceDeps(cfg, h, authHandler, taskEngine, pub)
	if err := validateMaintenanceDeps(maintenance); err != nil {
		slog.Error("maintenance wiring failed", "error", err)
		exitStartup(1)
	}
	registerMaintenanceTasks(tasks.Register, maintenance)
	registerGeodataTasks(tasks.Register, geo.reconciler, geo.refresher, geo.rebuilder, geo.formatter, geo.changer, geo.offline, geo.gate)
	registerGeoNotices(tasks.Register, h, db)
	// The bulk recompute users start, plan or let follow map updates.
	tasks.Register(h.RecomputeTaskDefinition())
	registerGarminTasks(tasks.Register, h)
	registerAgentImportTasks(tasks.Register, h)
	startGeodataAdoption(cfg, db, taskCfg, geo)
	seedRoutingProfiles(dbaccount.System(ctx, dbaccount.Maps), cfg, h)

	r := chi.NewRouter()
	mountAPIRoutes(r, cfg, db, settingsStore, authHandler.RL, authHandler, h, analyticsHandler, ctx)

	if mounted := mountFrontendStatic(r, cfg.FrontendStaticDir); mounted {
		slog.Info("frontend static assets mounted", "dir", cfg.FrontendStaticDir)
	}

	srv := newAPIServer(cfg.ListenAddr, r)
	metricsSrv := newInternalMetricsServer(os.Getenv(metricsAddrEnv), observability.NewMetricsHandler(prometheus.DefaultGatherer))

	installLegacyResumeHooks(resumeHooks, h)
	if err := taskEngine.Start(ctx); err != nil {
		slog.Error("failed to start the task engine", "error", err)
		exitStartup(1)
	}
	startSegmentFormat(taskCfg, geo)
	stopWatchers := startBackgroundJobs(ctx, cfg, h, authHandler)
	defer stopWatchers()

	go func() {
		slog.Info("server starting", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server failed", "error", err)
			exitStartup(1)
		}
	}()
	startInternalMetricsServer(metricsSrv, exitStartup)

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("shutting down server...")

	// Stop debounced timers before draining the listener and jobs.
	h.ImportService.Close()
	h.StopPendingTimers()

	stopServing(servingShutdown{
		stopHTTP:     srv.Shutdown,
		beginClosing: taskEngine.BeginShutdown,
		drainJobs:    shutdown.Shutdown,
		cancelQueries: func() {
			cancelWorkerQueries(db.Pool, taskEngine.ApplicationName())
		},
		finishClosing: taskEngine.FinishShutdown,
	})

	cancel()
	stopInternalMetricsServer(metricsSrv)

	// Release mmap'd DEM grids and the open offline map archives after all
	// HTTP requests have drained.
	demSvc.Close()
	_ = h.OfflineMap.Close()

	slog.Info("server stopped")
}
