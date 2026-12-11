package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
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
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const metricsAddrEnv = "SKADIA_METRICS_ADDR"

// exitIfMaintenanceMode stops the startup through exit while the
// maintenance mode flag is set (or cannot be read).
func exitIfMaintenanceMode(ctx context.Context, pool *pgxpool.Pool, exit func(int)) {
	var maintenanceValue string
	var maintenanceSetAt time.Time
	err := pool.QueryRow(ctx,
		`SELECT value, set_at FROM system_flags WHERE key = 'maintenance_mode' AND expires_at > NOW()`).Scan(&maintenanceValue, &maintenanceSetAt)
	if err == nil {
		slog.Error("maintenance mode active — server cannot start",
			"reason", maintenanceValue,
			"set_at", maintenanceSetAt,
			"help", "Complete the storage migration or see docs for recovery steps")
		exit(1)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "42P01" {
		return
	}
	slog.Error("failed to check maintenance mode", "error", err)
	exit(1)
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

	// ── geodata-adopt subcommand ──────────────────────────────────────────────
	// Usage: api geodata-adopt --dry-run
	// Prints what adopting the existing map data into geodata areas writes.
	if len(os.Args) > 1 && os.Args[1] == "geodata-adopt" {
		os.Exit(runGeodataAdoptCLI(os.Args[2:]))
	}

	// ── build-coverage subcommand ─────────────────────────────────────────────
	// Usage: api build-coverage [--layer=noise] [--region=austria] [--tile=47,8] [--workers=4]
	if len(os.Args) > 1 && os.Args[1] == "build-coverage" {
		fs := flag.NewFlagSet("build-coverage", flag.ExitOnError)
		layer := fs.String("layer", "", "Build only this layer")
		tile := fs.String("tile", "", "Build only this tile (lat,lon)")
		region := fs.String("region", "", "Area id or catalogue region id (e.g. austria)")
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
			bbox, err := coverageRegionBBox(ctx, db.Pool, *region)
			if err != nil {
				fmt.Fprintf(os.Stderr, "build-coverage: %v\n", err)
				os.Exit(1)
			}
			opts.RegionBBox = bbox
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

	// Database. The server's sessions carry its task worker id, so every job
	// row this process sets running names its owner (worker stamping).
	workerID := newTaskWorkerID()
	db, err := database.NewForWorker(ctx, cfg.DatabaseURL, workerID)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	exitIfMaintenanceMode(ctx, db.Pool, os.Exit)

	// Run database migrations
	if err := migrate.Run(ctx, db.Pool); err != nil {
		slog.Error("failed to run migrations", "error", err)
		os.Exit(1)
	}

	// Settings store — write-through cache over server_settings table.
	settingsStore := settings.NewSettingsStore(db, cfg.SettingsEncryptionKey, cfg.StorageBackend)

	// Task engine. Its worker row is written right after the migrations,
	// before the HTTP listener starts or any job row can be inserted, so a
	// stamped job row always names a registered worker; its heartbeat keeps
	// the row alive from then on. The engine starts (seeding, claims,
	// reaper) once every task is registered.
	resumeHooks := &legacyResumeHooks{}
	taskCfg, err := taskEngineConfig(cfg, workerID, settingsStore)
	if err != nil {
		slog.Error("invalid task worker configuration", "error", err)
		os.Exit(1)
	}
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

	if devReconcile, err := db.ReconcileDevAuthUser(ctx, cfg.DevAuth); err != nil {
		slog.Error("failed to reconcile dev auth user", "error", err)
		exitStartup(1)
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
				exitStartup(1)
			}
			slog.Warn("readonly database connection failed; synchronizing skadia_readonly password and retrying", "error", err)
			if syncErr := db.EnsureReadonlyRolePassword(ctx, cfg.ReadonlyDatabaseURL); syncErr != nil {
				slog.Error("failed to synchronize readonly database role", "error", syncErr)
				exitStartup(1)
			}
			if retryErr := db.OpenReadonly(ctx, cfg.ReadonlyDatabaseURL); retryErr != nil {
				slog.Error("failed to connect to readonly database", "error", retryErr)
				exitStartup(1)
			}
		}
	} else {
		slog.Warn("READONLY_DATABASE_URL is not configured; agent read tools will fall back to the owner database pool without skadia_readonly RLS enforcement, and SQL/preview tools will be unavailable")
	}
	if err := shadowfs.CanonicalizeParentTypes(ctx, db.Pool); err != nil {
		slog.Error("failed to canonicalize parent_type values", "error", err)
		exitStartup(1)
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
		exitStartup(1)
	}

	// Clean up expired system_flags
	db.Pool.Exec(ctx, `DELETE FROM system_flags WHERE expires_at < NOW()`)

	exitIfMaintenanceMode(ctx, db.Pool, exitStartup)

	// Bootstrap admin from env vars (for headless/CI setup). An unusable
	// configuration stops the server instead of leaving first-user
	// registration open.
	if err := bootstrapAdminFromEnv(ctx, db, cfg); err != nil {
		slog.Error("bootstrap admin configuration is invalid — server cannot start; fix BOOTSTRAP_ADMIN_* in .env or remove it to create the first admin in the browser",
			"error", err)
		exitStartup(1)
	}

	// PMC service — always created; used by event consumer and recompute endpoint.
	pmcService := &pmc.Service{DB: db}

	// Best Efforts service — always created; used by recompute and recalc endpoints.
	bestEffortsService := &bestefforts.Service{Store: db}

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
			exitStartup(1)
		}
		pingCancel()
		slog.Info("shadowfs: S3 connectivity verified", "endpoint", cfg.S3Endpoint, "bucket", cfg.S3Bucket)
	}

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
	chatTrustStore := agent.NewPostgresTrustStore(db)
	chatAgent := agent.New(agent.Config{
		DB:             db,
		LLMResolver:    llmResolver,
		ProfileStore:   db,
		Preferences:    agentPrefs,
		Skills:         agentSkills,
		Tools:          agenttools.NewAgentToolRuntime(toolRegistry, toolDeps, toolEnvelope),
		DefaultProfile: "auto",
		TrustStore:     chatTrustStore,
	})

	// Offline map: the API serves the basemap itself from the managed store
	// or the legacy archive in TILES_DIR. A store that cannot be built is a
	// configuration error (config.Load already validated the settings).
	offlineMapStore, err := offlinemap.NewStore(offlineMapStoreConfig(cfg))
	if err != nil {
		slog.Error("invalid offline map store configuration", "error", err)
		exitStartup(1)
	}
	offlineMap := offlinemap.NewServer(offlinemap.ServerConfig{
		DB:         db.Pool,
		Store:      offlineMapStore,
		LegacyPath: offlinemap.LegacyPath(cfg.TilesDir),
	})

	h := &handler.Handler{
		DB:                      db,
		MartinBaseURL:           cfg.MartinURL,
		OfflineMap:              offlineMap,
		Confirm:                 confirmMgr,
		Agent:                   chatAgent,
		WriteTrust:              chatTrustStore,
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
			LeaseJobConcurrency:         cfg.LeaseJobConcurrency,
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

	// Wire the graph into the import service so surface enrichment can use
	// the tiled graph during initial import (graph path preferred over SQL).
	// It is read per import: tiles may appear or change while the process
	// runs.
	importSvc.GraphReader = graphMgr.Reader

	h.CoverageBaseDir = filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage")

	// Coverage grids: one handle for the life of the process. It loads the
	// grids when their directory exists and is reloaded when areas add or
	// rebuild them, here or on another instance.
	coverageDir := filepath.Join(filepath.Dir(cfg.RoutingGraphPath), "coverage")
	var coverageHandle *coverage.Reloadable
	if cfg.DeploymentProfile == "core" {
		slog.Info("disk coverage reader disabled by deployment profile")
	} else {
		coverageHandle = coverage.NewReloadable(coverageDir, 256)
		defer coverageHandle.Close()
		h.CoverageReader = coverageHandle
		graphMgr.CoverageReader = coverageHandle
		slog.Info("coverage grids", "dir", coverageDir, "loaded", coverageHandle.Loaded())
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
		db:             db,
		settings:       settingsStore,
		demSvc:         demSvc,
		graphMgr:       geodataGraph,
		tileDir:        tileDir,
		tileCacheBytes: tileCacheBytes,
		coverage:       coverageHandle,
		pngCache:       h.PNGCache,
		offlineStore:   offlineMapStore,
		offlineLegacy:  offlineMap.Legacy,
	})
	h.Geodata = geo.handler
	h.GeodataReloader = geo.reloader
	shutdown.Go("geodata-reloader", geo.reloader.Run)

	// Wire SegmentMatcher callback: runs segment matching + lap detection in
	// the background goroutine, reusing the existing handler-package functions.
	importSvc.SegmentMatcher = func(activityID, userID, sportType, subType string, gearID *string, activityDate time.Time) {
		bgCtx := context.Background()
		handler.MatchActivitySegments(bgCtx, db, activityID, userID, sportType, subType, gearID, activityDate)
		if err := handler.DetectAndStoreLaps(bgCtx, db, activityID, userID); err != nil {
			slog.Error("import: detect laps failed", "id", activityID, "error", err)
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

	// Maintenance runs as scheduled jobs of the task engine (one run per due
	// time across all instances; local temp files per instance).
	maintenance := maintenanceDeps{
		importLogCleanup: runImportLogStaleCleanup(db),
		gdprArtifacts:    authHandler.RunGDPRArtifactMaintenance,
		localTransferFiles: func(ctx context.Context) error {
			return authHandler.RunLocalTransferFileCleanup(ctx, taskEngine.WorkerID())
		},
		tokenCleanup:      db.CleanupExpiredTokens,
		purgeDeletedUsers: runPurgeDeletedUsers(db, store.DeleteAllForUser),
		// The purge deletes files of a local store: only a worker that
		// mounts the library may run it.
		purgeNeedsLibrary:   cfg.LibraryBasePath != "" || cfg.StorageBackend == "local",
		osmIndexes:          runOSMRequiredIndexes(db.Pool),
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
		reconcileJob := shadowfs.NewReconcileJob(db.Pool, localBE, s3BE, cfg.LibraryBasePath, store.BucketFor, shadowfs.NewSchemaRenderer(), settingsStore, cfg.LibraryKeepVersions)
		maintenance.shadowfsReconcile = runShadowfsReconcile(reconcileJob)
	}
	// Readiness reconcile needs NATS; its cadence stays env-driven
	// (RECONCILE_TICK_INTERVAL_HOURS, see analytics.LoadReconcileConfig).
	if pub != nil {
		maintenance.readinessReconcile = func(ctx context.Context) error {
			return analytics.ReconcileReadiness(ctx, db.Pool, pub)
		}
		maintenance.readinessInterval = analytics.LoadReconcileConfig().TickInterval
	}
	if err := validateMaintenanceDeps(maintenance); err != nil {
		slog.Error("maintenance wiring failed", "error", err)
		exitStartup(1)
	}
	registerMaintenanceTasks(tasks.Register, maintenance)
	registerGeodataTasks(tasks.Register, geo.reconciler, geo.refresher, geo.rebuilder, geo.changer, geo.offline, geo.gate)
	// The bulk recompute users start, plan or let follow map updates.
	tasks.Register(h.RecomputeTaskDefinition())
	if adoptsGeodata(taskCfg.RunsTasks, taskCfg.Volumes) {
		// Every worker that runs the geodata work tells every process
		// whether it can build segments.
		shutdown.Go("geodata-segment-build", func(ctx context.Context) {
			recordGeodataSegmentBuild(ctx, newSegmentBuildRecorder(db.Pool, workerID), capabilityConfiguredFunc(cfg),
				geodataSegmentBuildRetry)
		})
		shutdown.Go("geodata-adoption", func(ctx context.Context) {
			runGeodataAdoption(ctx, db.Pool, geo.adoptEnv, geo.gate, geodataAdoptionRetry)
		})
	} else {
		warnGeodataAdoption(context.Background(), db.Pool, taskCfg.RunsTasks, taskCfg.Volumes)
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

	// Start the task engine: seed the built-in schedules, then the reaper
	// (which takes over or ends the jobs of instances that are gone), claims
	// and the instance-local maintenance. The heartbeat runs since the
	// registration.
	installLegacyResumeHooks(resumeHooks, h)
	if err := taskEngine.Start(ctx); err != nil {
		slog.Error("failed to start the task engine", "error", err)
		exitStartup(1)
	}
	// Restart the worker of segment recalculation runs left unfinished by a
	// previous process; the runs keep their own lease, so this is safe on
	// every instance.
	go h.ResumeInterruptedJobs(ctx)

	// Run lease jobs (resumable, multi-process safe): claims jobs whose lease
	// is absent or expired, including ones a dead process left behind.
	h.StartLeaseJobRunner()

	// Start ML Service health probe (updates cached availability every 30s).
	capabilities.StartMLProbe(ctx, cfg.MLServiceURL)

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
			exitStartup(1)
		}
	}()
	startInternalMetricsServer(metricsSrv, exitStartup)

	// Wait for interrupt signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	slog.Info("shutting down server...")

	// Phase 0: Stop debounced background-trigger timers so they cannot enqueue new
	// jobs after shutdown begins.
	importSvc.Close()
	h.StopPendingTimers()

	// Phases 1 and 2: HTTP listener, then the task engine and the
	// background jobs (see stopServing).
	stopServing(servingShutdown{
		stopHTTP:     srv.Shutdown,
		beginClosing: taskEngine.BeginShutdown,
		drainJobs:    shutdown.Shutdown,
		cancelQueries: func() {
			// Active DB queries from orphaned goroutines would block locks
			// indefinitely. Kill them so PostgreSQL can release row-locks
			// before SIGKILL arrives. Only this process's sessions: other
			// instances and command-line runs that share the database user
			// keep their queries.
			db.Pool.Exec(context.Background(), `
				SELECT pg_cancel_backend(pid)
				FROM pg_stat_activity
				WHERE usename = current_user
				  AND application_name = $1
				  AND pid != pg_backend_pid()
				  AND state = 'active'
				  AND query_start < now() - interval '5 seconds'`, taskEngine.ApplicationName())
		},
		finishClosing: taskEngine.FinishShutdown,
	})

	// Phase 3: Cancel main context (tickers, probes, scheduler)
	cancel()

	// Phase 4: Stop the internal metrics listener.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if metricsSrv != nil {
		if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
			slog.Error("metrics server forced to shutdown", "error", err)
		}
	}

	// Release mmap'd DEM grids and the open offline map archives after all
	// HTTP requests have drained.
	demSvc.Close()
	_ = offlineMap.Close()

	slog.Info("server stopped")
}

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

// servingShutdown are the steps of an orderly stop of the HTTP listener and
// the background work, in the order stopServing calls them.
type servingShutdown struct {
	stopHTTP      func(context.Context) error
	beginClosing  func(context.Context)
	drainJobs     func(time.Duration) bool
	cancelQueries func()
	finishClosing func(ctx context.Context, drained bool)
}

// Time budget of an orderly stop: docker-compose stop_grace_period is 30s.
const (
	shutdownHTTPTimeout = 5 * time.Second
	shutdownJobsTimeout = 20 * time.Second
)

// stopServing stops the HTTP listener first and finishes in-flight requests,
// so that no handler starts a job once the task engine closes. Then the
// engine stops claiming, marks its running scheduled jobs and cancels its
// local jobs with the cause "shutdown" (they start again after the restart),
// and all background jobs are cancelled and awaited. Jobs that do not end in
// time get their queries cancelled. Last the heartbeat stops; the worker row
// is deleted only when everything drained, otherwise its lease expires once
// the process is gone. A job stamped with this worker after the row was
// deleted would look abandoned to the other instances while this process
// still writes it, hence the listener goes first.
func stopServing(s servingShutdown) (drained bool) {
	httpCtx, httpCancel := context.WithTimeout(context.Background(), shutdownHTTPTimeout)
	if err := s.stopHTTP(httpCtx); err != nil {
		slog.Error("server forced to shutdown", "error", err)
	}
	httpCancel()

	s.beginClosing(context.Background())
	drained = s.drainJobs(shutdownJobsTimeout)
	if !drained {
		slog.Warn("shutdown: background jobs did not finish, killing stale DB queries")
		s.cancelQueries()
	}
	s.finishClosing(context.Background(), drained)
	return drained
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

func startInternalMetricsServer(srv *http.Server, exit func(int)) {
	if srv == nil {
		return
	}
	go func() {
		slog.Info("internal metrics server starting", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("internal metrics server failed", "error", err)
			exit(1)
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

func apiWriteTimeout() time.Duration {
	return 10 * time.Minute
}
