package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// DatabaseLogins are the database connection strings of the program, by what
// the login is for. Load is the only place that reads them from the
// environment, and every caller takes the entry of its own work. Setup,
// Server and Maps hold the same login (DATABASE_URL), unless the server
// processes have logins of their own.
type DatabaseLogins struct {
	Setup    string // migrations, roles, login passwords, and the commands an operator starts
	Server   string // requests, jobs and heartbeat of a server process
	Maps     string // tools that write map data (osm2pgsql, psql)
	ML       string // ML service; only its password is applied during setup
	Readonly string // free SQL of the assistant; empty: not set up
	Tiles    string // tile server; only its password is applied during setup
}

// OwnLogins reports whether the server processes work with logins of their
// own. Setup is then empty in a server that somebody else sets up.
func (d DatabaseLogins) OwnLogins() bool { return d.Server != "" && d.Server != d.Setup }

// ownLoginsTestEnv allows the logins of the server processes while no
// installation can switch to them.
const ownLoginsTestEnv = "SKADIA_TEST_DATABASE_LOGINS"

// takeServerLogins reads the logins of the server processes. Without them
// the server works with the login of the setup, which is then required.
func (cfg *Config) takeServerLogins() error {
	server, maps, ml := os.Getenv("API_DATABASE_URL"), os.Getenv("MAPWORK_DATABASE_URL"), os.Getenv("ML_DATABASE_URL")
	switch {
	case server == "" && maps == "" && ml == "":
		if cfg.Database.Setup == "" {
			return errors.New("DATABASE_URL is required")
		}
		return nil
	case server == "" || maps == "":
		return errors.New("API_DATABASE_URL and MAPWORK_DATABASE_URL have to be set together, also for ML_DATABASE_URL")
	case os.Getenv(ownLoginsTestEnv) != "1":
		return errors.New("API_DATABASE_URL and MAPWORK_DATABASE_URL are not supported yet; remove them")
	case cfg.AccountMode != dbaccount.Strict:
		return errors.New("API_DATABASE_URL and MAPWORK_DATABASE_URL need SKADIA_ACCOUNT_MODE=strict")
	case server == cfg.Database.Setup:
		return errors.New("DATABASE_URL and API_DATABASE_URL have to name different logins")
	}
	cfg.Database.Server, cfg.Database.Maps, cfg.Database.ML = server, maps, ml
	return nil
}

type Config struct {
	Database          DatabaseLogins
	NatsURL           string
	GarageEndpoint    string
	GarageAccessKey   string
	GarageSecretKey   string
	GarageBucket      string
	ListenAddr        string
	DevAuth           bool
	FrontendURL       string // e.g. "http://localhost:5173"
	FrontendStaticDir string // optional directory with built SPA assets

	// Deployment profile
	DeploymentProfile       string // "core" or "full"
	DeploymentProfileSource string // "implicit_legacy" or "env"
	APIReplicaCount         int
	SharedStorage           string // "true", "false", or "unknown"

	// JWT (HS256) issued by this backend after OIDC login
	JWTSecret      string
	JWTSecretBytes []byte // decoded at startup by auth.ValidateConfig

	// Shadow File System
	ShadowFSBasePath string
	HotfolderPath    string
	HotfolderEnabled bool
	HotfolderUserID  string // User ID that hotfolder imports are attributed to
	MaxUploadSize    int64  // Maximum upload size in bytes (default 50 MB)

	// ShadowFS (unified storage)
	StorageMode           string // "local", "s3-local-garage", or "s3-external"
	StorageBackend        string // "local" (default) or "s3"
	LibraryBasePath       string // e.g. /data/library
	AllowStorageMismatch  bool
	LibrarySyncEnabled    bool
	LibrarySyncAutoImport bool
	MaxUserStorageBytes   int64 // Safety-valve quota (0=unlimited, default 50GB)

	// GDPR short-lived transfer artifacts.
	GDPRArtifactBackend               string // "auto" (default), "local", or "s3"
	ExportsBasePath                   string // e.g. /data/exports
	ImportsBasePath                   string // e.g. /data/imports
	S3BucketExports                   string
	S3BucketImports                   string
	S3ExportsPrefix                   string
	S3ImportsPrefix                   string
	GDPRExportMultipartThresholdBytes int64
	GDPRExportPartTargetBytes         int64
	GDPRExportPartWarnBytes           int64
	GDPRMultipartMaxParts             int
	GDPRArtifactLocalQuotaBytes       int64
	GDPRArtifactLocalMinFreeBytes     int64
	GDPRArtifactUserActiveBytes       int64
	GDPRArtifactS3QuotaBytes          int64
	GDPRImportStagingQuotaBytes       int64

	// S3 (generic — works with Garage, AWS, MinIO, etc.)
	S3Endpoint       string
	S3AccessKey      string
	S3SecretKey      string
	S3Bucket         string
	S3Region         string
	S3ForcePathStyle bool
	S3BucketActivity string // Optional: separate bucket for activities
	S3BucketMedia    string // Optional: separate bucket for media

	// LLM
	LLMContextWindow       int                      // fallback context window for chat assembly
	LLMAllowedEndpointsRaw string                   // comma-separated host:port, ip:port, or cidr:port allowlist
	LLMEndpointPolicy      *model.LLMEndpointPolicy // parsed SSRF endpoint policy
	LLMAllowedEndpointsErr error                    // non-nil when LLM_ALLOWED_ENDPOINTS failed to parse; enforced at HTTP server startup

	// ML Service
	MLServiceURL     string // e.g. http://ml:8000
	MLCallbackSecret string // shared secret for ML callbacks
	MLLLMBrokerToken string // token for ML-to-API broker calls; defaults to MLCallbackSecret

	// Map tile proxy
	MapProxyAllowedEndpoints string // comma-separated allowlist of internal and plain-HTTP map servers and of those for layers of users

	// Automation webhooks
	WebhookAllowedEndpoints string // comma-separated admin allowlist for private/plain-HTTP webhook targets

	// Routing
	BRouterURL       string // e.g. http://brouter:17777
	MartinURL        string // e.g. http://martin:3000
	RoutingGraphPath string // path to binary graph file

	// Data directories — all with /data/ defaults, overridable via env vars
	OSMDataDir         string
	DEMDataDir         string
	BRouterSegmentsDir string
	BRouterProfilesDir string
	TilesDir           string

	// Offline basemap store (served by the API itself).
	OfflineMapDir         string // scratch and local store root, default /data/offline-map
	OfflineMapStore       string // "auto" (default), "local" or "s3"; see OfflineMapStoreKind
	S3BucketOfflineMap    string // bucket of the s3 store, default skadia-offline-map
	OfflineMapUpstreamURL string // base URL of the daily archive builds, no trailing slash

	// Auth (Go-native)
	RegistrationMode   string // "invite" (default), "open", "approval"
	StravaClientID     string
	StravaClientSecret string
	GoogleClientID     string
	GoogleClientSecret string
	AppName            string // e.g. "Skadia"
	AppURL             string // APP_URL or FRONTEND_URL at startup; runtime consumers read the app.url setting
	TrustedProxyCIDRs  string // comma-separated CIDRs or bare IPs
	MobileRedirectURI  string // e.g. "skadia://auth"

	// SMTP
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	SMTPTLSMode  string // starttls (default) | ssl | none

	// Secrets encrypts the credentials in the database, nil without a key.
	Secrets *secretstore.Ring

	// Bootstrap admin (consumed once on first start when no users exist)
	BootstrapAdminUser     string
	BootstrapAdminEmail    string
	BootstrapAdminPassword string

	// Hotfolder (new 3-mode model, replaces HotfolderEnabled boolean)
	HotfolderMode string // "disabled" (default), "admin-only", "self-service"

	// ImportAllowedDirs lists additional directories (beyond /tmp) that are
	// trusted for source-path-based imports (Garmin, Strava). Colon-separated.
	// Example: IMPORT_ALLOWED_DIRS=/home/user/exports:/mnt/imports
	ImportAllowedDirs []string

	// BackgroundJobRetentionDays is how long finished background jobs are
	// kept before the periodic cleanup deletes them; 0 disables it.
	// Env: BACKGROUND_JOB_RETENTION_DAYS (default 30, 0..36500).
	BackgroundJobRetentionDays int
	// BackgroundJobReportRetentionDays is the same for finished jobs whose
	// row is an admin report or purge record (see
	// database.BackgroundJobReportTypes); 0 keeps them forever.
	// Env: BACKGROUND_JOB_REPORT_RETENTION_DAYS (default 365, 0..36500).
	BackgroundJobReportRetentionDays int

	// OSMIndexMaintenance enables the background run that rebuilds missing
	// required indexes of the OSM tables (see osm.EnsureRequiredIndexes).
	// Env: SKADIA_OSM_INDEX_MAINTENANCE ("on" default, "off" disables it,
	// for example when an operator schedules `api ensure-osm-indexes`).
	OSMIndexMaintenance bool

	// AccountMode is SKADIA_ACCOUNT_MODE: whether the server binds its
	// database work to the account or purpose it runs for.
	AccountMode dbaccount.Mode

	// TaskWorker is the raw SKADIA_TASK_WORKER value: "all" (default) lets
	// this instance run cluster-wide scheduled jobs, "none" keeps it out of
	// them (it still runs its own instance-local jobs). Parsed and validated
	// by tasks.ParseWorkerMode at server start.
	TaskWorker string
	// TaskVolumes is the raw SKADIA_TASK_VOLUMES value: a comma list of the
	// shared data volumes this instance mounts read-write (osm, dem, routing,
	// brouter, coverage, library, offline_map); empty means all. Parsed and validated by
	// tasks.ParseVolumes at server start.
	TaskVolumes string

	// LeaseJobConcurrency is the number of lease jobs (resumable background
	// jobs any API process may run, such as value re-checks and derived
	// recomputes) one API process runs at once. One slot always stays free
	// for short jobs, so long jobs use at most LeaseJobConcurrency − 1.
	// The process runs at most a quarter of its database pool size
	// (MaxConns) at once and logs a warning when that lowers the value.
	// Env: LEASE_JOB_CONCURRENCY (default 2, 2..MaxLeaseJobConcurrency).
	LeaseJobConcurrency int

	// GeosearchOnlineURL is the endpoint of the optional online place
	// search (a Photon-compatible /api endpoint); "" when the instance
	// turned online search off. Users still opt in per account.
	// Env: SKADIA_GEOSEARCH_ONLINE_URL (unset: the public endpoint
	// geocoding.DefaultPhotonSearchURL; "off": no online search; another URL:
	// that endpoint, which must pass geocoding.ValidateOperatorURL, otherwise
	// online search is off and a warning is logged).
	GeosearchOnlineURL string
}

const (
	// DefaultBackgroundJobRetentionDays is the retention for finished
	// background jobs when BACKGROUND_JOB_RETENTION_DAYS is unset.
	DefaultBackgroundJobRetentionDays = 30
	// DefaultBackgroundJobReportRetentionDays is the retention for finished
	// report jobs when BACKGROUND_JOB_REPORT_RETENTION_DAYS is unset.
	DefaultBackgroundJobReportRetentionDays = 365
	// DefaultLeaseJobConcurrency is LeaseJobConcurrency when
	// LEASE_JOB_CONCURRENCY is unset; MinLeaseJobConcurrency and
	// MaxLeaseJobConcurrency bound it.
	DefaultLeaseJobConcurrency = 2
	MinLeaseJobConcurrency     = 2
	MaxLeaseJobConcurrency     = 64
	// MaxBackgroundJobRetentionDays (100 years) bounds both retention
	// settings so the cutoff stays a valid timestamp.
	MaxBackgroundJobRetentionDays = 36500
)

func Load() (*Config, error) {
	owner := os.Getenv("DATABASE_URL")
	cfg := &Config{
		Database: DatabaseLogins{
			Setup:    owner,
			Server:   owner,
			Maps:     owner,
			Readonly: os.Getenv("READONLY_DATABASE_URL"),
			Tiles:    os.Getenv("TILES_DATABASE_URL"),
		},
		NatsURL:           getEnvDefault("NATS_URL", "nats://localhost:4222"),
		GarageEndpoint:    getEnvDefault("GARAGE_ENDPOINT", "http://localhost:3900"),
		GarageAccessKey:   os.Getenv("GARAGE_ACCESS_KEY"),
		GarageSecretKey:   os.Getenv("GARAGE_SECRET_KEY"),
		GarageBucket:      getEnvDefault("GARAGE_BUCKET", "skadia-originals"),
		ListenAddr:        getEnvDefault("LISTEN_ADDR", ":8080"),
		DevAuth:           os.Getenv("DEV_AUTH") == "true",
		FrontendURL:       getEnvDefault("FRONTEND_URL", "http://localhost:5173"),
		FrontendStaticDir: strings.TrimSpace(os.Getenv("FRONTEND_STATIC_DIR")),
		JWTSecret:         getSecret("JWT_SECRET", ""),

		ShadowFSBasePath: os.Getenv("SHADOW_FS_BASE_PATH"),
		HotfolderPath:    os.Getenv("HOTFOLDER_PATH"),
		HotfolderEnabled: os.Getenv("HOTFOLDER_ENABLED") == "true",
		HotfolderUserID:  os.Getenv("HOTFOLDER_USER_ID"),
		MaxUploadSize:    parseMaxUploadSize(os.Getenv("MAX_UPLOAD_SIZE"), 52428800),

		DeploymentProfile:     strings.TrimSpace(os.Getenv("SKADIA_DEPLOYMENT_PROFILE")),
		APIReplicaCount:       parseIntDefault(os.Getenv("SKADIA_REPLICA_COUNT"), 0),
		SharedStorage:         strings.TrimSpace(os.Getenv("SKADIA_SHARED_STORAGE")),
		StorageMode:           strings.TrimSpace(os.Getenv("SKADIA_STORAGE_MODE")),
		StorageBackend:        getEnvDefault("STORAGE_BACKEND", "local"),
		LibraryBasePath:       getEnvDefault("LIBRARY_BASE_PATH", "/data/library"),
		AllowStorageMismatch:  os.Getenv("SKADIA_ALLOW_STORAGE_MISMATCH") == "true",
		LibrarySyncEnabled:    os.Getenv("LIBRARY_SYNC_ENABLED") == "true",
		LibrarySyncAutoImport: os.Getenv("LIBRARY_SYNC_AUTO_IMPORT") == "true",
		MaxUserStorageBytes:   parseMaxStorageBytes(os.Getenv("MAX_USER_STORAGE_BYTES"), int64(50)*1024*1024*1024),

		GDPRArtifactBackend:               getEnvDefault("GDPR_ARTIFACT_BACKEND", "auto"),
		ExportsBasePath:                   getEnvDefault("EXPORTS_BASE_PATH", "/data/exports"),
		ImportsBasePath:                   getEnvDefault("IMPORTS_BASE_PATH", "/data/imports"),
		S3BucketExports:                   getEnvDefault("S3_BUCKET_EXPORTS", "skadia-exports"),
		S3BucketImports:                   getEnvDefault("S3_BUCKET_IMPORTS", "skadia-imports"),
		S3ExportsPrefix:                   getEnvDefault("S3_EXPORTS_PREFIX", "gdpr/exports"),
		S3ImportsPrefix:                   getEnvDefault("S3_IMPORTS_PREFIX", "gdpr/imports"),
		GDPRExportMultipartThresholdBytes: parseInt64Default(os.Getenv("GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES"), int64(2)*1024*1024*1024),
		GDPRExportPartTargetBytes:         parseInt64Default(os.Getenv("GDPR_EXPORT_PART_TARGET_BYTES"), int64(2)*1024*1024*1024),
		GDPRExportPartWarnBytes:           parseInt64Default(os.Getenv("GDPR_EXPORT_PART_WARN_BYTES"), int64(4)*1024*1024*1024),
		GDPRMultipartMaxParts:             parseIntDefault(os.Getenv("GDPR_MULTIPART_MAX_PARTS"), 256),
		GDPRArtifactLocalQuotaBytes:       parseInt64Default(os.Getenv("GDPR_ARTIFACT_LOCAL_QUOTA_BYTES"), 0),
		GDPRArtifactLocalMinFreeBytes:     parseInt64Default(os.Getenv("GDPR_ARTIFACT_LOCAL_MIN_FREE_BYTES"), int64(5)*1024*1024*1024),
		GDPRArtifactUserActiveBytes:       parseInt64Default(os.Getenv("GDPR_ARTIFACT_USER_ACTIVE_BYTES"), int64(32)*1024*1024*1024),
		GDPRArtifactS3QuotaBytes:          parseInt64Default(os.Getenv("GDPR_ARTIFACT_S3_QUOTA_BYTES"), 0),
		GDPRImportStagingQuotaBytes:       parseInt64Default(os.Getenv("GDPR_IMPORT_STAGING_QUOTA_BYTES"), int64(32)*1024*1024*1024),

		// S3 with local-Garage fallback applied after storage mode normalization.
		S3Endpoint:       strings.TrimSpace(os.Getenv("S3_ENDPOINT")),
		S3AccessKey:      getSecret("S3_ACCESS_KEY", ""),
		S3SecretKey:      getSecret("S3_SECRET_KEY", ""),
		S3Bucket:         getEnvDefault("S3_BUCKET", "skadia-originals"),
		S3Region:         strings.TrimSpace(os.Getenv("S3_REGION")),
		S3ForcePathStyle: os.Getenv("S3_FORCE_PATH_STYLE") == "true",
		S3BucketActivity: os.Getenv("S3_BUCKET_ACTIVITY"),
		S3BucketMedia:    os.Getenv("S3_BUCKET_MEDIA"),

		LLMContextWindow:       parseIntDefault(os.Getenv("LLM_CONTEXT_WINDOW"), 8000),
		LLMAllowedEndpointsRaw: strings.TrimSpace(os.Getenv("LLM_ALLOWED_ENDPOINTS")),

		MLServiceURL:     strings.TrimRight(getEnvDefault("ML_SERVICE_URL", "http://ml:8000"), "/"),
		MLCallbackSecret: getSecret("ML_CALLBACK_SECRET", ""),
		MLLLMBrokerToken: getSecret("ML_LLM_BROKER_TOKEN", ""),

		MapProxyAllowedEndpoints: strings.TrimSpace(os.Getenv("MAP_PROXY_ALLOWED_ENDPOINTS")),
		WebhookAllowedEndpoints:  strings.TrimSpace(os.Getenv("WEBHOOK_ALLOWED_ENDPOINTS")),

		BRouterURL:       os.Getenv("BROUTER_URL"),
		MartinURL:        getEnvDefault("MARTIN_URL", "http://martin:3000"),
		RoutingGraphPath: getEnvDefault("ROUTING_GRAPH_PATH", "/data/routing/graph.bin"),

		OSMDataDir:         getEnvDefault("OSM_DATA_DIR", "/data/osm"),
		DEMDataDir:         getEnvDefault("DEM_DATA_DIR", "/data/dem"),
		BRouterSegmentsDir: getEnvDefault("BROUTER_SEGMENTS_DIR", "/data/brouter/segments"),
		BRouterProfilesDir: getEnvDefault("BROUTER_PROFILES_DIR", "/data/brouter/profiles"),
		TilesDir:           getEnvDefault("TILES_DIR", "/data/tiles"),

		OfflineMapDir:         getEnvDefault("OFFLINE_MAP_DIR", "/data/offline-map"),
		OfflineMapStore:       strings.ToLower(strings.TrimSpace(os.Getenv("OFFLINE_MAP_STORE"))),
		S3BucketOfflineMap:    getEnvDefault("S3_BUCKET_OFFLINE_MAP", "skadia-offline-map"),
		OfflineMapUpstreamURL: getEnvDefault("OFFLINE_MAP_UPSTREAM_URL", DefaultOfflineMapUpstreamURL),

		RegistrationMode:   getEnvDefault("REGISTRATION_MODE", "invite"),
		StravaClientID:     os.Getenv("STRAVA_CLIENT_ID"),
		StravaClientSecret: getSecret("STRAVA_CLIENT_SECRET", ""),
		GoogleClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret: getSecret("GOOGLE_CLIENT_SECRET", ""),
		AppName:            getEnvDefault("APP_NAME", "Skadia"),
		AppURL:             getEnvDefault("APP_URL", "http://localhost:5173"),
		TrustedProxyCIDRs:  os.Getenv("TRUSTED_PROXY_CIDRS"),
		MobileRedirectURI:  os.Getenv("MOBILE_REDIRECT_URI"),

		SMTPHost:     os.Getenv("SMTP_HOST"),
		SMTPPort:     parseIntDefault(os.Getenv("SMTP_PORT"), 587),
		SMTPUsername: os.Getenv("SMTP_USERNAME"),
		SMTPPassword: getSecret("SMTP_PASSWORD", ""),
		SMTPFrom:     os.Getenv("SMTP_FROM"),
		SMTPTLSMode:  getEnvDefault("SMTP_TLS", "starttls"),

		BootstrapAdminUser:     os.Getenv("BOOTSTRAP_ADMIN_USER"),
		BootstrapAdminEmail:    os.Getenv("BOOTSTRAP_ADMIN_EMAIL"),
		BootstrapAdminPassword: getSecret("BOOTSTRAP_ADMIN_PASSWORD", ""),

		HotfolderMode:     getEnvDefault("HOTFOLDER_MODE", ""),
		ImportAllowedDirs: parseColonList(os.Getenv("IMPORT_ALLOWED_DIRS")),
	}

	// FRONTEND_URL → APP_URL unification: FRONTEND_URL is the legacy alias.
	// The app.url setting reads the same variables in the same order
	// (settings.KeyDef.LegacyEnvVars); only the setting also honours
	// APP_URL_FILE.
	if os.Getenv("APP_URL") == "" && os.Getenv("FRONTEND_URL") != "" {
		cfg.AppURL = cfg.FrontendURL
	}

	// HOTFOLDER_ENABLED backward compatibility → HOTFOLDER_MODE
	if cfg.HotfolderMode == "" {
		if cfg.HotfolderEnabled {
			cfg.HotfolderMode = "self-service"
		} else {
			cfg.HotfolderMode = "disabled"
		}
	}

	if cfg.Database.Readonly == "" {
		slog.Warn("READONLY_DATABASE_URL not set — most assistant tools that read account data, and the changes that need such a read first, will be unavailable until configured")
	}

	// M24: DEV_AUTH production guard — refuse to enable in non-localhost deployments.
	// Parse APP_URL and check hostname exactly to prevent bypass via localhost.evil.com.
	if cfg.DevAuth {
		appParsed, parseErr := url.Parse(cfg.AppURL)
		if parseErr != nil || (appParsed.Hostname() != "localhost" && appParsed.Hostname() != "127.0.0.1") {
			return nil, fmt.Errorf("DEV_AUTH=true is only allowed when APP_URL points to localhost; got APP_URL=%q", cfg.AppURL)
		}
	}

	// M48: Warn when SMTP is configured without TLS.
	if cfg.SMTPTLSMode == "none" && cfg.SMTPHost != "" {
		slog.Warn("SMTP_TLS=none: SMTP traffic is unencrypted — credentials and emails are transmitted in plaintext")
	}

	var err error
	cfg.Secrets, err = loadEncryptionKeys()
	if err != nil {
		return nil, err
	}
	if !cfg.Secrets.CanSeal() {
		slog.Warn("ENCRYPTION_KEY is not set, so passwords and keys cannot be stored. Generate: openssl rand -hex 32")
	}

	// L29: Validate STORAGE_BACKEND.
	if cfg.StorageBackend != "local" && cfg.StorageBackend != "s3" {
		return nil, fmt.Errorf("STORAGE_BACKEND must be 'local' or 's3', got %q", cfg.StorageBackend)
	}
	if err := normalizeDeploymentProfile(cfg); err != nil {
		return nil, err
	}
	if err := normalizeStorageMode(cfg); err != nil {
		return nil, err
	}
	if cfg.SharedStorage == "" {
		cfg.SharedStorage = "unknown"
	}
	switch cfg.SharedStorage {
	case "true", "false", "unknown":
	default:
		return nil, fmt.Errorf("SKADIA_SHARED_STORAGE must be 'true', 'false', or 'unknown', got %q", cfg.SharedStorage)
	}
	retentionDays, err := parseRetentionDays("BACKGROUND_JOB_RETENTION_DAYS", DefaultBackgroundJobRetentionDays)
	if err != nil {
		return nil, err
	}
	cfg.BackgroundJobRetentionDays = retentionDays
	reportRetentionDays, err := parseRetentionDays("BACKGROUND_JOB_REPORT_RETENTION_DAYS", DefaultBackgroundJobReportRetentionDays)
	if err != nil {
		return nil, err
	}
	cfg.BackgroundJobReportRetentionDays = reportRetentionDays
	leaseJobs, err := parseLeaseJobConcurrency()
	if err != nil {
		return nil, err
	}
	cfg.LeaseJobConcurrency = leaseJobs
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("SKADIA_OSM_INDEX_MAINTENANCE"))); v {
	case "", "on", "true":
		cfg.OSMIndexMaintenance = true
	case "off", "false":
		cfg.OSMIndexMaintenance = false
	default:
		return nil, fmt.Errorf("SKADIA_OSM_INDEX_MAINTENANCE must be 'on' or 'off', got %q", v)
	}
	if cfg.AccountMode, err = dbaccount.ParseMode(strings.ToLower(strings.TrimSpace(os.Getenv("SKADIA_ACCOUNT_MODE")))); err != nil {
		return nil, fmt.Errorf("SKADIA_ACCOUNT_MODE %w", err)
	}
	if err := cfg.takeServerLogins(); err != nil {
		return nil, err
	}
	cfg.TaskWorker = strings.TrimSpace(os.Getenv("SKADIA_TASK_WORKER"))
	cfg.TaskVolumes = strings.TrimSpace(os.Getenv("SKADIA_TASK_VOLUMES"))
	cfg.GeosearchOnlineURL = geosearchOnlineURL(os.Getenv("SKADIA_GEOSEARCH_ONLINE_URL"))
	if strings.TrimSpace(os.Getenv("SKADIA_REPLICA_COUNT")) != "" && cfg.APIReplicaCount < 1 {
		return nil, fmt.Errorf("SKADIA_REPLICA_COUNT must be >= 1, got %d", cfg.APIReplicaCount)
	}
	applyLocalGarageS3Fallbacks(cfg)
	if err := validateGDPRArtifactConfig(cfg); err != nil {
		return nil, err
	}
	if err := validateOfflineMapConfig(cfg); err != nil {
		return nil, err
	}

	if cfg.MLLLMBrokerToken == "" {
		cfg.MLLLMBrokerToken = cfg.MLCallbackSecret
	}
	if strings.TrimSpace(os.Getenv("S3_FORCE_PATH_STYLE")) == "" && isLocalGarageS3(cfg) {
		cfg.S3ForcePathStyle = true
	}

	if cfg.StorageBackend == "s3" {
		if cfg.S3Endpoint == "" {
			if isLocalGarageS3(cfg) {
				return nil, fmt.Errorf("S3_ENDPOINT (or GARAGE_ENDPOINT for local Garage) is required when STORAGE_BACKEND=s3")
			}
			return nil, fmt.Errorf("S3_ENDPOINT is required when STORAGE_BACKEND=s3")
		}
		if cfg.S3AccessKey == "" {
			if isLocalGarageS3(cfg) {
				return nil, fmt.Errorf("S3_ACCESS_KEY (or GARAGE_ACCESS_KEY for local Garage) is required when STORAGE_BACKEND=s3")
			}
			return nil, fmt.Errorf("S3_ACCESS_KEY is required when STORAGE_BACKEND=s3")
		}
		if cfg.S3SecretKey == "" {
			if isLocalGarageS3(cfg) {
				return nil, fmt.Errorf("S3_SECRET_KEY (or GARAGE_SECRET_KEY for local Garage) is required when STORAGE_BACKEND=s3")
			}
			return nil, fmt.Errorf("S3_SECRET_KEY is required when STORAGE_BACKEND=s3")
		}
	}

	// Validate TRUSTED_PROXY_CIDRS when set: reject malformed entries, zone IDs, and /0 wildcards.
	if err := validateTrustedProxyCIDRs(cfg.TrustedProxyCIDRs); err != nil {
		return nil, err
	}

	// Parse LLM_ALLOWED_ENDPOINTS; store error instead of aborting Load() so
	// maintenance subcommands (migrate, repair-*) can still run with a warning.
	if policy, err := model.ParseLLMEndpointAllowlist(cfg.LLMAllowedEndpointsRaw); err != nil {
		cfg.LLMAllowedEndpointsErr = err
		slog.Warn("invalid LLM_ALLOWED_ENDPOINTS configuration", "error", err)
	} else {
		cfg.LLMEndpointPolicy = policy
	}

	// Warn if deprecated LiteLLM or unused fallback LLM env vars are still injected
	// (e.g. direct/Kubernetes deployments; docker-compose no longer forwards them).
	for _, deprecated := range []string{"LITELLM_CONFIG_PATH", "LITELLM_INTERNAL_URL", "LLM_BASE_URL", "LLM_API_KEY", "LLM_API_KEY_FILE", "LLM_MODEL"} {
		if strings.TrimSpace(os.Getenv(deprecated)) != "" {
			slog.Warn("deprecated LLM environment variable is ignored; configure LLM providers in Admin Settings", "env", deprecated)
		}
	}

	// M21: Validate LIBRARY_BASE_PATH.
	if err := validateLibraryBasePath(cfg.LibraryBasePath); err != nil {
		return nil, err
	}

	return cfg, nil
}

func normalizeDeploymentProfile(cfg *Config) error {
	if cfg.DeploymentProfile == "" {
		cfg.DeploymentProfile = "full"
		cfg.DeploymentProfileSource = "implicit_legacy"
		return nil
	}
	switch cfg.DeploymentProfile {
	case "core", "full":
		cfg.DeploymentProfileSource = "env"
		return nil
	default:
		return fmt.Errorf("SKADIA_DEPLOYMENT_PROFILE must be 'core' or 'full', got %q", cfg.DeploymentProfile)
	}
}

func isLocalGarageS3(cfg *Config) bool {
	return cfg.StorageMode == "s3-local-garage"
}

func applyLocalGarageS3Fallbacks(cfg *Config) {
	if !isLocalGarageS3(cfg) {
		return
	}
	if cfg.S3Endpoint == "" {
		cfg.S3Endpoint = getEnvDefault("GARAGE_ENDPOINT", "http://garage:3900")
	}
	if cfg.S3AccessKey == "" {
		cfg.S3AccessKey = getSecret("GARAGE_ACCESS_KEY", "")
	}
	if cfg.S3SecretKey == "" {
		cfg.S3SecretKey = getSecret("GARAGE_SECRET_KEY", "")
	}
}

func normalizeStorageMode(cfg *Config) error {
	provider := strings.TrimSpace(os.Getenv("SKADIA_S3_PROVIDER"))
	rawBackend := strings.TrimSpace(os.Getenv("STORAGE_BACKEND"))
	legacyGarageEndpoint := strings.TrimSpace(os.Getenv("GARAGE_ENDPOINT"))
	endpointForLegacyDetection := cfg.S3Endpoint
	if endpointForLegacyDetection == "" {
		endpointForLegacyDetection = legacyGarageEndpoint
	}
	if provider != "" && provider != "local-garage" && provider != "external" {
		return fmt.Errorf("SKADIA_S3_PROVIDER must be 'local-garage' or 'external', got %q", provider)
	}

	if cfg.StorageMode == "" {
		switch cfg.StorageBackend {
		case "local":
			cfg.StorageMode = "local"
		case "s3":
			switch {
			case provider == "local-garage":
				cfg.StorageMode = "s3-local-garage"
			case provider == "external":
				cfg.StorageMode = "s3-external"
			case isLocalGarageEndpoint(endpointForLegacyDetection):
				cfg.StorageMode = "s3-local-garage"
			default:
				cfg.StorageMode = "s3-external"
			}
		}
	} else {
		switch cfg.StorageMode {
		case "local", "s3-local-garage", "s3-external":
		default:
			return fmt.Errorf("SKADIA_STORAGE_MODE must be 'local', 's3-local-garage', or 's3-external', got %q", cfg.StorageMode)
		}
	}

	expectedBackend := "local"
	if cfg.StorageMode != "local" {
		expectedBackend = "s3"
	}
	if rawBackend == "" {
		cfg.StorageBackend = expectedBackend
	}
	if cfg.StorageBackend != expectedBackend {
		return fmt.Errorf("SKADIA_STORAGE_MODE=%s requires STORAGE_BACKEND=%s, got %s", cfg.StorageMode, expectedBackend, cfg.StorageBackend)
	}

	switch cfg.StorageMode {
	case "local":
		if provider != "" {
			return fmt.Errorf("SKADIA_S3_PROVIDER must be empty when SKADIA_STORAGE_MODE=local")
		}
	case "s3-local-garage":
		if provider == "external" {
			return fmt.Errorf("SKADIA_S3_PROVIDER=external conflicts with SKADIA_STORAGE_MODE=s3-local-garage")
		}
		if cfg.S3Endpoint == "" {
			cfg.S3Endpoint = getEnvDefault("GARAGE_ENDPOINT", "http://garage:3900")
		}
		if cfg.S3Region == "" {
			cfg.S3Region = "us-east-1"
		}
	case "s3-external":
		if provider == "local-garage" {
			return fmt.Errorf("SKADIA_S3_PROVIDER=local-garage conflicts with SKADIA_STORAGE_MODE=s3-external")
		}
		if isLocalGarageEndpoint(cfg.S3Endpoint) {
			return fmt.Errorf("SKADIA_STORAGE_MODE=s3-external cannot use local Garage endpoint %q", cfg.S3Endpoint)
		}
		if cfg.S3Region == "" {
			return fmt.Errorf("S3_REGION is required when SKADIA_STORAGE_MODE=s3-external")
		}
	}

	return nil
}

func isLocalGarageEndpoint(endpoint string) bool {
	normalized := strings.TrimRight(strings.TrimSpace(strings.ToLower(endpoint)), "/")
	return normalized == "http://garage:3900" || normalized == "https://garage:3900" || normalized == "http://localhost:3900" || normalized == "http://127.0.0.1:3900"
}

func validateGDPRArtifactConfig(cfg *Config) error {
	switch cfg.GDPRArtifactBackend {
	case "auto", "local", "s3":
	default:
		return fmt.Errorf("GDPR_ARTIFACT_BACKEND must be 'auto', 'local' or 's3', got %q", cfg.GDPRArtifactBackend)
	}
	if err := validateArtifactBasePath("EXPORTS_BASE_PATH", cfg.ExportsBasePath); err != nil {
		return err
	}
	if err := validateArtifactBasePath("IMPORTS_BASE_PATH", cfg.ImportsBasePath); err != nil {
		return err
	}
	if cfg.S3BucketExports == "" {
		return fmt.Errorf("S3_BUCKET_EXPORTS must not be empty")
	}
	if cfg.S3BucketImports == "" {
		return fmt.Errorf("S3_BUCKET_IMPORTS must not be empty")
	}
	cfg.S3ExportsPrefix = strings.Trim(strings.TrimSpace(cfg.S3ExportsPrefix), "/")
	cfg.S3ImportsPrefix = strings.Trim(strings.TrimSpace(cfg.S3ImportsPrefix), "/")
	if cfg.S3BucketExports == cfg.S3BucketImports {
		if err := storagecleanup.ValidateTransferPrefixes(storagecleanup.S3Prefix(cfg.S3ExportsPrefix), storagecleanup.S3Prefix(cfg.S3ImportsPrefix)); err != nil {
			return err
		}
	}
	if cfg.GDPRExportMultipartThresholdBytes <= 0 {
		return fmt.Errorf("GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES must be positive")
	}
	if cfg.GDPRExportPartTargetBytes <= 0 {
		return fmt.Errorf("GDPR_EXPORT_PART_TARGET_BYTES must be positive")
	}
	if cfg.GDPRExportPartWarnBytes <= 0 {
		return fmt.Errorf("GDPR_EXPORT_PART_WARN_BYTES must be positive")
	}
	if cfg.GDPRMultipartMaxParts < 1 || cfg.GDPRMultipartMaxParts > 256 {
		return fmt.Errorf("GDPR_MULTIPART_MAX_PARTS must be between 1 and 256")
	}
	if cfg.GDPRArtifactLocalQuotaBytes < 0 {
		return fmt.Errorf("GDPR_ARTIFACT_LOCAL_QUOTA_BYTES must not be negative")
	}
	if cfg.GDPRArtifactLocalMinFreeBytes <= 0 {
		return fmt.Errorf("GDPR_ARTIFACT_LOCAL_MIN_FREE_BYTES must be positive")
	}
	if cfg.GDPRArtifactUserActiveBytes <= 0 {
		return fmt.Errorf("GDPR_ARTIFACT_USER_ACTIVE_BYTES must be positive")
	}
	if cfg.GDPRArtifactS3QuotaBytes < 0 {
		return fmt.Errorf("GDPR_ARTIFACT_S3_QUOTA_BYTES must not be negative")
	}
	if cfg.GDPRImportStagingQuotaBytes <= 0 {
		return fmt.Errorf("GDPR_IMPORT_STAGING_QUOTA_BYTES must be positive")
	}
	return nil
}

// DefaultOfflineMapUpstreamURL is the base URL of the public daily archive
// builds; a build named YYYYMMDD lives at <base>/YYYYMMDD.pmtiles.
const DefaultOfflineMapUpstreamURL = "https://build.protomaps.com"

// OfflineMapStoreKind resolves OFFLINE_MAP_STORE to "local" or "s3". "auto"
// picks the bucket only for the bundled object store: with an external S3
// backend every uncached tile read would be a paid request and setup does not
// create the bucket, so external deployments opt in with "s3".
func (c *Config) OfflineMapStoreKind() string {
	switch c.OfflineMapStore {
	case "local", "s3":
		return c.OfflineMapStore
	default:
		if isLocalGarageS3(c) {
			return "s3"
		}
		return "local"
	}
}

func validateOfflineMapConfig(cfg *Config) error {
	if cfg.OfflineMapStore == "" {
		cfg.OfflineMapStore = "auto"
	}
	switch cfg.OfflineMapStore {
	case "auto", "local", "s3":
	default:
		return fmt.Errorf("OFFLINE_MAP_STORE must be 'auto', 'local' or 's3', got %q", cfg.OfflineMapStore)
	}
	clean := filepath.Clean(strings.TrimSpace(cfg.OfflineMapDir))
	if cfg.OfflineMapDir == "" || !filepath.IsAbs(clean) || clean == "/" {
		return fmt.Errorf("OFFLINE_MAP_DIR must be an absolute directory other than /, got %q", cfg.OfflineMapDir)
	}
	cfg.OfflineMapDir = clean
	cfg.S3BucketOfflineMap = strings.TrimSpace(cfg.S3BucketOfflineMap)
	if cfg.S3BucketOfflineMap == "" {
		return fmt.Errorf("S3_BUCKET_OFFLINE_MAP must not be empty")
	}
	if cfg.OfflineMapStoreKind() == "s3" {
		switch {
		case cfg.S3Endpoint == "":
			return fmt.Errorf("S3_ENDPOINT is required when OFFLINE_MAP_STORE resolves to s3")
		case cfg.S3AccessKey == "":
			return fmt.Errorf("S3_ACCESS_KEY is required when OFFLINE_MAP_STORE resolves to s3")
		case cfg.S3SecretKey == "":
			return fmt.Errorf("S3_SECRET_KEY is required when OFFLINE_MAP_STORE resolves to s3")
		}
	}
	upstream := strings.TrimRight(strings.TrimSpace(cfg.OfflineMapUpstreamURL), "/")
	u, err := url.Parse(upstream)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("OFFLINE_MAP_UPSTREAM_URL must be an http(s) base URL without query or fragment, got %q", cfg.OfflineMapUpstreamURL)
	}
	cfg.OfflineMapUpstreamURL = upstream
	return nil
}

func validateArtifactBasePath(key, p string) error {
	if p == "" {
		return fmt.Errorf("%s must not be empty", key)
	}
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) {
		return fmt.Errorf("%s must be absolute, got %q", key, p)
	}
	blocked := []string{
		"/", "/etc", "/var", "/usr", "/home",
		"/tmp", "/proc", "/sys", "/dev", "/root",
		"/bin", "/sbin", "/boot", "/run", "/data",
	}
	for _, dangerous := range blocked {
		if clean == dangerous {
			return fmt.Errorf("%s must not be %q", key, dangerous)
		}
	}
	if !strings.HasPrefix(clean, "/data/") && !strings.HasPrefix(clean, "/srv/") && !strings.HasPrefix(clean, "/var/lib/") {
		return fmt.Errorf("%s must be under /data/, /srv/ or /var/lib/, got %q", key, p)
	}
	return nil
}

// validateLibraryBasePath ensures the library path is safe and absolute.
func validateLibraryBasePath(p string) error {
	if p == "" {
		return fmt.Errorf("LIBRARY_BASE_PATH must not be empty")
	}
	// Canonicalize before any checks to defeat traversal like /data/../etc.
	p = filepath.Clean(p)
	if p[0] != '/' {
		return fmt.Errorf("LIBRARY_BASE_PATH must be absolute, got %q", p)
	}
	blocked := []string{
		"/", "/etc", "/var", "/usr", "/home",
		"/tmp", "/proc", "/sys", "/dev", "/root",
		"/bin", "/sbin", "/boot", "/run",
		"/data",
	}
	for _, dangerous := range blocked {
		if p == dangerous {
			return fmt.Errorf("LIBRARY_BASE_PATH must not be %q", dangerous)
		}
	}
	// Require the path to be under /data/ or /srv/ to prevent accidental
	// use of arbitrary system directories.
	if !strings.HasPrefix(p, "/data/") && !strings.HasPrefix(p, "/srv/") && !strings.HasPrefix(p, "/var/lib/") {
		return fmt.Errorf("LIBRARY_BASE_PATH must be under /data/, /srv/ or /var/lib/, got %q", p)
	}
	return nil
}

func loadEncryptionKeys() (*secretstore.Ring, error) {
	keys := secretstore.KeysFrom(func(variable string) string { return getSecret(variable, "") })
	if keys.Current == "" {
		// Check only for presence. Retired secret files need not be mounted.
		for _, name := range []string{"SETTINGS_ENCRYPTION_KEY", "OAUTH_ENCRYPTION_KEY", "LLM_ENCRYPTION_KEY", "KOMOOT_ENCRYPTION_KEY"} {
			for _, suffix := range []string{"_FILE", ""} {
				if os.Getenv(name+suffix) != "" {
					return nil, fmt.Errorf("%[1]s is retired: set ENCRYPTION_KEY%[2]s to the value of %[1]s or run scripts/setup.sh. "+
						"Before upgrading, convert older values with all original keys using a compatible revision such as d80cdfd79c", name+suffix, suffix)
				}
			}
		}
	}
	return secretstore.NewRing(keys)
}

// getSecret reads a secret from either KEY_FILE (file path) or KEY (direct value).
// _FILE takes precedence. The file content is trimmed of leading/trailing whitespace.
// When _FILE is set, the file MUST be readable — falling back to the direct env var
// silently would be a security risk (operator thinks they use file secrets but actually
// uses a potentially compromised env var).
func getSecret(key, defaultValue string) string {
	if filePath := os.Getenv(key + "_FILE"); filePath != "" {
		filePath = filepath.Clean(filePath)
		if !filepath.IsAbs(filePath) {
			slog.Error("FATAL: secret file path must be absolute",
				"key", key+"_FILE", "path", filePath)
			os.Exit(1)
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			slog.Error("FATAL: secret file unreadable — refusing to fall back to env var",
				"key", key+"_FILE", "path", filePath, "error", err)
			os.Exit(1)
		}
		v := strings.TrimSpace(string(data))
		if v == "" {
			slog.Error("FATAL: secret file is empty", "key", key+"_FILE", "path", filePath)
			os.Exit(1)
		}
		return v
	}
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultValue
}

func getEnvDefault(key, defaultValue string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultValue
}

func parseIntDefault(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return defaultVal
	}
	return v
}

// parseRetentionDays reads a retention period in whole days from env var
// key: unset means def, 0 disables the cleanup, and values outside
// 0..MaxBackgroundJobRetentionDays are rejected.
func parseRetentionDays(key string, def int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 || days > MaxBackgroundJobRetentionDays {
		return 0, fmt.Errorf("%s must be a whole number of days from 0 (disabled) to %d, got %q", key, MaxBackgroundJobRetentionDays, raw)
	}
	return days, nil
}

// parseLeaseJobConcurrency reads LEASE_JOB_CONCURRENCY: unset means
// DefaultLeaseJobConcurrency; values outside
// MinLeaseJobConcurrency..MaxLeaseJobConcurrency are rejected.
func parseLeaseJobConcurrency() (int, error) {
	const key = "LEASE_JOB_CONCURRENCY"
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return DefaultLeaseJobConcurrency, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < MinLeaseJobConcurrency || n > MaxLeaseJobConcurrency {
		return 0, fmt.Errorf("%s must be a whole number from %d to %d, got %q", key, MinLeaseJobConcurrency, MaxLeaseJobConcurrency, raw)
	}
	return n, nil
}

func parseInt64Default(s string, defaultVal int64) int64 {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return defaultVal
	}
	return v
}

func parseMaxStorageBytes(s string, defaultVal int64) int64 {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		slog.Warn("MAX_USER_STORAGE_BYTES parse error, using default", "value", s, "default", defaultVal)
		return defaultVal
	}
	return v
}

func parseColonList(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(s, ":") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		part = filepath.Clean(part)
		if !filepath.IsAbs(part) {
			slog.Warn("IMPORT_ALLOWED_DIRS: ignoring non-absolute entry", "entry", part)
			continue
		}
		out = append(out, part)
	}
	return out
}

func parseMaxUploadSize(s string, defaultVal int64) int64 {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		slog.Warn("MAX_UPLOAD_SIZE parse error, using default", "value", s, "default", defaultVal)
		return defaultVal
	}
	return v
}

// validateTrustedProxyCIDRs ensures every entry in TRUSTED_PROXY_CIDRS is a valid
// CIDR prefix or bare IP without IPv6 zone IDs and rejects /0 wildcards (0.0.0.0/0, ::/0).
func validateTrustedProxyCIDRs(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if p, err := netip.ParsePrefix(entry); err == nil {
			if p.Addr().Zone() != "" {
				return fmt.Errorf("TRUSTED_PROXY_CIDRS entry %q must not include an IPv6 zone ID", entry)
			}
			bits := p.Bits()
			if p.Addr().Is4In6() && bits >= 96 {
				bits -= 96
			}
			if bits == 0 {
				return fmt.Errorf("TRUSTED_PROXY_CIDRS entry %q must not use a /0 wildcard prefix", entry)
			}
			continue
		}
		if addr, err := netip.ParseAddr(entry); err == nil {
			if addr.Zone() != "" {
				return fmt.Errorf("TRUSTED_PROXY_CIDRS entry %q must not include an IPv6 zone ID", entry)
			}
			continue
		}
		return fmt.Errorf("TRUSTED_PROXY_CIDRS contains invalid CIDR or IP %q", entry)
	}
	return nil
}

// geosearchOnlineURL resolves SKADIA_GEOSEARCH_ONLINE_URL (see
// Config.GeosearchOnlineURL). An invalid URL turns online search off rather
// than failing the start: the search works without it.
func geosearchOnlineURL(raw string) string {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return geocoding.DefaultPhotonSearchURL
	case strings.EqualFold(raw, "off"):
		return ""
	}
	if err := geocoding.ValidateOperatorURL(raw); err != nil {
		slog.Warn("SKADIA_GEOSEARCH_ONLINE_URL is invalid; online place search is off", "error", err)
		return ""
	}
	return raw
}
