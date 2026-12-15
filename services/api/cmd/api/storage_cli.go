package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// Usage: api migrate-storage -target=s3 [-dry-run] [-batch-size=100]
//
//	[-workers=1] [-cleanup-source]
//
// Must run BEFORE the HTTP server starts (offline migration).
func runMigrateStorageCLI(args []string) int {
	fs := flag.NewFlagSet("migrate-storage", flag.ContinueOnError)
	target := fs.String("target", "", "Target backend: 'local' or 's3' (required)")
	dryRun := fs.Bool("dry-run", false, "List files and check reachability without copying")
	batchSize := fs.Int("batch-size", 100, "Files per batch")
	workers := fs.Int("workers", 1, "Parallel workers (each buffers up to 500 MB for S3)")
	cleanupSource := fs.Bool("cleanup-source", false, "Verify source is empty after migration")
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}
	if *workers > 16 {
		fmt.Fprintf(os.Stderr, "migrate-storage: max 16 workers supported, got %d\n", *workers)
		return 1
	}
	if *target == "" {
		fmt.Fprintf(os.Stderr, "migrate-storage: -target is required (use 'local' or 's3')\n")
		fs.Usage()
		return 1
	}
	if *target != "local" && *target != "s3" {
		fmt.Fprintf(os.Stderr, "migrate-storage: -target must be 'local' or 's3', got %q\n", *target)
		return 1
	}

	ctx := context.Background()
	cfg, db, err := openMigratedDatabase(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "migrate-storage: %v\n", err)
		return 1
	}
	defer db.Close()

	if err := shadowfs.CanonicalizeParentTypes(ctx, db.Pool); err != nil {
		fmt.Fprintf(os.Stderr, "migrate-storage: canonicalize parent_type failed: %v\n", err)
		return 1
	}

	backends := newStorageBackends(cfg)
	// Determine source/target backends.
	var srcBE, tgtBE shadowfs.StorageBackend
	switch *target {
	case "s3":
		srcBE, tgtBE = backends.local, backends.s3
	case "local":
		srcBE, tgtBE = backends.s3, backends.local
	}
	if srcBE == nil {
		fmt.Fprintf(os.Stderr, "migrate-storage: source backend not configured\n")
		return 1
	}
	if tgtBE == nil {
		fmt.Fprintf(os.Stderr, "migrate-storage: target backend not configured\n")
		return 1
	}

	store := backends.store(db.Pool, cfg, *target, nil)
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
		return 1
	}
	return 0
}

// Usage: api repair-registry
// Fills size_bytes=0 and file_hash IS NULL entries in user_files by reading
// each file from its registered backend. Rows for missing files are skipped.
func runRepairRegistryCLI(_ []string) int {
	ctx := context.Background()
	cfg, db, err := openMigratedDatabase(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "repair-registry: %v\n", err)
		return 1
	}
	defer db.Close()

	backends := newStorageBackends(cfg)
	store := backends.store(db.Pool, cfg, "s3", nil)
	if err := shadowfs.RunRepairRegistry(ctx, db.Pool, backends.local, backends.s3, store.BucketFor); err != nil {
		fmt.Fprintf(os.Stderr, "repair-registry: FAILED: %v\n", err)
		return 1
	}
	return 0
}

// Usage: api repair-activity-formats [-dry-run] [-user=<uuid>]
// Sets original_file_format of activities with a stored original to the
// format recognised in the file content where the two differ. Idempotent.
// It never migrates: the schema must already be current. Reprocess the
// relabeled activities afterwards so their data is re-parsed. Exits 1 when
// any stored original could not be read.
func runRepairActivityFormatsCLI(args []string) int {
	fs := flag.NewFlagSet("repair-activity-formats", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "Report affected activities without changing them")
	userFlag := fs.String("user", "", "Limit the repair to one user ID (default: all users)")
	if err := fs.Parse(args); err != nil {
		return flagExitCode(err)
	}
	userID := ""
	if *userFlag != "" {
		parsed, err := uuid.Parse(*userFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "repair-activity-formats: -user must be a UUID: %v\n", err)
			return 1
		}
		userID = parsed.String()
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "repair-activity-formats: config load failed: %v\n", err)
		return 1
	}
	ctx := context.Background()
	db, err := database.New(ctx, cfg.DatabaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "repair-activity-formats: database connect failed: %v\n", err)
		return 1
	}
	defer db.Close()
	if err := migrate.RequireCurrentSchema(ctx, db.Pool); err != nil {
		fmt.Fprintf(os.Stderr, "repair-activity-formats: %v\n", err)
		return 1
	}

	store := newStorageBackends(cfg).store(db.Pool, cfg, cfg.StorageBackend, nil)
	stats, err := importutil.RepairActivityFileFormats(ctx, db.Pool, store, userID, *dryRun)
	fmt.Fprintf(os.Stderr, "repair-activity-formats: checked=%d relabeled=%d unreadable=%d dry_run=%t\n",
		stats.Checked, stats.Repaired, stats.Errors, *dryRun)
	for transition, n := range stats.Relabels {
		fmt.Fprintf(os.Stderr, "repair-activity-formats:   %s: %d\n", transition, n)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "repair-activity-formats: FAILED: %v\n", err)
		return 1
	}
	if stats.Errors > 0 {
		fmt.Fprintf(os.Stderr, "repair-activity-formats: %d stored originals could not be read; see the log\n", stats.Errors)
		return 1
	}
	return 0
}
