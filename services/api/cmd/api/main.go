package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	agenttools "github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/analytics"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	mlpkg "github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

const (
	metricsAddrEnv             = "SKADIA_METRICS_ADDR"
	importLogProcessingTimeout = 30 * time.Minute
)

func exitIfMaintenanceMode(ctx context.Context, pool *pgxpool.Pool) {
	var maintenanceValue string
	var maintenanceSetAt time.Time
	err := pool.QueryRow(ctx,
		`SELECT value, set_at FROM system_flags WHERE key = 'maintenance_mode' AND expires_at > NOW()`).Scan(&maintenanceValue, &maintenanceSetAt)
	if err == nil {
		slog.Error("maintenance mode active — server cannot start",
			"reason", maintenanceValue,
			"set_at", maintenanceSetAt,
			"help", "Complete the storage migration or see docs for recovery steps")
		os.Exit(1)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "42P01" {
		return
	}
	slog.Error("failed to check maintenance mode", "error", err)
	os.Exit(1)
}

func main() {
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

	// ── migrate-storage subcommand ─────────────────────────────────────────────
	// Usage: api migrate-storage -target=s3 [-dry-run] [-batch-size=100]
	//                                        [-workers=1] [-cleanup-source]
	// Must run BEFORE the HTTP server starts (offline migration).
	if len(os.Args) > 1 && os.Args[1] == "migrate-storage" {
		fs := flag.NewFlagSet("migrate-storage", flag.ExitOnError)
		target := fs.String("target", "", "Target backend: 'local' or 's3' (required)")
		dryRun := fs.Bool("dry-run", false, "List files and check reachability without copying")
		batchSize := fs.Int("batch-size", 100, "Files per batch")
		workers := fs.Int("workers", 1, "Parallel workers (each buffers up to 500 MB for S3)")
		cleanupSource := fs.Bool("cleanup-source", false, "Verify source is empty after migration")
		if err := fs.Parse(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: flag parse error: %v\n", err)
			os.Exit(1)
		}
		if *workers > 16 {
			fmt.Fprintf(os.Stderr, "migrate-storage: max 16 workers supported, got %d\n", *workers)
			os.Exit(1)
		}
		if *target == "" {
			fmt.Fprintf(os.Stderr, "migrate-storage: -target is required (use 'local' or 's3')\n")
			fs.Usage()
			os.Exit(1)
		}
		if *target != "local" && *target != "s3" {
			fmt.Fprintf(os.Stderr, "migrate-storage: -target must be 'local' or 's3', got %q\n", *target)
			os.Exit(1)
		}

		// Load config + DB (migrations included).
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: config load failed: %v\n", err)
			os.Exit(1)
		}
		ctx := context.Background()
		db, err := database.New(ctx, cfg.DatabaseURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: database connect failed: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		if err := migrate.Run(ctx, db.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: migrations failed: %v\n", err)
			os.Exit(1)
		}
		if err := shadowfs.CanonicalizeParentTypes(ctx, db.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: canonicalize parent_type failed: %v\n", err)
			os.Exit(1)
		}

		// Build backends.
		var localBE, s3BE shadowfs.StorageBackend
		if cfg.LibraryBasePath != "" {
			localBE = shadowfs.NewLocalBackend(cfg.LibraryBasePath)
		}
		if cfg.S3Endpoint != "" {
			s3BE = shadowfs.NewS3Backend(cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey,
				cfg.S3Bucket, cfg.S3Region, cfg.S3ForcePathStyle)
		}

		// Determine source/target backends.
		var srcBE, tgtBE shadowfs.StorageBackend
		switch *target {
		case "s3":
			srcBE, tgtBE = localBE, s3BE
		case "local":
			srcBE, tgtBE = s3BE, localBE
		}
		if srcBE == nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: source backend not configured\n")
			os.Exit(1)
		}
		if tgtBE == nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: target backend not configured\n")
			os.Exit(1)
		}

		store := shadowfs.NewUnifiedShadowFS(db.Pool, localBE, s3BE, *target,
			cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), nil,
			cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
			cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)

		migrSettingsStore := settings.NewSettingsStore(db, cfg.SettingsEncryptionKey, cfg.StorageBackend)

		if err := shadowfs.RunMigrateStorage(
			ctx, db.Pool,
			srcBE, tgtBE, *target,
			store.BucketFor,
			cfg.LibraryBasePath,
			shadowfs.NewSchemaRenderer(),
			migrSettingsStore,
			*dryRun, *batchSize, *workers, *cleanupSource,
		); err != nil {
			fmt.Fprintf(os.Stderr, "migrate-storage: FAILED: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// ── repair-registry subcommand ─────────────────────────────────────────────
	// Usage: api repair-registry
	// Fills size_bytes=0 and file_hash IS NULL entries in user_files by reading
	// each file from its registered backend. Rows for missing files are skipped.
	if len(os.Args) > 1 && os.Args[1] == "repair-registry" {
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "repair-registry: config load failed: %v\n", err)
			os.Exit(1)
		}
		ctx := context.Background()
		db, err := database.New(ctx, cfg.DatabaseURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "repair-registry: database connect failed: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		if err := migrate.Run(ctx, db.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "repair-registry: migrations failed: %v\n", err)
			os.Exit(1)
		}

		var localBE, s3BE shadowfs.StorageBackend
		if cfg.LibraryBasePath != "" {
			localBE = shadowfs.NewLocalBackend(cfg.LibraryBasePath)
		}
		if cfg.S3Endpoint != "" {
			s3BE = shadowfs.NewS3Backend(cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey,
				cfg.S3Bucket, cfg.S3Region, cfg.S3ForcePathStyle)
		}

		store := shadowfs.NewUnifiedShadowFS(db.Pool, localBE, s3BE, "s3",
			cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), nil,
			cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
			cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)

		if err := shadowfs.RunRepairRegistry(ctx, db.Pool, localBE, s3BE, store.BucketFor); err != nil {
			fmt.Fprintf(os.Stderr, "repair-registry: FAILED: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// ── ensure-osm-indexes subcommand ──────────────────────────────────────────
	// Usage: api ensure-osm-indexes [-print-sql]
	// Builds the required indexes of the OSM tables that are missing and
	// rebuilds invalid ones (CREATE INDEX CONCURRENTLY), the same run the API
	// starts in the background. Idempotent. It never migrates: the schema
	// must already be current. -print-sql prints the equivalent psql script
	// (plain CREATE INDEX) without connecting.
	// Exit codes: 0 done (missing tables or columns do not count as errors),
	// 75 (EX_TEMPFAIL) try again later (database unreachable, schema not yet
	// migrated to this binary's version, maintenance lock held, region import
	// running, connection lost), 1 failure (an index could not be built, a
	// name is taken, duplicates block a unique index, or invalid
	// configuration).
	if len(os.Args) > 1 && os.Args[1] == "ensure-osm-indexes" {
		const exTempFail = 75
		fs := flag.NewFlagSet("ensure-osm-indexes", flag.ExitOnError)
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "Usage: api ensure-osm-indexes [-print-sql]")
			fmt.Fprintln(fs.Output(), "Builds missing required OSM indexes. Exit codes: 0 done, 75 try again later (database unreachable, schema not current, lock held, import running), 1 failure.")
			fs.PrintDefaults()
		}
		printSQL := fs.Bool("print-sql", false, "Print the psql script that builds missing indexes and exit")
		if err := fs.Parse(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "ensure-osm-indexes: flag parse error: %v\n", err)
			os.Exit(1)
		}
		if *printSQL {
			fmt.Print(osm.RequiredIndexesSQL())
			os.Exit(0)
		}
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "ensure-osm-indexes: config load failed: %v\n", err)
			os.Exit(1)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		db, err := database.New(ctx, cfg.DatabaseURL)
		if err != nil {
			stop()
			fmt.Fprintf(os.Stderr, "ensure-osm-indexes: database connect failed: %v\n", err)
			os.Exit(exTempFail)
		}
		code := func() int {
			defer stop()
			defer db.Close()
			if err := migrate.RequireCurrentSchema(ctx, db.Pool); err != nil {
				fmt.Fprintf(os.Stderr, "ensure-osm-indexes: %v\n", err)
				return exTempFail
			}
			res, err := osm.EnsureRequiredIndexes(ctx, db.Pool)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ensure-osm-indexes: stopped: %v\n", err)
				return exTempFail
			}
			if res.Skipped != "" {
				fmt.Fprintf(os.Stderr, "ensure-osm-indexes: skipped (%s), try again later\n", res.Skipped)
				return exTempFail
			}
			fmt.Fprintf(os.Stderr, "ensure-osm-indexes: present=%d created=%d rebuilt=%d table_missing=%d column_missing=%d name_conflict=%d unique_violation=%d failed=%d\n",
				res.Actions[osm.IndexPresent], res.Actions[osm.IndexCreated], res.Actions[osm.IndexRebuilt],
				res.Actions[osm.IndexTableMissing], res.Actions[osm.IndexColumnMissing], res.Actions[osm.IndexNameConflict],
				res.Actions[osm.IndexUniqueViolation], res.Actions[osm.IndexFailed])
			if res.Failed() {
				return 1
			}
			return 0
		}()
		os.Exit(code)
	}

	// ── repair-activity-formats subcommand ─────────────────────────────────────
	// Usage: api repair-activity-formats [-dry-run] [-user=<uuid>]
	// Sets original_file_format of activities with a stored original to the
	// format recognised in the file content where the two differ. Idempotent.
	// It never migrates: the schema must already be current. Reprocess the
	// relabeled activities afterwards so their data is re-parsed. Exits 1 when
	// any stored original could not be read.
	if len(os.Args) > 1 && os.Args[1] == "repair-activity-formats" {
		fs := flag.NewFlagSet("repair-activity-formats", flag.ExitOnError)
		dryRun := fs.Bool("dry-run", false, "Report affected activities without changing them")
		userFlag := fs.String("user", "", "Limit the repair to one user ID (default: all users)")
		if err := fs.Parse(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: flag parse error: %v\n", err)
			os.Exit(1)
		}
		userID := ""
		if *userFlag != "" {
			parsed, err := uuid.Parse(*userFlag)
			if err != nil {
				fmt.Fprintf(os.Stderr, "repair-activity-formats: -user must be a UUID: %v\n", err)
				os.Exit(1)
			}
			userID = parsed.String()
		}
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: config load failed: %v\n", err)
			os.Exit(1)
		}
		ctx := context.Background()
		db, err := database.New(ctx, cfg.DatabaseURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: database connect failed: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		if err := migrate.RequireCurrentSchema(ctx, db.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: %v\n", err)
			os.Exit(1)
		}

		var localBE, s3BE shadowfs.StorageBackend
		if cfg.LibraryBasePath != "" {
			localBE = shadowfs.NewLocalBackend(cfg.LibraryBasePath)
		}
		if cfg.S3Endpoint != "" {
			s3BE = shadowfs.NewS3Backend(cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey,
				cfg.S3Bucket, cfg.S3Region, cfg.S3ForcePathStyle)
		}
		store := shadowfs.NewUnifiedShadowFS(db.Pool, localBE, s3BE, cfg.StorageBackend,
			cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), nil,
			cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
			cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)

		stats, err := importutil.RepairActivityFileFormats(ctx, db.Pool, store, userID, *dryRun)
		fmt.Fprintf(os.Stderr, "repair-activity-formats: checked=%d relabeled=%d unreadable=%d dry_run=%t\n",
			stats.Checked, stats.Repaired, stats.Errors, *dryRun)
		for transition, n := range stats.Relabels {
			fmt.Fprintf(os.Stderr, "repair-activity-formats:   %s: %d\n", transition, n)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: FAILED: %v\n", err)
			os.Exit(1)
		}
		if stats.Errors > 0 {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: %d stored originals could not be read; see the log\n", stats.Errors)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// ── build-coverage subcommand ─────────────────────────────────────────────
	// Usage: api build-coverage [--layer=noise] [--region=austria] [--tile=47,8] [--workers=4]
	if len(os.Args) > 1 && os.Args[1] == "build-coverage" {
		fs := flag.NewFlagSet("build-coverage", flag.ExitOnError)
		layer := fs.String("layer", "", "Build only this layer")
		tile := fs.String("tile", "", "Build only this tile (lat,lon)")
		region := fs.String("region", "", "Region name (e.g. austria, germany, switzerland)")
		workers := fs.Int("workers", 4, "Parallel workers")
		if err := fs.Parse(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "build-coverage: flag parse error: %v\n", err)
			os.Exit(1)
		}

		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "build-coverage: config load failed: %v\n", err)
			os.Exit(1)
		}
		ctx := context.Background()
		db, err := database.New(ctx, cfg.DatabaseURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "build-coverage: database connect failed: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		if err := migrate.Run(ctx, db.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "build-coverage: migrations failed: %v\n", err)
			os.Exit(1)
		}

		opts := coverage.BuildCoverageOptions{
			BaseDir: filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage"),
			Layer:   *layer,
			Region:  *region,
			Workers: *workers,
		}
		if *region != "" {
			reg, ok := osm.RegionByID(*region)
			if !ok {
				fmt.Fprintf(os.Stderr, "build-coverage: unknown region %q (use region name, e.g. austria, germany, switzerland)\n", *region)
				os.Exit(1)
			}
			opts.RegionBBox = [4]float64{reg.MinLat, reg.MinLon, reg.MaxLat, reg.MaxLon}
		}
		if *tile != "" {
			var lat, lon int
			if _, err := fmt.Sscanf(*tile, "%d,%d", &lat, &lon); err != nil {
				fmt.Fprintf(os.Stderr, "build-coverage: invalid --tile format, expected lat,lon: %v\n", err)
				os.Exit(1)
			}
			opts.TileLat = lat
			opts.TileLon = lon
			opts.SingleTile = true
		}

		if err := coverage.RunBuildCoverage(ctx, db.Pool, opts, func(current, total int64) {
			slog.Info("progress", "current", current, "total", total)
		}); err != nil {
			slog.Error("build-coverage failed", "error", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// ── import subcommand ──────────────────────────────────────────────────────
	// Usage: api import --archive <path> --target-user <uuid>
	// Imports a GDPR export ZIP or directory into an existing user account.
	// The target account must have no existing activities or uploaded files.
	if len(os.Args) > 1 && os.Args[1] == "import" {
		fs := flag.NewFlagSet("import", flag.ExitOnError)
		archivePath := fs.String("archive", "", "Path to export ZIP or directory (required)")
		targetUser := fs.String("target-user", "", "Target user UUID (required)")
		if err := fs.Parse(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "import: flag parse error: %v\n", err)
			os.Exit(1)
		}

		if *archivePath == "" || *targetUser == "" {
			fmt.Fprintln(os.Stderr, "Usage: api import --archive <path> --target-user <uuid>")
			os.Exit(1)
		}

		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "import: config load failed: %v\n", err)
			os.Exit(1)
		}
		ctx := context.Background()
		db, err := database.New(ctx, cfg.DatabaseURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import: database connect failed: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		if err := migrate.Run(ctx, db.Pool); err != nil {
			fmt.Fprintf(os.Stderr, "import: migrations failed: %v\n", err)
			os.Exit(1)
		}
		settingsStore := settings.NewSettingsStore(db, cfg.SettingsEncryptionKey, cfg.StorageBackend)

		var localBE, s3BE shadowfs.StorageBackend
		if cfg.LibraryBasePath != "" {
			localBE = shadowfs.NewLocalBackend(cfg.LibraryBasePath)
		}
		if cfg.S3Endpoint != "" {
			s3BE = shadowfs.NewS3Backend(cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey,
				cfg.S3Bucket, cfg.S3Region, cfg.S3ForcePathStyle)
		}

		sfs := shadowfs.NewUnifiedShadowFS(db.Pool, localBE, s3BE, cfg.StorageBackend,
			cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), settingsStore,
			cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
			cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)

		source, err := dataimport.OpenSource(*archivePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import: open source failed: %v\n", err)
			os.Exit(1)
		}
		defer source.Close()

		engine := &dataimport.Engine{
			DB:            db.Pool,
			ShadowFS:      sfs,
			SettingsStore: settingsStore,
			Config: dataimport.EngineConfig{
				StorageBackend:  cfg.StorageBackend,
				LibraryBasePath: cfg.LibraryBasePath,
				MaxStorageBytes: cfg.MaxUserStorageBytes,
			},
		}

		vr, err := engine.ValidateAccount(ctx, *targetUser)
		if err != nil {
			fmt.Fprintf(os.Stderr, "import: ValidateAccount failed: %v\n", err)
			os.Exit(1)
		}
		if !vr.CanImport {
			fmt.Fprintf(os.Stderr, "import: %s\n", vr.Warnings[0])
			os.Exit(1)
		}

		result, err := engine.RunImport(ctx, dataimport.ImportInput{
			Source:       source,
			TargetUserID: *targetUser,
			OnProgress: func(ev dataimport.ProgressEvent) {
				fmt.Fprintf(os.Stderr, "\r[Phase %d/%d] %s", ev.Phase, ev.PhasesTotal, ev.Message)
			},
		})
		fmt.Fprintln(os.Stderr) // newline after progress

		if result != nil {
			fmt.Printf("Imported: %d entities, %d files (%d bytes)\n",
				result.EntitiesImported, result.FilesImported, result.BytesImported)
			fmt.Printf("Skipped: %d, Failed: %d\n", result.EntitiesSkipped, result.EntitiesFailed)
			for _, w := range result.Warnings {
				fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
			}
			for _, e := range result.Errors {
				fmt.Fprintf(os.Stderr, "ERROR [phase %d, table %s, row %d]: %s\n",
					e.Phase, e.Table, e.RowIndex, e.Error)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Import failed: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// L69: pprof server gated behind ENABLE_PPROF=true to avoid unintentional exposure.
	if os.Getenv("ENABLE_PPROF") == "true" {
		go func() {
			slog.Info("pprof server listening", "addr", "127.0.0.1:6060")
			if err := http.ListenAndServe("127.0.0.1:6060", nil); err != nil {
				slog.Error("pprof server failed", "error", err)
			}
		}()
	}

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

	webhookPolicy, err := automation.ParseWebhookEndpointPolicy(cfg.WebhookAllowedEndpoints)
	if err != nil {
		slog.Error("invalid WEBHOOK_ALLOWED_ENDPOINTS — server cannot start", "error", err)
		os.Exit(1)
	}
	automation.SetDefaultWebhookPolicy(webhookPolicy)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Database
	db, err := database.New(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	exitIfMaintenanceMode(ctx, db.Pool)

	// Run database migrations
	if err := migrate.Run(ctx, db.Pool); err != nil {
		slog.Error("failed to run migrations", "error", err)
		os.Exit(1)
	}
	if devReconcile, err := db.ReconcileDevAuthUser(ctx, cfg.DevAuth); err != nil {
		slog.Error("failed to reconcile dev auth user", "error", err)
		os.Exit(1)
	} else if devReconcile != database.DevUserReconcileAbsent && devReconcile != database.DevUserReconcilePreserved {
		slog.Info("dev auth user reconciled", "dev_auth", cfg.DevAuth, "action", devReconcile)
	}
	// The tile server connects as skadia_tiles, which the migrations create
	// without a password. It starts only after the API is healthy, so the
	// password from TILES_DATABASE_URL is in place before its first login.
	// Tiles are optional: a failure is logged and the API keeps starting.
	if cfg.TilesDatabaseURL == "" {
		slog.Info("TILES_DATABASE_URL not set; the API does not manage the tile server role password")
	} else if applied, err := db.EnsureTilesRolePassword(ctx, cfg.TilesDatabaseURL); err != nil {
		slog.Error("failed to set the tile server role password; the tile server cannot log in", "role", database.TilesRoleName, "error", err)
	} else if !applied {
		slog.Warn("TILES_DATABASE_URL does not name the tile server role with a password; no role password was changed", "role", database.TilesRoleName)
	} else if database.TilesPasswordMatchesOwner(cfg.DatabaseURL, cfg.TilesDatabaseURL) {
		// docker-compose.yml falls back to POSTGRES_PASSWORD until
		// TILES_DB_PASSWORD is set, which hands the owner password to the
		// tile server container.
		slog.Warn("the tile server role uses the database owner password; run scripts/setup.sh or set TILES_DB_PASSWORD to give it its own password", "role", database.TilesRoleName)
	}
	courseEligibilityProjectionReady := &atomic.Bool{}
	if cfg.ReadonlyDatabaseURL != "" {
		if err := db.OpenReadonly(ctx, cfg.ReadonlyDatabaseURL); err != nil {
			if !database.IsReadonlyAuthError(err) {
				slog.Error("failed to connect to readonly database", "error", err)
				os.Exit(1)
			}
			slog.Warn("readonly database connection failed; synchronizing skadia_readonly password and retrying", "error", err)
			if syncErr := db.EnsureReadonlyRolePassword(ctx, cfg.ReadonlyDatabaseURL); syncErr != nil {
				slog.Error("failed to synchronize readonly database role", "error", syncErr)
				os.Exit(1)
			}
			if retryErr := db.OpenReadonly(ctx, cfg.ReadonlyDatabaseURL); retryErr != nil {
				slog.Error("failed to connect to readonly database", "error", retryErr)
				os.Exit(1)
			}
		}
	} else {
		slog.Warn("READONLY_DATABASE_URL is not configured; agent read tools will fall back to the owner database pool without skadia_readonly RLS enforcement, and SQL/preview tools will be unavailable")
	}
	if err := shadowfs.CanonicalizeParentTypes(ctx, db.Pool); err != nil {
		slog.Error("failed to canonicalize parent_type values", "error", err)
		os.Exit(1)
	}

	// Phase 4b.A.4: idempotent system-artifact backfill. Replaces the previous
	// pattern of writing a one-shot migration for each new system rule. Safe
	// to call on every startup — gated by users.system_artifacts_version
	// (per-user) and pg_try_advisory_lock(sweepAdvisoryLockKey) across pods.
	// Per-user failures log but do not abort startup.
	if err := automation.EnsureSystemArtifactsForAllUsers(ctx, db); err != nil {
		slog.Warn("system-artifacts backfill at startup failed (non-fatal)", "error", err)
	}

	// Ensure TimescaleDB Continuous Aggregates exist (cannot be created inside
	// golang-migrate transactions — see migration 000242 placeholder).
	if err := garmin.EnsureMonitoringDailyCA(ctx, db.Pool); err != nil {
		slog.Error("failed to ensure health_monitoring_daily CA", "error", err)
		os.Exit(1)
	}

	// Clean up expired system_flags
	db.Pool.Exec(ctx, `DELETE FROM system_flags WHERE expires_at < NOW()`)

	exitIfMaintenanceMode(ctx, db.Pool)

	// Bootstrap admin from env vars (for headless/CI setup). An unusable
	// configuration stops the server instead of leaving first-user
	// registration open.
	if err := bootstrapAdminFromEnv(ctx, db, cfg); err != nil {
		slog.Error("bootstrap admin configuration is invalid — server cannot start; fix BOOTSTRAP_ADMIN_* in .env or remove it to create the first admin in the browser",
			"error", err)
		os.Exit(1)
	}

	// Clean up stale processing entries from previous runs (crash recovery).
	if cleaned, cleanErr := db.CleanupStaleProcessing(ctx, importLogProcessingTimeout); cleanErr == nil && cleaned > 0 {
		slog.Info("import_log: cleaned stale processing entries", "count", cleaned)
	}

	// Periodic cleanup of stale import_log 'processing' entries.
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if n, err := db.CleanupStaleProcessing(ctx, importLogProcessingTimeout); err != nil {
					slog.Warn("import_log: periodic cleanup stale processing", "error", err)
				} else if n > 0 {
					slog.Info("import_log: periodic cleanup stale processing", "count", n)
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	// Mark all jobs that were still 'running' at startup as failed.
	// These are leftovers from the previous server process (crash or restart).
	// This must happen before InsertBackgroundJob calls so the partial unique
	// background-job indexes do not block new jobs from being inserted.
	// Lease jobs (run_params set) are left alone: another API process may
	// hold a live lease on them, and an abandoned one is taken over once its
	// lease expires (handler.StartLeaseJobRunner).
	if _, cleanErr := db.Pool.Exec(context.Background(), `
		UPDATE background_jobs
		SET status = 'failed',
		    finished_at = NOW(),
		    error = 'Durch Server-Neustart unterbrochen'
		WHERE status = 'running'
		  AND run_params IS NULL`); cleanErr != nil {
		slog.Warn("startup: failed to clean up stale running jobs", "error", cleanErr)
	} else {
		slog.Info("startup: stale running jobs marked as failed")
	}

	// Clean up garmin_import_jobs and strava_import_jobs the same way.
	// These use separate tables (not background_jobs) so the UPDATE above does not
	// reach them.  Without this, a job interrupted by a container restart stays
	// status='running' for up to 2 hours and the frontend reconnects in a loop,
	// showing "Verbinde mit laufendem Import…" indefinitely.
	for _, importTable := range [2]string{"garmin_import_jobs", "strava_import_jobs"} {
		var q string
		switch importTable {
		case "garmin_import_jobs":
			q = `UPDATE garmin_import_jobs
			     SET status = 'failed', completed_at = NOW(),
			         errors = jsonb_build_array('Import durch Server-Neustart unterbrochen. Bitte erneut starten.')
			     WHERE status = 'running'`
		case "strava_import_jobs":
			q = `UPDATE strava_import_jobs
			     SET status = 'failed', completed_at = NOW(),
			         errors = jsonb_build_array('Import durch Server-Neustart unterbrochen. Bitte erneut starten.')
			     WHERE status = 'running'`
		}
		if res, cleanErr := db.Pool.Exec(context.Background(), q); cleanErr != nil {
			slog.Warn("startup: failed to clean up stale "+importTable+" jobs", "error", cleanErr)
		} else if res.RowsAffected() > 0 {
			slog.Info("startup: stale "+importTable+" jobs marked as failed", "count", res.RowsAffected())
		}
	}

	// NOTE: Stale running jobs are handled later via h.ResumeInterruptedJobs
	// after the Handler is fully initialised (needs DB + Handler for matching).

	// PMC service — always created; used by event consumer and recompute endpoint.
	pmcService := &pmc.Service{DB: db}

	// Best Efforts service — always created; used by recompute and recalc endpoints.
	bestEffortsService := &bestefforts.Service{Store: db}

	// Settings store — write-through cache over server_settings table.
	settingsStore := settings.NewSettingsStore(db, cfg.SettingsEncryptionKey, cfg.StorageBackend)

	// Seed library.default_schema.* settings if not yet stored.
	{
		seedRenderer := shadowfs.NewSchemaRenderer()
		librarySeedDefaults := make(map[string]string, len(shadowfs.UserFacingFileTypes))
		for _, ft := range shadowfs.UserFacingFileTypes {
			librarySeedDefaults["library.default_schema."+ft] = seedRenderer.DefaultSchema(ft)
		}
		if err := settings.ApplySeedsIfMissing(ctx, settingsStore, librarySeedDefaults); err != nil {
			slog.Error("startup: ApplySeedsIfMissing failed", "error", err)
		}
	}

	// ShadowFS (unified storage) — both backends always created when configured;
	// UnifiedShadowFS routes to the target backend and can read from either.
	var localBE, s3BE shadowfs.StorageBackend
	if cfg.LibraryBasePath != "" {
		localBE = shadowfs.NewLocalBackend(cfg.LibraryBasePath)
	}
	if cfg.S3Endpoint != "" {
		s3BE = shadowfs.NewS3Backend(cfg.S3Endpoint, cfg.S3AccessKey, cfg.S3SecretKey,
			cfg.S3Bucket, cfg.S3Region, cfg.S3ForcePathStyle)
	}
	store := shadowfs.NewUnifiedShadowFS(db.Pool, localBE, s3BE, cfg.StorageBackend,
		cfg.LibraryBasePath, shadowfs.NewSchemaRenderer(), settingsStore,
		cfg.LibraryKeepVersions, cfg.MaxUserStorageBytes,
		cfg.S3Bucket, cfg.S3BucketActivity, cfg.S3BucketMedia)
	slog.Info("shadowfs: unified backend active", "target", cfg.StorageBackend)

	// S3 startup connectivity check — fail fast when STORAGE_BACKEND=s3 but S3 is unreachable.
	// Without this guard, imports silently lose media files (uploaded to non-existent S3,
	// then temp directory cleaned up → data permanently lost).
	if cfg.StorageBackend == "s3" && store.S3Configured() {
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := store.PingS3(pingCtx); err != nil {
			pingCancel()
			slog.Error("STORAGE_BACKEND=s3 but S3 is unreachable — refusing to start (would cause silent data loss on imports)", "error", err)
			if cfg.StorageMode == "s3-local-garage" {
				slog.Error("local Garage S3 is selected: a fresh Garage has no layout, buckets, or access key until it is initialized — run ./scripts/init-garage.sh --start, then restart the api service")
			}
			os.Exit(1)
		}
		pingCancel()
		slog.Info("shadowfs: S3 connectivity verified", "endpoint", cfg.S3Endpoint, "bucket", cfg.S3Bucket)
	}

	artifactStore, err := buildGDPRArtifactStore(cfg)
	if err != nil {
		slog.Error("gdpr artifact store configuration failed", "error", err)
		os.Exit(1)
	}
	artifactLifecycleCtx, artifactLifecycleCancel := context.WithTimeout(ctx, 10*time.Second)
	if err := ensureGDPRArtifactLifecycle(artifactLifecycleCtx, artifactStore); err != nil {
		artifactLifecycleCancel()
		slog.Error("gdpr artifact store validation failed", "error", err)
		os.Exit(1)
	}
	artifactLifecycleCancel()

	// NATS (optional - log warning if unavailable)
	var pub *event.Publisher
	pub, err = event.NewPublisher(cfg.NatsURL)
	if err != nil {
		slog.Warn("NATS unavailable, events will not be published", "error", err)
		pub = nil
	} else {
		// Centralized throttle for analytics-invalidate publishes (R2-L5).
		// 60s window per user_id, 10k user cap. Bounds runaway trigger loops
		// and per-user spam from any caller (readiness GET, health-data
		// ingest, manual activity, recompute, garmin import) without
		// per-handler coordination.
		pub.AnalyticsThrottle = event.NewThrottler(60*time.Second, 10_000)

		defer pub.Close()

		// Start PMC consumer
		consumer := event.NewConsumer(pub.JetStream(), pmcService)
		if err := consumer.Start(); err != nil {
			slog.Warn("PMC consumer failed to start", "error", err)
		} else {
			defer consumer.Stop()
		}
	}

	// Shadow File System (optional)
	var shadowFSCfg *shadowfs.ShadowFSConfig
	if cfg.ShadowFSBasePath != "" {
		shadowFSCfg = &shadowfs.ShadowFSConfig{
			BasePath:         cfg.ShadowFSBasePath,
			HotfolderPath:    cfg.HotfolderPath,
			HotfolderEnabled: cfg.HotfolderEnabled,
		}
		slog.Info("shadow file system configured", "base_path", cfg.ShadowFSBasePath)
	}

	// Handler
	mlCallbackSecret := cfg.MLCallbackSecret
	if mlCallbackSecret == "" {
		// Log at Error level so it is clearly visible in logs; no os.Exit to allow dev startup.
		slog.Error("SECURITY: ML_CALLBACK_SECRET is not set — the /internal/ml-callback endpoint is unavailable until configured")
	}
	if cfg.KomootEncryptionKey == "" {
		slog.Warn("KOMOOT_ENCRYPTION_KEY is not set — Komoot import will be unavailable until configured")
	}

	// DEM Service — lazy mmap per HGT cell, shared across all requests.
	// Closed after HTTP shutdown so in-flight requests always have a valid service.
	demSvc := dem.NewService(dem.HGTDirsForConfig(cfg.DEMDataDir))

	// Boot-time HGT drift scan — async, best-effort. Samples up to 5 tiles and
	// records any HGT manifest mismatches in demSvc.Health().TileDriftCells.
	// Does not block boot or affect routing correctness.
	go demSvc.ScanTilesForDrift(cfg.TilesDir, 5)

	// Build the ImportService which holds the shared post-processing pipeline.
	// The SegmentMatcher callback is wired after the Handler is created
	// (it references handler methods), so we set it below.
	importSvc := importer.NewService(db, store, nil)
	importSvc.PMC = pmcService
	importSvc.BestEfforts = bestEffortsService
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
			slog.Warn("activity file path refresh after import failed", "activity_id", activityID, "file_id", fileID, "error", refreshErr)
			return
		}
		if refreshed {
			slog.Info("activity file path refreshed after import", "activity_id", activityID, "file_id", fileID)
		}
	}
	// Wire segregated publisher interfaces. When NATS is unavailable
	// (pub == nil) we leave the interface fields as untyped nil so that
	// `if s.X != nil` checks behave as expected.
	if pub != nil {
		importSvc.ActivityUploadedPublisher = pub
		importSvc.AnalyticsInvalidator = pub
		importSvc.Stage2ReadyPublisher = pub
		importSvc.PhotoEmbedPublisher = pub
	}

	confirmMgr := agent.NewConfirmationManagerWithPool(db.Pool, 5*time.Minute)
	shutdown.Go("agent-confirmation-gc", confirmMgr.RunGC)
	shutdown.Go("agent-rate-limit-gc", func(ctx context.Context) {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := db.CleanupExpiredAgentRateLimits(ctx); err != nil {
					if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
						slog.Warn("agent_rate_limits: hourly cleanup failed", "error", err)
					}
				}
			case <-ctx.Done():
				return
			}
		}
	})
	llmResolver := agent.NewLLMResolver(db, agent.LLMResolverConfig{
		EncryptionKey:  cfg.LLMEncryptionKey,
		ContextWindow:  cfg.LLMContextWindow,
		EndpointPolicy: cfg.LLMEndpointPolicy,
	})
	agentSkills, err := agent.LoadSkills("")
	if err != nil {
		slog.Warn("agent skills load failed; continuing without skill context", "error", err)
		agentSkills = map[string]*agent.Skill{}
	}
	agentPrefs := &agent.PreferenceLoader{LoadFunc: func(ctx context.Context, userID string) (*agent.ChatPreferences, error) {
		prefs, err := db.GetChatPrefs(ctx, userID)
		if err != nil {
			return nil, err
		}
		return &agent.ChatPreferences{
			ChatExposeDocumentExtractedData: prefs.ExposeDocumentExtractedData,
			ChatWriteToolsEnabled:           prefs.ChatWriteToolsEnabled,
			ChatAllowedWriteTools:           prefs.ChatAllowedWriteTools,
		}, nil
	}}
	toolRegistry := agenttools.NewRegistry()
	agenttools.RegisterAll(toolRegistry)
	var profileStatus badRouterProfileStartupStatus
	toolDeps := &agenttools.Deps{
		DB:                 db,
		Readonly:           db.ReadonlyPool,
		MLBaseURL:          cfg.MLServiceURL,
		BRouterURL:         cfg.BRouterURL,
		BRouterSegmentsDir: cfg.BRouterSegmentsDir,
		DEMDataDir:         cfg.DEMDataDir,
		RoutingGraphPath:   cfg.RoutingGraphPath,
		RoutingTilesDir:    filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "tiles"),
		CoverageBaseDir:    filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage"),
		InternalSecret:     mlCallbackSecret,
		LLM:                llmResolver,
		SQLAgent:           agent.NewSQLAgent(db),
		Audit:              agent.NewAuditWriter(db),
		Confirm:            confirmMgr,
		Preferences:        agentPrefs,
	}
	toolEnvelope := agenttools.NewExecutionEnvelope(toolRegistry, toolDeps)
	chatAgent := agent.New(agent.Config{
		DB:             db,
		LLMResolver:    llmResolver,
		ProfileStore:   db,
		Preferences:    agentPrefs,
		Skills:         agentSkills,
		Tools:          agenttools.NewAgentToolRuntime(toolRegistry, toolDeps, toolEnvelope),
		DefaultProfile: "auto",
	})

	h := &handler.Handler{
		DB:                      db,
		MartinBaseURL:           cfg.MartinURL,
		Confirm:                 confirmMgr,
		Agent:                   chatAgent,
		LLMResolver:             llmResolver,
		PMC:                     pmcService,
		BestEfforts:             bestEffortsService,
		ShadowFS:                store,
		ShadowFSConfig:          shadowFSCfg,
		ImportService:           importSvc,
		DEMSvc:                  demSvc,
		StartupMaintenanceReady: courseEligibilityProjectionReady,
		Config: &handler.HandlerConfig{
			DeploymentProfile:           cfg.DeploymentProfile,
			DeploymentProfileSource:     cfg.DeploymentProfileSource,
			NatsURL:                     cfg.NatsURL,
			APIReplicaCount:             cfg.APIReplicaCount,
			SharedStorage:               cfg.SharedStorage,
			StorageMode:                 cfg.StorageMode,
			LLMEncryptionKey:            cfg.LLMEncryptionKey,
			LLMContextWindow:            cfg.LLMContextWindow,
			LLMEndpointPolicy:           cfg.LLMEndpointPolicy,
			MLServiceURL:                cfg.MLServiceURL,
			MLCallbackSecret:            mlCallbackSecret,
			MLLLMBrokerToken:            cfg.MLLLMBrokerToken,
			BRouterURL:                  cfg.BRouterURL,
			BadRouterProfilesKnown:      true,
			BadRouterProfilesConfigured: profileStatus.Configured,
			BadRouterProfilesAvailable:  profileStatus.Available,
			BadRouterProfilesReason:     profileStatus.Reason,
			KomootEncryptionKey:         cfg.KomootEncryptionKey,
			OAuthEncryptionKey:          cfg.OAuthEncryptionKey,
			RoutingGraphPath:            cfg.RoutingGraphPath,
			RoutingTimeout:              parseDuration(os.Getenv("ROUTING_TIMEOUT"), 30*time.Second),
			MaxUploadSize:               cfg.MaxUploadSize,
			ImportAllowedDirs:           cfg.ImportAllowedDirs,
			OSMDataDir:                  cfg.OSMDataDir,
			GeosearchOnlineURL:          cfg.GeosearchOnlineURL,
			DEMDataDir:                  cfg.DEMDataDir,
			BRouterSegmentsDir:          cfg.BRouterSegmentsDir,
			BRouterProfilesDir:          cfg.BRouterProfilesDir,
			TilesDir:                    cfg.TilesDir,
			LibraryBasePath:             cfg.LibraryBasePath,
			StorageBackend:              cfg.StorageBackend,
			KeepVersions:                cfg.LibraryKeepVersions,
			SyncEnabled:                 cfg.LibrarySyncEnabled,
			LocalBE:                     localBE,
			S3BE:                        s3BE,
			BucketFn:                    store.BucketFor,
			FrontendStaticDir:           cfg.FrontendStaticDir,
		},
	}
	// Agent tools see the same capabilities as the HTTP gate, including the
	// routing features of the unified router attached to h below. The provider
	// is only called per request, after startup wiring is complete.
	toolDeps.CapabilityProvider = h.RuntimeCapabilities
	if counter, ok := artifactStore.(gdprartifacts.IncompleteMultipartCounter); ok {
		h.GDPRArtifactCounter = counter
	}
	toolDeps.RouteGoalSuggester = func(ctx context.Context, userID string, req agenttools.RouteGoalSuggestionRequest) (agenttools.RouteGoalSuggestionResponse, error) {
		routeReq := handler.RouteSuggestionRequest{
			Start:                [2]float64{req.StartLng, req.StartLat},
			RoundTrip:            req.RoundTrip,
			TargetDistanceM:      req.TargetDistanceM,
			SportType:            req.SportType,
			SubType:              req.SubType,
			Profile:              req.Profile,
			ProfileSportOverride: req.ProfileSportOverride,
			SurfaceTendency:      req.SurfaceTendency,
			MaxSacScale:          req.MaxSacScale,
			MaxMtbScale:          req.MaxMtbScale,
			TargetAscentM:        req.TargetAscentM,
			AscentTolerancePct:   req.AscentTolerancePct,
			MaxVariants:          req.MaxVariants,
		}
		if req.Modifiers.IsElectric != nil || req.Modifiers.IsIndoor != nil || req.Modifiers.IsVirtual != nil || req.Modifiers.IsCommute != nil {
			routeReq.Modifiers = &sport.ModifierFilters{
				IsElectric: req.Modifiers.IsElectric,
				IsIndoor:   req.Modifiers.IsIndoor,
				IsVirtual:  req.Modifiers.IsVirtual,
				IsCommute:  req.Modifiers.IsCommute,
			}
		}
		if len(req.LandscapePrefs) > 0 {
			routeReq.LandscapePrefs = &handler.LandscapePreferences{
				Forest:     req.LandscapePrefs["forest"],
				Water:      req.LandscapePrefs["water"],
				Protected:  req.LandscapePrefs["protected"],
				LowNoise:   req.LandscapePrefs["low_noise"],
				LowTraffic: req.LandscapePrefs["low_traffic"],
			}
		}
		resp, err := h.SuggestRoutesForUser(ctx, userID, routeReq)
		if err != nil {
			return agenttools.RouteGoalSuggestionResponse{}, err
		}
		variants := make([]map[string]any, 0, len(resp.Suggestions))
		for _, suggestion := range resp.Suggestions {
			variants = append(variants, map[string]any{
				"variant":                  suggestion.Variant,
				"profile":                  suggestion.Profile,
				"via_point":                suggestion.ViaPoint,
				"variant_id":               suggestion.VariantID,
				"variant_label_key":        suggestion.VariantLabelKey,
				"distance_m":               suggestion.DistanceM,
				"ascent_m":                 suggestion.AscentM,
				"descent_m":                suggestion.DescentM,
				"loop_quality":             suggestion.LoopQuality,
				"overlap_pct":              suggestion.OverlapPct,
				"distance_target_achieved": suggestion.DistanceTargetAchieved,
				"ascent_target_achieved":   suggestion.AscentTargetAchieved,
				"forest_pct":               suggestion.ForestPct,
				"protected_pct":            suggestion.ProtectedPct,
				"variant_descriptors":      suggestion.Descriptors,
				"summits_passed":           suggestion.SummitsPassed,
				"geojson":                  suggestion.GeoJSON,
				"elevation_profile":        suggestion.ElevationProfile,
				"is_fallback":              suggestion.IsFallback,
				"saveable":                 false,
				"preview_token":            nil,
			})
		}
		return agenttools.RouteGoalSuggestionResponse{
			Variants:          variants,
			CoverageAvailable: resp.CoverageAvailable,
			PartialSearch:     resp.PartialSearch,
		}, nil
	}

	// Wire the segregated publisher interfaces. When NATS is unavailable
	// (pub == nil) we leave the interface fields as untyped nil so that
	// `if h.X != nil` checks work as expected (assigning a nil *Publisher
	// directly would yield a non-nil interface holding a typed-nil pointer).
	if pub != nil {
		h.AnalyticsInvalidator = pub
		h.ActivityUploadedPublisher = pub
		h.Stage2ReadyPublisher = pub
		h.DocumentUploadedPublisher = pub
		h.PhotoEmbedPublisher = pub
		h.EventConn = pub
		if sub, subErr := pub.Subscribe("skadia.document.processed", func(msg *natsgo.Msg) {
			if err := h.HandleDocumentProcessedMessage(ctx, msg.Data); err != nil {
				slog.Warn("document processed message ignored", "error", err)
			}
		}); subErr != nil {
			slog.Warn("document processed subscription failed", "error", subErr)
		} else {
			defer sub.Unsubscribe()
		}
	}

	// Routing graph manager — initialize tiled routing (UnifiedRouter).
	// DEMSvc is forwarded so UnifiedRouter can perform off-graph DEM lookups (Spec §3.2).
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

	// Wire GraphReader into the import service so surface enrichment can use
	// the tiled graph during initial import (graph path preferred over SQL).
	if gr := graphMgr.Reader(); gr != nil {
		importSvc.GraphReader = gr
	}

	h.CoverageBaseDir = filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage")

	// DiskCoverageReader — mmap-based reader for FCOV coverage binaries
	coverageDir := filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage")
	if cfg.DeploymentProfile == "core" {
		slog.Info("disk coverage reader disabled by deployment profile")
	} else if _, statErr := os.Stat(coverageDir); statErr == nil {
		diskReader, drErr := coverage.NewDiskCoverageReader(coverageDir, 256)
		if drErr != nil {
			slog.Warn("disk coverage reader init failed", "error", drErr)
		} else {
			defer diskReader.Close()
			h.CoverageReader = diskReader
			slog.Info("disk coverage reader initialized", "dir", coverageDir)
		}
	}
	if h.CoverageReader != nil {
		graphMgr.CoverageReader = h.CoverageReader
	}

	if h.CoverageReader != nil {
		ts := h.CoverageReader.BuildTimestamp()
		h.PNGCache = coverage.NewPNGCache(10_000, ts)
	}

	// Wire SegmentMatcher callback: runs segment matching + lap detection in
	// the background goroutine, reusing the existing handler-package functions.
	importSvc.SegmentMatcher = func(activityID, userID, sportType, subType string, gearID *string, activityDate time.Time) {
		bgCtx := context.Background()
		handler.MatchActivitySegments(bgCtx, db, activityID, userID, sportType, subType, gearID, activityDate)
		if db.IsLapDetectionEnabled(bgCtx, userID) {
			gpsStream, err := db.GetActivityGPSStream(bgCtx, activityID)
			if err == nil && len(gpsStream) >= 20 {
				if laps := handler.DetectLaps(activityID, gpsStream); len(laps) > 0 {
					if err := db.InsertDetectedLaps(bgCtx, activityID, laps); err != nil {
						slog.Error("import: insert detected laps failed", "id", activityID, "error", err)
					} else {
						slog.Info("import: detected laps", "id", activityID, "count", len(laps))
					}
				}
			}
		}
	}
	// Wire PostImportHook: triggers fusion queue recompute after successful imports.
	importSvc.PostImportHook = func(ctx context.Context, userID string) {
		h.MaybeTriggerFusionQueueCompute(ctx, userID)
	}

	mlClient := mlpkg.NewClient(cfg.MLServiceURL)
	analyticsHandler := analyticshandler.NewHandlerWithML(db, pub, mlClient)

	// Auth handler (Go-native auth)
	authMailer := auth.NewMailerWithDB(db, settingsStore, cfg.SettingsEncryptionKey)
	authRL := middleware.NewRateLimiter(ctx)
	authHandler := auth.NewHandler(db, cfg, settingsStore, authMailer, authRL, ctx)
	authHandler.ShadowFS = store
	authHandler.ArtifactStore = artifactStore
	authHandler.StartGDPRArtifactMaintenance(ctx)

	// Wire settings store and mailer into main handler (needed for admin settings endpoints).
	h.Settings = settingsStore
	h.Mailer = authMailer

	if authMailer.HasOutbox() {
		hostname, _ := os.Hostname()
		if hostname == "" {
			hostname = "api"
		}
		emailWorker := auth.NewEmailWorker("email-worker-"+hostname, authMailer, 10)
		shutdown.Go("email-worker", func(ctx context.Context) { emailWorker.Run(ctx, 10*time.Second) })
	}

	// Library watcher (polling, local backend only)
	if cfg.StorageBackend == "local" && cfg.LibrarySyncEnabled {
		watcher := shadowfs.NewLibraryWatcher(db.Pool, cfg.LibraryBasePath, cfg.LibrarySyncAutoImport)
		shutdown.Go("library-watcher", func(ctx context.Context) { watcher.Run(ctx) })
	}

	// Token cleanup (daily, graceful shutdown)
	shutdown.Go("token-cleanup", func(ctx context.Context) {
		// Run once immediately at startup
		if err := db.CleanupExpiredTokens(ctx); err != nil {
			slog.Error("initial token cleanup failed", "error", err)
		} else {
			slog.Info("token cleanup completed at startup")
		}

		// M17: Run GDPR purge once at startup before entering the 24h ticker loop.
		if err := db.PurgeDeletedUsers(ctx, func(ctx context.Context, userID string) error {
			return store.DeleteAllForUser(ctx, userID)
		}); err != nil {
			slog.Error("startup GDPR purge failed", "error", err)
		}

		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := db.CleanupExpiredTokens(ctx); err != nil {
					slog.Error("token cleanup failed", "error", err)
				} else {
					slog.Info("periodic token cleanup completed")
				}
				if err := db.PurgeDeletedUsers(ctx, func(ctx context.Context, userID string) error {
					return store.DeleteAllForUser(ctx, userID)
				}); err != nil {
					slog.Error("GDPR purge failed", "error", err)
				}
			case <-ctx.Done():
				return
			}
		}
	})

	// Required OSM indexes: tables replaced by a create-mode import or the
	// corruption repair lose their indexes. Check them in the background
	// after a random delay (replicas started together do not race; the run
	// takes a cluster-wide advisory lock and skips during region imports),
	// then daily.
	// SKADIA_OSM_INDEX_MAINTENANCE=off turns it off.
	if cfg.OSMIndexMaintenance {
		shutdown.Go("osm-required-indexes", func(ctx context.Context) {
			osm.RunRequiredIndexMaintenance(ctx, db.Pool, osm.MaintenanceOptions{
				StartDelay: rand.N(osmRequiredIndexesStartJitter),
				SchemaCurrent: func(ctx context.Context) error {
					return migrate.RequireCurrentSchema(ctx, db.Pool)
				},
			})
		})
	} else {
		slog.Info("osm required index maintenance disabled")
	}

	// Finished background jobs retention: first run after a random delay so
	// replicas started together do not all run it at once, then daily. Each
	// run takes a cluster-wide advisory lock; a replica that finds it held
	// skips that run.
	jobRetention := database.BackgroundJobRetention{
		Days:       cfg.BackgroundJobRetentionDays,
		ReportDays: cfg.BackgroundJobReportRetentionDays,
	}
	if jobRetention.Days == 0 && jobRetention.ReportDays == 0 {
		slog.Info("background job retention disabled")
	} else {
		shutdown.Go("background-job-retention", func(ctx context.Context) {
			run := func() {
				deleted, ran, err := db.RunBackgroundJobRetention(ctx, jobRetention)
				if err != nil {
					if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
						slog.Error("background job retention cleanup failed", "deleted", deleted, "error", err)
					}
					return
				}
				if !ran {
					slog.Info("background job retention cleanup skipped: running on another instance")
					return
				}
				slog.Info("background job retention cleanup", "deleted", deleted,
					"retention_days", jobRetention.Days, "report_retention_days", jobRetention.ReportDays)
			}
			firstRun := time.NewTimer(rand.N(backgroundJobRetentionStartJitter))
			defer firstRun.Stop()
			select {
			case <-firstRun.C:
				run()
			case <-ctx.Done():
				return
			}
			ticker := time.NewTicker(24 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					run()
				case <-ctx.Done():
					return
				}
			}
		})
	}

	// ShadowFS reconciliation (daily, graceful shutdown)
	if cfg.LibraryBasePath != "" {
		reconcileRenderer := shadowfs.NewSchemaRenderer()
		reconcileJob := shadowfs.NewReconcileJob(db.Pool, localBE, s3BE, cfg.LibraryBasePath, store.BucketFor, reconcileRenderer, settingsStore, cfg.LibraryKeepVersions)
		shutdown.Go("shadowfs-reconciliation", func(ctx context.Context) {
			doReconcile := func() {
				slog.Info("shadowfs reconcile: starting run")
				result, err := reconcileJob.Run(ctx, nil)
				if err != nil {
					slog.Error("shadowfs reconcile: run failed", "error", err)
				} else {
					slog.Info("shadowfs reconcile: run complete",
						"orphaned", result.OrphanedFiles,
						"dangling", result.DanglingRecords,
						"dangling_cleaned", result.DanglingCleaned,
						"size_fixes", result.SizeMismatches,
						"archived_cleaned", result.ArchivedCleaned,
						"temp_cleaned", result.TempCleaned,
						"duplicates", result.DuplicatePaths,
						"purging_cleaned", result.PurgingCleaned,
						"rename_fixed", result.RenameFixed,
						"orphan_warnings", result.OrphanWarnings,
						"archive_warnings", len(result.ArchiveWarnings),
					)
				}
			}

			// L27: Run one immediate reconciliation on first startup.
			doReconcile()

			ticker := time.NewTicker(24 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					doReconcile()
				case <-ctx.Done():
					return
				}
			}
		})
	}

	// gear_idempotency_keys TTL cleanup fallback.
	// pg_cron handles this when available (registered in migration 000355).
	// On dev/test instances without pg_cron, start a Go-side hourly ticker
	// that deletes rows older than 24 hours so the table stays bounded.
	startGearIdempotencyCleanupIfNoPgCron(ctx, db)
	startAPIIdempotencyCleanupIfNoPgCron(ctx, db)

	// Readiness reconcile (daily, 5-minute initial delay, graceful shutdown).
	// Finds active users whose readiness cache is stale and triggers recomputation.
	// Skipped when NATS is unavailable (pub == nil).
	// All tuning knobs (delays, limits) are read once via analytics.LoadReconcileConfig;
	// see reconcile_config.go for env var documentation.
	if pub != nil {
		reconcileCfg := analytics.LoadReconcileConfig()
		shutdown.Go("readiness-reconcile", func(ctx context.Context) {
			select {
			case <-time.After(reconcileCfg.InitialDelay):
			case <-ctx.Done():
				return
			}
			ticker := time.NewTicker(reconcileCfg.TickInterval)
			defer ticker.Stop()
			for {
				slog.Info("readiness reconcile: starting run")
				if err := analytics.ReconcileReadiness(ctx, db.Pool, pub); err != nil {
					slog.Error("readiness reconcile: run failed", "error", err)
				}
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return
				}
			}
		})
	}

	// Load built-in profiles from JSON files into memory.
	profileDir := os.Getenv("BADROUTER_PROFILE_DIR")
	if profileDir == "" {
		profileDir = "config/badrouter"
	}
	profileStatus = loadBadRouterProfilesForStartup(cfg.DeploymentProfile, cfg.DeploymentProfileSource, profileDir)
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
		if n, err := handler.SeedProfiles(ctx, profileDir, db, routing.SourceSystem); err != nil {
			slog.Warn("system profile seed failed", "error", err)
		} else if n > 0 {
			slog.Info("system profiles seeded", "count", n)
		}
	}

	// Filesystem profile scan — import BadRouter JSON profiles from data/profiles/badrouter/
	if n, err := handler.SeedProfiles(ctx, "data/profiles/badrouter", db, routing.SourceFilesystem); err != nil {
		slog.Warn("filesystem profile scan failed", "error", err)
	} else if n > 0 {
		slog.Info("filesystem profiles imported", "count", n)
	}

	// Router
	r := chi.NewRouter()
	mountAPIRoutes(r, cfg, db, settingsStore, authRL, authHandler, h, analyticsHandler, ctx)

	if mounted := mountFrontendStatic(r, cfg.FrontendStaticDir); mounted {
		slog.Info("frontend static assets mounted", "dir", cfg.FrontendStaticDir)
	}

	// Server with graceful shutdown
	srv := &http.Server{
		Addr:         cfg.ListenAddr,
		Handler:      r,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: apiWriteTimeout(),
		IdleTimeout:  120 * time.Second,
	}
	metricsSrv := newInternalMetricsServer(os.Getenv(metricsAddrEnv), observability.NewMetricsHandler(prometheus.DefaultGatherer))

	// Resume interrupted background jobs from previous server process.
	go h.ResumeInterruptedJobs(context.Background())

	// Run lease jobs (resumable, multi-process safe): claims jobs whose lease
	// is absent or expired, including ones a dead process left behind.
	h.StartLeaseJobRunner()

	// Start ML Service health probe (updates cached availability every 30s).
	capabilities.StartMLProbe(ctx, cfg.MLServiceURL)

	// Start OSM update scheduler (checks every hour whether any region update is due).
	h.StartOSMUpdateScheduler(ctx)

	// Start weekly cleanup of hardware devices no longer linked to any activity.
	h.StartDeviceOrphanCleanupScheduler(ctx)

	// Clean up orphaned ZIP-scan temp directories from previous server runs.
	// These are created by UploadGarminZIPScan / UploadStravaZIPScan and only
	// removed by the subsequent start-import call. If the user abandons the
	// wizard they linger until the next restart.
	go func() {
		tmpBase := os.TempDir()
		entries, err := os.ReadDir(tmpBase)
		if err != nil {
			return
		}
		threshold := time.Now().Add(-2 * time.Hour)
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "skadia-import-") {
				continue
			}
			info, err := e.Info()
			if err != nil || info.ModTime().After(threshold) {
				continue
			}
			path := filepath.Join(tmpBase, e.Name())
			if rmErr := os.RemoveAll(path); rmErr != nil {
				slog.Warn("startup cleanup: failed to remove orphaned temp dir", "path", path, "error", rmErr)
			} else {
				slog.Info("startup cleanup: removed orphaned temp dir", "path", path)
			}
		}
	}()

	// Background: recalculate PMC for all active users on startup.
	// Ensures historical data is populated after service changes or fresh deploys.
	go func() {
		time.Sleep(2 * time.Second)
		userIDs, err := db.ListActiveUserIDs(ctx)
		if err != nil {
			slog.Warn("startup PMC recalc: failed to list users", "error", err)
			return
		}
		for _, uid := range userIDs {
			if err := pmcService.RecalculatePMC(ctx, uid, time.Now()); err != nil {
				slog.Warn("startup PMC recalc failed", "user_id", uid, "error", err)
			}
		}
		slog.Info("startup PMC recalculation complete", "users", len(userIDs))
	}()

	// Start per-user hotfolder watchers if the hotfolder base path is configured.
	// Each user gets an isolated subdirectory: {HotfolderPath}/{userID}/.
	// HOTFOLDER_USER_ID is no longer used; each user controls their own watcher
	// via the hotfolder_enabled toggle in their settings.
	if shadowFSCfg != nil && shadowFSCfg.HotfolderPath != "" {
		if cfg.HotfolderUserID != "" {
			slog.Warn("HOTFOLDER_USER_ID env var is deprecated and ignored; " +
				"users control their hotfolder via the settings toggle")
		}
		serverCtx, serverCancel := context.WithCancel(context.Background())
		defer serverCancel()
		wm := shadowfs.NewWatcherManager(shadowFSCfg.HotfolderPath, func(userID, filePath string) error {
			return h.UploadFromFile(serverCtx, userID, filePath)
		}, settingsStore)
		h.WatcherManager = wm
		defer wm.StopAll()

		// Start watchers for all users that have hotfolder enabled in DB.
		enabledUsers, err := db.GetUsersWithHotfolderEnabled(ctx)
		if err != nil {
			slog.Warn("hotfolder: failed to load enabled users", "error", err)
		} else {
			for _, userID := range enabledUsers {
				if err := wm.EnableUser(userID, false); err != nil {
					slog.Warn("hotfolder: failed to start watcher for user",
						"user_id", userID, "error", err)
				}
			}
			slog.Info("hotfolder watchers started", "users", len(enabledUsers),
				"base_path", shadowFSCfg.HotfolderPath)
		}
	}

	// One-off: re-read developer field values of earlier imports from their
	// original FIT files (recorded as done in server_settings once complete).
	shutdown.Go("developer-field-reimport", func(ctx context.Context) {
		if err := h.RunDeveloperFieldReimport(ctx); err != nil {
			slog.Error("developer field reimport failed", "error", err)
		}
	})

	go func() {
		slog.Info("course eligibility projection backfill starting")
		if err := db.EnsureCourseEligibilityProjections(ctx); err != nil {
			slog.Error("course eligibility projection backfill failed", "error", err)
			return
		}
		courseEligibilityProjectionReady.Store(true)
		slog.Info("course eligibility projection backfill complete")
	}()

	// Start server in goroutine
	go func() {
		slog.Info("server starting", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server failed", "error", err)
			os.Exit(1)
		}
	}()
	startInternalMetricsServer(metricsSrv)

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("shutting down server...")

	// Phase 0: Stop debounced background-trigger timers so they cannot enqueue new
	// jobs after shutdown begins.
	importSvc.Close()
	h.StopPendingTimers()

	// Phase 1: Cancel all background jobs and wait for graceful completion.
	// 20s timeout — docker-compose stop_grace_period is 30s, leaves 10s buffer.
	if !shutdown.Shutdown(20 * time.Second) {
		slog.Warn("shutdown: background jobs did not finish, killing stale DB queries")
		// Active DB queries from orphaned goroutines would block locks indefinitely.
		// Kill them so PostgreSQL can release row-locks before SIGKILL arrives.
		db.Pool.Exec(context.Background(), `
			SELECT pg_cancel_backend(pid)
			FROM pg_stat_activity
			WHERE usename = current_user
			  AND pid != pg_backend_pid()
			  AND state = 'active'
			  AND query_start < now() - interval '5 seconds'`)
	}

	// Phase 2: Cancel main context (tickers, probes, scheduler)
	cancel()

	// Phase 3: Stop accepting new HTTP requests, finish in-flight requests.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("server forced to shutdown", "error", err)
	}
	if metricsSrv != nil {
		if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
			slog.Error("metrics server forced to shutdown", "error", err)
		}
	}

	// Release mmap'd DEM grids after all HTTP requests have drained.
	demSvc.Close()

	slog.Info("server stopped")
}

func mountMetricsRoute(r chi.Router, handler http.Handler) {
	r.With(middleware.RequireSessionJWT(), middleware.RequireAdmin()).Get("/metrics", handler.ServeHTTP)
}

func newInternalMetricsServer(addr string, handler http.Handler) *http.Server {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", handler)
	return &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  30 * time.Second,
	}
}

func startInternalMetricsServer(srv *http.Server) {
	if srv == nil {
		return
	}
	go func() {
		slog.Info("internal metrics server starting", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("internal metrics server failed", "error", err)
			os.Exit(1)
		}
	}()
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

// osmRequiredIndexesStartJitter bounds the random delay before the first
// required OSM index check after startup.
const osmRequiredIndexesStartJitter = 2 * time.Minute

// backgroundJobRetentionStartJitter bounds the random delay before the first
// finished-job cleanup after startup.
const backgroundJobRetentionStartJitter = 10 * time.Minute

func apiWriteTimeout() time.Duration {
	return 10 * time.Minute
}

// gearIdempotencyCleanupEnabled reports whether the Go-side fallback cleanup
// goroutine should be started. Returns true (enable) when pg_cron is absent.
// Separated from startGearIdempotencyCleanupIfNoPgCron for unit testability.
func gearIdempotencyCleanupEnabled(ctx context.Context, pool *pgxpool.Pool) bool {
	var hasCron bool
	err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname='pg_cron')`).Scan(&hasCron)
	if err != nil {
		slog.Warn("gear_idempotency_keys: pg_cron check failed, assuming absent", "error", err)
		return true // assume absent on error so cleanup still runs
	}
	return !hasCron
}

// startGearIdempotencyCleanupIfNoPgCron starts a Go-side hourly cleanup
// goroutine for gear_idempotency_keys when pg_cron is not installed.
// The pg_cron job is registered in migration 000355; this goroutine acts as a
// best-effort fallback so dev/test instances without pg_cron stay bounded.
// Uses shutdown.Go so the goroutine participates in graceful server shutdown.
func startGearIdempotencyCleanupIfNoPgCron(ctx context.Context, db *database.DB) {
	if !gearIdempotencyCleanupEnabled(ctx, db.Pool) {
		slog.Info("gear_idempotency_keys: pg_cron present, skipping Go-side fallback cleanup")
		return
	}
	slog.Info("gear_idempotency_keys: pg_cron absent — starting Go-side hourly TTL cleanup goroutine")
	shutdown.Go("gear-idempotency-cleanup", func(ctx context.Context) {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				res, execErr := db.Pool.Exec(ctx,
					`DELETE FROM gear_idempotency_keys WHERE created_at < NOW() - INTERVAL '24 hours'`)
				if execErr != nil {
					// context.Canceled/DeadlineExceeded means the server is shutting down — not an error worth logging.
					if !errors.Is(execErr, context.Canceled) && !errors.Is(execErr, context.DeadlineExceeded) {
						slog.Warn("gear_idempotency_keys: hourly cleanup failed", "error", execErr)
					}
				} else {
					slog.Info("gear_idempotency_keys: hourly cleanup", "deleted", res.RowsAffected())
				}
			case <-ctx.Done():
				return
			}
		}
	})
}

// apiIdempotencyCleanupEnabled reports whether the Go-side fallback cleanup
// goroutine for api_idempotency_keys should be started. Returns true whenever
// the 'api_idemp_gc' pg_cron job is absent, inactive, or unreadable by the API
// DB role (e.g. pg_cron installed post-migration or managed Postgres without
// USAGE ON SCHEMA cron).
func apiIdempotencyCleanupEnabled(ctx context.Context, pool *pgxpool.Pool) bool {
	var hasActiveJob bool
	err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM cron.job WHERE jobname = 'api_idemp_gc' AND active = true)`,
	).Scan(&hasActiveJob)
	if err != nil {
		// cron.job does not exist (pg_cron absent) or app role lacks privileges — run Go fallback.
		return true
	}
	return !hasActiveJob
}

// startAPIIdempotencyCleanupIfNoPgCron starts a Go-side hourly cleanup goroutine
// for api_idempotency_keys when the pg_cron job is absent or inactive.
func startAPIIdempotencyCleanupIfNoPgCron(ctx context.Context, db *database.DB) {
	if !apiIdempotencyCleanupEnabled(ctx, db.Pool) {
		slog.Info("api_idempotency_keys: pg_cron job api_idemp_gc active, skipping Go-side fallback cleanup")
		return
	}
	slog.Info("api_idempotency_keys: pg_cron job absent or inactive — starting Go-side hourly TTL cleanup goroutine")
	shutdown.Go("api-idempotency-cleanup", func(ctx context.Context) {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				deleted, execErr := db.CleanupExpiredAPIIdempotencyKeys(ctx)
				if execErr != nil {
					if !errors.Is(execErr, context.Canceled) && !errors.Is(execErr, context.DeadlineExceeded) {
						slog.Warn("api_idempotency_keys: hourly cleanup failed", "error", execErr)
					}
				} else {
					slog.Info("api_idempotency_keys: hourly cleanup", "deleted", deleted)
				}
			case <-ctx.Done():
				return
			}
		}
	})
}
