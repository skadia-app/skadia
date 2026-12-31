package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/analytics"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func startEvents(url string, pmcService *pmc.Service) (*event.Publisher, func()) {
	pub, err := event.NewPublisher(url)
	if err != nil {
		slog.Warn("NATS unavailable, events will not be published", "error", err)
		return nil, func() {}
	}
	// Bound repeated invalidations from all publishers per user.
	pub.AnalyticsThrottle = event.NewThrottler(60*time.Second, 10_000)
	consumer := event.NewConsumer(pub.JetStream(), pmcService)
	if err := consumer.Start(); err != nil {
		slog.Warn("PMC consumer failed to start", "error", err)
		return pub, pub.Close
	}
	return pub, func() {
		consumer.Stop()
		pub.Close()
	}
}

// mailInterval is how often a process looks for mails to send. The tests that
// run the whole server shorten it.
var mailInterval = 10 * time.Second

func startLocalWorkers(cfg *config.Config, db *database.DB, authMailer *auth.Mailer) {
	if authMailer.HasOutbox() {
		hostname, _ := os.Hostname()
		if hostname == "" {
			hostname = "api"
		}
		// The host name alone is the same for two processes on one host and after a restart.
		emailWorker := auth.NewEmailWorker("email-worker-"+hostname+"-"+uuid.NewString(), authMailer, 10)
		shutdown.Service("email-worker", func(ctx context.Context) { emailWorker.Run(ctx, mailInterval) })
	}

	// Library watcher (polling, local backend only)
	if cfg.StorageBackend == "local" && cfg.LibrarySyncEnabled {
		watcher := shadowfs.NewLibraryWatcher(db, cfg.LibraryBasePath, cfg.LibrarySyncAutoImport)
		shutdown.Service("library-watcher", watcher.Run)
	}
}

func newMaintenanceDeps(cfg *config.Config, h *handler.Handler, authHandler *auth.Handler, taskEngine *tasks.Engine, pub *event.Publisher) maintenanceDeps {
	db := h.DB
	if err := checkHotfolderPath(cfg.HotfolderPath); err != nil {
		slog.Warn("HOTFOLDER_PATH cannot be opened for account cleanup", "reason", err)
	}
	bases := []string{cfg.HotfolderPath}
	if _, local := authHandler.ArtifactStore.(*gdprartifacts.LocalStore); local {
		bases = append(bases, cfg.ExportsBasePath, cfg.ImportsBasePath)
	}
	separate := storagecleanup.SeparateStores(cfg.LibraryBasePath, bases...)
	if !separate {
		settings := "LIBRARY_BASE_PATH, HOTFOLDER_PATH"
		if len(bases) > 1 {
			settings += ", EXPORTS_BASE_PATH, IMPORTS_BASE_PATH"
		}
		slog.Warn("account cleanup requires separate storage directories", "settings", settings)
	}
	// Maintenance runs as scheduled jobs of the task engine (one run per due
	// time across all instances; local temp files per instance).
	maintenance := maintenanceDeps{
		importLogCleanup: runImportLogStaleCleanup(db),
		gdprArtifacts:    authHandler.RunGDPRArtifactMaintenance,
		localTransferFiles: func(ctx context.Context) error {
			return authHandler.RunLocalTransferFileCleanup(ctx, taskEngine.WorkerID())
		},
		tokenCleanup: db.CleanupExpiredTokens,
		purgeDeletedUsers: runPurgeDeletedUsers(db, func(ctx context.Context, user string) error {
			if !separate {
				return database.PurgeStorageError{Location: "local storage", Kind: "overlapping directories", Count: 1}
			}
			if err := shadowfs.RemoveHotfolder(ctx, cfg.HotfolderPath, user); err != nil {
				return err
			}
			if err := h.ShadowFS.DeleteAllForUser(ctx, user); err != nil {
				return err
			}
			return authHandler.DeleteAccountTransfers(ctx, user)
		}),
		// The purge deletes files of a local store: only a worker that
		// mounts the library may run it.
		purgeNeedsLibrary:   cfg.LibraryBasePath != "" || cfg.StorageBackend == "local",
		osmIndexes:          runOSMRequiredIndexes(db.MapPool()),
		osmIndexMaintenance: cfg.OSMIndexMaintenance,
		deviceOrphanCleanup: h.CleanupOrphanDevices,
		idempotencyKeys:     runIdempotencyKeyCleanup(db),
		agentRateLimits:     db.CleanupExpiredAgentRateLimits,
	}
	jobRetention := database.BackgroundJobRetention{
		Days:       cfg.BackgroundJobRetentionDays,
		ReportDays: cfg.BackgroundJobReportRetentionDays,
	}
	maintenance.jobRetention = runJobRetention(db, jobRetention)
	maintenance.jobRetentionEnabled = jobRetention.Days != 0 || jobRetention.ReportDays != 0
	if cfg.LibraryBasePath != "" {
		maintenance.shadowfsReconcile = runShadowfsReconcile(h.NewStorageReconcileJob())
	}
	// Readiness reconcile needs NATS; its cadence stays env-driven
	// (RECONCILE_TICK_INTERVAL_HOURS, see analytics.LoadReconcileConfig).
	if pub != nil {
		maintenance.readinessReconcile = func(ctx context.Context) error {
			return analytics.ReconcileReadiness(ctx, db, pub)
		}
		maintenance.readinessInterval = analytics.LoadReconcileConfig().TickInterval
	}
	return maintenance
}

func startBackgroundJobs(ctx context.Context, cfg *config.Config, h *handler.Handler, authHandler *auth.Handler) func() {
	// Segment recalculations left behind by this or another process.
	shutdown.Service("segment-recalculations", h.RunSegmentRecalculations)

	// Run lease jobs (resumable, multi-process safe): claims jobs whose lease
	// is absent or expired, including ones a dead process left behind.
	h.StartLeaseJobRunner()

	// Start ML Service health probe (updates cached availability every 30s).
	capabilities.StartMLProbe(ctx, cfg.MLServiceURL)

	go cleanupImportDirs()
	go recalculatePMC(ctx, h.DB, h.PMC)
	stopWatchers := startHotfolderWatchers(ctx, cfg, h, authHandler)

	shutdown.Service("reencrypt-credentials", h.Reencrypt.Run)

	// One-off: re-read developer field values of earlier imports from their
	// original FIT files (recorded as done in server_settings once complete).
	shutdown.Service("developer-field-reimport", func(ctx context.Context) {
		if err := h.RunDeveloperFieldReimport(ctx); err != nil {
			slog.Error("developer field reimport failed", "error", err)
		}
	})
	return stopWatchers
}

// ZIP scans abandoned before import leave temporary directories behind.
func cleanupImportDirs() {
	tmpBase := os.TempDir()
	parent, err := os.OpenRoot(tmpBase)
	if err != nil {
		return
	}
	defer parent.Close()
	dir, err := parent.Open(".")
	if err != nil {
		return
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return
	}
	threshold := time.Now().Add(-2 * time.Hour)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), importutil.TempImportDirPrefix) {
			continue
		}
		info, err := parent.Lstat(e.Name())
		if err != nil || info.ModTime().After(threshold) {
			continue
		}
		rmErr := importutil.RemoveAbandonedImportDir(parent, e.Name(), info)
		if errors.Is(rmErr, importutil.ErrUploadDirUnavailable) {
			continue
		}
		if errors.Is(rmErr, importutil.ErrImportLockUnavailable) {
			slog.Warn("startup cleanup: cannot claim import directory", "reason", importutil.ErrImportLockUnavailable.Error())
			continue
		}
		if rmErr != nil {
			slog.Warn("startup cleanup: failed to remove orphaned temp dir", "reason", importdiag.LogReason(rmErr))
		} else {
			slog.Info("startup cleanup: removed orphaned temp dir")
		}
	}
}

func recalculatePMC(ctx context.Context, db *database.DB, pmcService *pmc.Service) {
	time.Sleep(2 * time.Second)
	userIDs, err := db.ListActiveUserIDs(dbaccount.System(ctx, dbaccount.Upkeep))
	if err != nil {
		slog.Warn("startup PMC recalc: failed to list users", "error", err)
		return
	}
	for _, uid := range userIDs {
		if err := pmcService.RecalculatePMC(dbaccount.As(ctx, uid), uid, time.Now()); err != nil {
			slog.Warn("startup PMC recalc failed", "user_id", uid, "error", err)
		}
	}
	slog.Info("startup PMC recalculation complete", "users", len(userIDs))
}

func startHotfolderWatchers(ctx context.Context, cfg *config.Config, h *handler.Handler, authHandler *auth.Handler) func() {
	if h.ShadowFSConfig == nil || h.ShadowFSConfig.HotfolderPath == "" {
		return func() {}
	}
	db := h.DB
	if cfg.HotfolderUserID != "" {
		slog.Warn("HOTFOLDER_USER_ID env var is deprecated and ignored; " +
			"users control their hotfolder via the settings toggle")
	}
	serverCtx, serverCancel := context.WithCancel(context.Background())
	upload := shadowfs.GuardHotfolderImports(serverCtx, db, h.UploadFromFile)
	wm := shadowfs.NewWatcherManager(h.ShadowFSConfig.HotfolderPath, upload, h.Settings)
	h.WatcherManager = wm
	authHandler.WatcherManager = wm
	wm.SyncUsers(dbaccount.System(ctx, dbaccount.Upkeep), db)
	shutdown.Service("hotfolder-watchers", func(ctx context.Context) {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				wm.SyncUsers(ctx, db)
			}
		}
	})
	return func() {
		wm.StopAll()
		serverCancel()
	}
}
