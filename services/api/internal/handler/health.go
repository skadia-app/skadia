package handler

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/areamap"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/geonotice"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/mapproxy"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/reencrypt"
	"github.com/skadia-app/skadia/services/api/internal/relief"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

var errProbeNotConfigured = errors.New("not configured")

var (
	probeDBPing = func(ctx context.Context, h *Handler) error {
		if h == nil || h.DB == nil || h.DB.Pool == nil {
			return errProbeNotConfigured
		}
		return h.DB.Ping(dbaccount.AsGuest(ctx))
	}
	probeS3Ping = func(ctx context.Context, h *Handler) error {
		if h == nil {
			return nil
		}
		if usfs, ok := h.ShadowFS.(*shadowfs.UnifiedShadowFS); ok && usfs.S3Configured() {
			return usfs.PingS3(ctx)
		}
		return nil
	}
)

type Handler struct {
	DB          *database.DB
	Confirm     *agent.ConfirmationManager
	Agent       *agent.Agent
	LLMResolver LLMRoleResolver
	// WriteTrust holds chat write-trust levels; nil uses the database.
	WriteTrust agent.TrustStore
	// AgentWriteTools lists the write tools a user can enable for an agent.
	AgentWriteTools func() []agent.WriteToolInfo
	// AgentExternalWrites lists what a program outside of Skadia can be allowed
	// to change, and AgentOperations holds what such programs did.
	AgentExternalWrites func() []agent.ExternalWriteInfo
	AgentOperations     AgentOperations
	// ExternalAgents answers programs outside of Skadia that read with the
	// key of an external access.
	ExternalAgents http.Handler
	uploadPlaces   uploadPlaces

	// Segregated publisher interfaces. Production wires all six fields to the
	// same *event.Publisher; tests can substitute a FakeInvalidator (or other
	// fake) per-method. Each may be nil when NATS is not configured — call
	// sites must guard with a nil-check before publishing.
	AnalyticsInvalidator      event.AnalyticsInvalidator
	ActivityUploadedPublisher event.ActivityUploadedPublisher
	DocumentUploadedPublisher event.DocumentUploadedPublisher
	PhotoEmbedPublisher       event.PhotoEmbedPublisher
	EventConn                 event.EventConn

	ShadowFS           shadowfs.ShadowFS        // nil when not yet initialized
	ShadowFSConfig     *shadowfs.ShadowFSConfig // nil when shadow FS is not configured
	ActivitySync       *activitysync.Reconciler // nil lazily falls back to Handler deps
	WatcherManager     *shadowfs.WatcherManager // nil when per-user hotfolder is not configured
	Config             *HandlerConfig           // Handler configuration
	Reencrypt          *reencrypt.Service       // stores credentials again with the current key
	GarminAPI          *garminapi.Client        // reads the Garmin accounts that users connect
	ImportService      *importer.Service        // shared post-processing pipeline
	ML                 *ml.Client               // calls the ML service; set at startup
	AIBrokerHTTPClient *http.Client             // optional test override; production uses SSRF-protected client
	GraphManager       *routing.GraphManager    // nil when routing graph is not configured
	MartinBaseURL      string                   // tile server base URL for the tile proxy; empty = http://martin:3000
	martinCatalog      martinCatalogCache       // cached Martin /catalog tile source allowlist
	CoverageBaseDir    string                   // base directory for FCOV coverage files
	// CoverageReader is the process's handle on the coverage grids; nil only
	// when the deployment profile has no coverage. Check coverageLoaded
	// before relying on it: the grids may appear only after startup.
	CoverageReader *coverage.Reloadable
	PNGCache       *coverage.PNGCache // LRU cache for rendered PNG tiles

	DEMSvc dem.Servicer // lazy mmap'd HGT service; nil when not configured
	// Relief draws the terrain from the same files; nil: there is no picture.
	Relief *relief.Renderer
	// AreaMap reads small maps from the imported map data; nil: there is none.
	AreaMap *areamap.Reader

	// OfflineMap serves the basemap TileJSON and tiles; nil proxies the
	// basemap to the tile server like every other source.
	OfflineMap *offlinemap.Server

	// MapProxy loads the tiles of map layers for the browser; nil: no layer
	// can be loaded through the Skadia server.
	MapProxy *mapproxy.Proxy

	// GeoNotices reads the notices about places, such as closed trails.
	GeoNotices geonotice.Reader
	// AvalancheReports reads the notices that are avalanche reports.
	AvalancheReports geonotice.Reader
	WeatherWarnings  geonotice.Reader

	// Geodata serves the geodata areas (admin API and the user list); nil
	// answers 503 on those routes.
	Geodata *GeodataHandler
	// GeodataReloader reloads this process's geodata readers after an
	// expert job changed geodata; nil reloads nothing here (the version
	// bump still reaches every instance).
	GeodataReloader GeodataReloader

	PMC         *pmc.Service         // TSS/PMC recomputation service
	BestEfforts *bestefforts.Service // best effort computation service

	Settings *settings.SettingsStore // server settings store (DB-backed, cached)
	Mailer   *auth.Mailer            // for admin test-email endpoint

	// TxFactory is an optional override for transaction creation. When nil,
	// beginTx falls through to DB.Pool.Begin().
	//
	// Thread-safety: this field is NOT thread-safe. Production code never
	// writes it after Handler construction. Tests that set TxFactory must
	// use a dedicated Handler instance (not a shared one) to avoid races
	// with parallel goroutines. See activity_set_virtual_test.go for the
	// expected pattern.
	TxFactory TxFactory

	// Stage1Deps overrides the external dependencies (WeatherFetcher,
	// ReverseGeocoder) used by RunStage1 in CreateManualActivity. When nil,
	// production defaults are used (real HTTP weather + PostGIS geocoder).
	// Set only in integration tests to avoid network calls.
	Stage1Deps          *enrichment.Stage1Deps
	StorageProbe        systemStatusStorageProbe
	GDPRArtifactCounter gdprartifacts.IncompleteMultipartCounter

	// FusionQueueDebounce overrides the trailing debounce window for automatic
	// fusion_queue_compute triggers. Zero uses the production default (15s);
	// a negative value disables debouncing (useful in tests).
	FusionQueueDebounce time.Duration
	fusionQueueMu       sync.Mutex
	fusionQueueTimers   map[string]*dbaccount.Delayed
	fusionQueueClosed   bool
	// fusionCompare and fusionRetryDelay replace the route comparison and the
	// waits (fusionRetryDelay) of fusion_queue_compute in tests.
	fusionCompare    fusionPairCompare
	fusionRetryDelay func(failed int) time.Duration

	// jobStreams watches the job lists for this process's open job streams.
	jobStreams jobStreamWatch

	// Per-handler zero-value-safe fallback rate limiter for chat endpoints when
	// DB rate limiting is unavailable (e.g. transient DB error or non-UUID test user).
	chatFallbackRL chatRateLimiter
}

type HandlerConfig struct {
	DeploymentProfile           string
	DeploymentProfileSource     string
	NatsURL                     string
	APIReplicaCount             int
	SharedStorage               string
	StorageMode                 string
	Secrets                     *secretstore.Ring // encrypts credentials in the database, nil without a key
	LLMContextWindow            int
	LLMEndpointPolicy           *model.LLMEndpointPolicy
	MLServiceURL                string        // e.g. http://ml:8000
	MLCallbackSecret            string        // ML_CALLBACK_SECRET env var
	MLLLMBrokerToken            string        // ML_LLM_BROKER_TOKEN or ML_CALLBACK_SECRET fallback
	BRouterURL                  string        // e.g. http://brouter:17777
	RoutingGraphPath            string        // path to binary graph file
	RoutingTimeout              time.Duration // request timeout for route calculations (default 30s)
	BadRouterProfilesKnown      bool
	BadRouterProfilesConfigured bool
	BadRouterProfilesAvailable  bool
	BadRouterProfilesReason     string
	MaxUploadSize               int64 // maximum upload size in bytes
	// LeaseJobConcurrency is the number of lease jobs this process runs at
	// once (LEASE_JOB_CONCURRENCY); 0 means the default.
	LeaseJobConcurrency int
	// Data directories
	// GeosearchOnlineURL is the online place search endpoint, "" when the
	// instance turned online search off (config.Config.GeosearchOnlineURL).
	GeosearchOnlineURL string
	OSMDataDir         string // directory for OSM PBF files (default /data/osm)
	MapDatabaseURL     string // login of the tools that write map data (config.DatabaseLogins.Maps)
	OwnerDatabaseLogin bool   // the API still works as the database owner; the system status shows it
	DEMDataDir         string // directory for DEM/HGT files (default /data/dem)
	BRouterSegmentsDir string // directory for BRouter segment files (default /data/brouter/segments)
	BRouterProfilesDir string // directory for BRouter profile files (default /data/brouter/profiles)
	TilesDir           string // directory for offline PMTiles map files (default /data/tiles)
	// ImportAllowedDirs lists extra directories beyond /tmp that are trusted for
	// source-path imports (Garmin, Strava). Populated from IMPORT_ALLOWED_DIRS.
	ImportAllowedDirs []string

	// ShadowFS — used by rename handlers and admin dashboard
	LibraryDirs          shadowfs.LibraryDirs
	LibraryBasePath      string // e.g. /data/library (local backend only)
	StorageBackend       string // "local" or "s3"
	AllowStorageMismatch bool
	SyncEnabled          bool
	LocalBE              shadowfs.StorageBackend // nil when no local backend
	S3BE                 shadowfs.StorageBackend // nil when no S3 backend
	BucketFn             func(string) string     // fileType → S3 bucket
	FrontendStaticDir    string                  // directory serving production frontend assets
}

// Livez returns 200 if the process is alive. Does NOT check external dependencies.
// Used as K8s livenessProbe — checking DB here would cause restart cascades.
func (h *Handler) Livez(w http.ResponseWriter, r *http.Request) {
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Readyz returns 200 if the service can handle traffic, 503 otherwise.
// Checks DB connectivity and NATS (if configured).
func (h *Handler) Readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := probeDBPing(ctx, h); err != nil {
		dbState := publicProbeDependencyValue("db", err)
		if errors.Is(err, errProbeNotConfigured) {
			dbState = "not configured"
		}
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "not ready",
			"db":     dbState,
		})
		return
	}

	// NATS check: h.EventConn is nil when NATS is not configured or unavailable.
	if h.EventConn != nil && !h.EventConn.IsConnected() {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "not ready",
			"nats":   "disconnected",
		})
		return
	}

	if err := probeS3Ping(ctx, h); err != nil {
		httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "not ready",
			"s3":     publicProbeDependencyValue("s3", err),
		})
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

// Healthz returns a human-readable status overview. Always 200 — use for dashboards, not probes.
func (h *Handler) Healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	status := map[string]string{"status": "ok", "db": "ok", "nats": "ok"}

	if err := probeDBPing(ctx, h); errors.Is(err, errProbeNotConfigured) {
		status["status"] = "degraded"
		status["db"] = "not configured"
	} else if err != nil {
		status["status"] = "degraded"
		status["db"] = publicProbeDependencyValue("db", err)
	}
	if h.EventConn == nil {
		status["nats"] = "not configured"
	} else if !h.EventConn.IsConnected() {
		status["status"] = "degraded"
		status["nats"] = "disconnected"
	}
	if err := probeS3Ping(ctx, h); err != nil {
		status["status"] = "degraded"
		status["s3"] = publicProbeDependencyValue("s3", err)
	} else if usfs, ok := h.ShadowFS.(*shadowfs.UnifiedShadowFS); ok && usfs.S3Configured() {
		status["s3"] = "ok"
	} else {
		status["s3"] = "not configured"
	}

	// DEM service health — nil when not configured (e.g. in tests).
	demHealth := map[string]any{}
	if h.DEMSvc != nil {
		dh := h.DEMSvc.Health()
		if len(dh.CorruptCells) > 0 {
			status["status"] = "degraded"
			demHealth["corrupt_cells"] = dh.CorruptCells
		}
		if dh.Closed {
			demHealth["status"] = "closed"
		} else {
			demHealth["status"] = "ok"
		}
	} else {
		demHealth["status"] = "not configured"
	}

	// BRouter segments: the router's port stays open while segments of
	// another format version fail every route through them.
	segHealth := map[string]any{"status": "not configured"}
	switch rep, state, err := h.brouterSegmentVersions(); state {
	case brouterNotMounted:
		segHealth["status"] = "not checked"
	case brouterSegmentsChecked:
		switch {
		case err != nil:
			status["status"] = "degraded"
			segHealth["status"] = "check failed"
		case rep.Segments == 0:
			status["status"] = "degraded"
			segHealth["status"] = "missing"
			segHealth["lookup_version"] = rep.LookupVersion
		case len(rep.Incompatible) > 0:
			status["status"] = "degraded"
			segHealth["status"] = "incompatible"
			segHealth["incompatible"] = len(rep.Incompatible)
			segHealth["lookup_version"] = rep.LookupVersion
		default:
			segHealth["status"] = "ok"
			segHealth["lookup_version"] = rep.LookupVersion
		}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":           status["status"],
		"db":               status["db"],
		"nats":             status["nats"],
		"s3":               status["s3"],
		"dem":              demHealth,
		"brouter_segments": segHealth,
	})
}

func publicProbeDependencyValue(_ string, _ error) string {
	return "unreachable"
}

// importAllowedDirs returns the configured import allowed directories,
// or nil if Config is not initialised (e.g. in tests).
func (h *Handler) importAllowedDirs() []string {
	if h.Config == nil {
		return nil
	}
	return h.Config.ImportAllowedDirs
}
