package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/mapproxy"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func newHandlerConfig(cfg *config.Config, backends storageBackends, store *shadowfs.UnifiedShadowFS) *handler.HandlerConfig {
	if cfg.MLCallbackSecret == "" {
		// Log at Error level so it is clearly visible in logs; no os.Exit to allow dev startup.
		slog.Error("SECURITY: ML_CALLBACK_SECRET is not set — the /internal/ml-callback endpoint is unavailable until configured")
	}
	return &handler.HandlerConfig{
		DeploymentProfile:       cfg.DeploymentProfile,
		DeploymentProfileSource: cfg.DeploymentProfileSource,
		NatsURL:                 cfg.NatsURL,
		APIReplicaCount:         cfg.APIReplicaCount,
		SharedStorage:           cfg.SharedStorage,
		StorageMode:             cfg.StorageMode,
		Secrets:                 cfg.Secrets,
		LLMContextWindow:        cfg.LLMContextWindow,
		LLMEndpointPolicy:       cfg.LLMEndpointPolicy,
		MLServiceURL:            cfg.MLServiceURL,
		MLCallbackSecret:        cfg.MLCallbackSecret,
		MLLLMBrokerToken:        cfg.MLLLMBrokerToken,
		BRouterURL:              cfg.BRouterURL,
		BadRouterProfilesKnown:  true,
		RoutingGraphPath:        cfg.RoutingGraphPath,
		RoutingTimeout:          parseDuration(os.Getenv("ROUTING_TIMEOUT"), 30*time.Second),
		MaxUploadSize:           cfg.MaxUploadSize,
		LeaseJobConcurrency:     cfg.LeaseJobConcurrency,
		ImportAllowedDirs:       cfg.ImportAllowedDirs,
		OSMDataDir:              cfg.OSMDataDir,
		MapDatabaseURL:          cfg.Database.Maps,
		GeosearchOnlineURL:      cfg.GeosearchOnlineURL,
		DEMDataDir:              cfg.DEMDataDir,
		BRouterSegmentsDir:      cfg.BRouterSegmentsDir,
		BRouterProfilesDir:      cfg.BRouterProfilesDir,
		TilesDir:                cfg.TilesDir,
		LibraryBasePath:         cfg.LibraryBasePath,
		LibraryDirs:             reservedLibraryDirs(cfg),
		StorageBackend:          cfg.StorageBackend,
		AllowStorageMismatch:    cfg.AllowStorageMismatch,
		SyncEnabled:             cfg.LibrarySyncEnabled,
		LocalBE:                 backends.local,
		S3BE:                    backends.s3,
		BucketFn:                store.BucketFor,
		FrontendStaticDir:       cfg.FrontendStaticDir,
	}
}

func parseDuration(s string, defaultVal time.Duration) time.Duration {
	if s == "" {
		return defaultVal
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		slog.Warn("invalid duration, using default", "value", s, "default", defaultVal, "error", err)
		return defaultVal
	}
	return d
}

func newShadowFSConfig(cfg *config.Config) *shadowfs.ShadowFSConfig {
	var shadowFSCfg *shadowfs.ShadowFSConfig
	if cfg.ShadowFSBasePath != "" {
		shadowFSCfg = &shadowfs.ShadowFSConfig{
			BasePath:         cfg.ShadowFSBasePath,
			HotfolderPath:    cfg.HotfolderPath,
			HotfolderEnabled: cfg.HotfolderEnabled,
		}
		slog.Info("shadow file system configured")
	}
	return shadowFSCfg
}

// mapProxyDial replaces the network of the map proxy in tests that run the
// whole server.
var mapProxyDial outbound.DialFunc

func newMapProxy(cfg *config.Config) (*mapproxy.Proxy, error) {
	allowlist, err := mapproxy.ParseAllowedEndpoints(cfg.MapProxyAllowedEndpoints)
	if err != nil {
		return nil, err
	}
	return mapproxy.New(mapproxy.Config{
		Allowlist: allowlist, Secret: cfg.JWTSecretBytes, Secrets: cfg.Secrets, Dial: mapProxyDial,
	}), nil
}

func wireMapProxy(h *handler.Handler, cfg *config.Config) (err error) {
	h.MapProxy, err = newMapProxy(cfg)
	return err
}

func wireImporter(h *handler.Handler, cfg *config.Config, settingsStore *settings.SettingsStore) {
	db := h.DB
	importSvc := importer.NewService(db, h.ShadowFS, nil)
	importSvc.PostImportDebounce = uploadDebounce
	importSvc.PMC = h.PMC
	importSvc.BestEfforts = h.BestEfforts
	importSvc.ActivityPhotoCreateGuard = handler.NewActivityPhotoCreateGuard(db, settingsStore)
	importSvc.ActivityFileRefresher = func(refreshCtx context.Context, userID, activityID, fileID string) {
		if cfg.LibraryBasePath == "" {
			return
		}
		refreshed, refreshErr := shadowfs.RefreshActivityFilePath(refreshCtx, shadowfs.ActivityFileRefreshRequest{
			Pool:       db.Pool,
			Settings:   settingsStore,
			BasePath:   cfg.LibraryBasePath,
			UserID:     userID,
			ActivityID: activityID,
			FileID:     fileID,
		})
		if refreshErr != nil {
			slog.Warn("activity file path refresh after import failed", "activity_id", activityID, "file_id", fileID, "reason", importdiag.LogReason(refreshErr))
			return
		}
		if refreshed {
			slog.Info("activity file path refreshed after import", "activity_id", activityID, "file_id", fileID)
		}
	}
	// The importer waits for both sources before evaluating enrichment rules.
	importSvc.SegmentMatcher = func(ctx context.Context, act *model.Activity) (error, error) {
		matchErr := handler.MatchActivitySegments(ctx, db, act.ID, act.UserID)
		return matchErr, handler.DetectAndStoreLaps(ctx, db, act.ID, act.UserID)
	}
	importSvc.PostImportHook = h.MaybeTriggerFusionQueueCompute
	// The track analysis of an import uses the readers of this process: the
	// tiled graph (preferred over SQL) and the coverage layers. They are read
	// per import, so readers that are set up after this call, and tiles and
	// coverage files that appear or change while the process runs, are used.
	importSvc.TrackSources = h.TrackSources
	h.ImportService = importSvc
}

// Keep the interfaces nil when the optional publisher is unavailable.
// Assigning a typed nil would make callers try to publish through it.
func wirePublishers(h *handler.Handler, pub *event.Publisher) {
	if pub == nil {
		return
	}
	h.ImportService.ActivityUploadedPublisher = pub
	h.ImportService.AnalyticsInvalidator = pub
	h.ImportService.PhotoEmbedPublisher = pub
	h.AnalyticsInvalidator = pub
	h.DB.PublishHealthAnalytics = pub.PublishAnalyticsInvalidate
	h.ActivityUploadedPublisher = pub
	h.DocumentUploadedPublisher = pub
	h.PhotoEmbedPublisher = pub
	h.EventConn = pub
}

func subscribeDocuments(ctx context.Context, h *handler.Handler, pub *event.Publisher) func() {
	sub, subErr := pub.Subscribe("skadia.document.processed", func(msg *natsgo.Msg) {
		if err := h.HandleDocumentProcessedMessage(ctx, msg.Data); err != nil {
			slog.Warn("document processed message ignored", "error", err)
		}
	})
	if subErr != nil {
		slog.Warn("document processed subscription failed", "error", subErr)
		return func() {}
	}
	return func() {
		if err := sub.Unsubscribe(); err != nil {
			slog.Warn("document processed unsubscribe failed", "error", err)
		}
	}
}

func wireAuth(ctx context.Context, h *handler.Handler, cfg *config.Config, settingsStore *settings.SettingsStore, artifactStore gdprartifacts.Store) *auth.Handler {
	db := h.DB
	authMailer := auth.NewMailerWithDB(db, settingsStore, cfg.Secrets)
	authRL := middleware.NewRateLimiter(ctx)
	authHandler := auth.NewHandler(db, cfg, settingsStore, authMailer, authRL, ctx)
	authHandler.ShadowFS = h.ShadowFS
	authHandler.ArtifactStore = artifactStore
	authHandler.MapLayerProxyTarget = h.MapProxy.TargetCheck(model.OwnMapLayer)

	// Wire settings store and mailer into main handler (needed for admin settings endpoints).
	h.Settings = settingsStore
	h.Mailer = authMailer
	return authHandler
}
