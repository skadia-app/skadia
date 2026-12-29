package shadowfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// migrateRecord holds a row from user_files that needs migration.
type migrateRecord struct {
	ID             string
	UserID         string
	FileType       string
	StorageBackend string
	StoragePath    string
	ContentType    string
	FileName       string
	SizeBytes      int64
	FileHash       string // may be empty (NULL)
	ParentType     string
	ParentID       *string
	HasSidecar     bool
}

// migrateScope optionally restricts a migration run to one user's rows. The
// zero value selects every user; only tests set a user so that rows left in a
// shared database by other runs do not influence the outcome.
type migrateScope struct {
	userID string
}

// arg returns the bind value for a `$n::uuid IS NULL OR user_id = $n::uuid`
// filter: NULL when unscoped, the user ID otherwise.
func (s migrateScope) arg() any {
	if s.userID == "" {
		return nil
	}
	return s.userID
}

type MigrationOptions struct {
	BatchSize, Workers    int
	DryRun, CleanupSource bool
}

func (opts MigrationOptions) Validate() error {
	switch {
	case opts.BatchSize < 1:
		return fmt.Errorf("-batch-size must be at least 1, got %d", opts.BatchSize)
	case opts.Workers < 1:
		return fmt.Errorf("-workers must be at least 1, got %d", opts.Workers)
	case opts.Workers > 16:
		return fmt.Errorf("max 16 workers supported, got %d", opts.Workers)
	}
	return nil
}

// RunMigrateStorage verifies the configured destination even on a dry run.
// No registry repair, maintenance flag or copy may precede the check.
func (u *UnifiedShadowFS) RunMigrateStorage(ctx context.Context, opts MigrationOptions, check StorageCheck) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	target, name, err := u.targetBackend()
	if err != nil {
		return errors.New("target backend not configured")
	}
	source, err := u.backendFor(otherBackend(name))
	if err != nil {
		return errors.New("source backend not configured")
	}
	if err := u.checkStorage(ctx, check, name); err != nil {
		return err
	}
	if err := CanonicalizeParentTypes(ctx, u.pool); err != nil {
		return err
	}
	return runMigrateStorage(ctx, u.pool, source, target, name, u.bucketFor, u.basePath, u.renderer, u.settings,
		opts.DryRun, opts.BatchSize, opts.Workers, opts.CleanupSource, migrateScope{})
}

func runMigrateStorage(
	ctx context.Context,
	pool *pgxpool.Pool,
	source, target StorageBackend,
	targetName string,
	bucketFn func(string) string,
	basePath string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
	dryRun bool,
	batchSize, workers int,
	cleanupSource bool,
	scope migrateScope,
) (result error) {
	sourceName := otherBackend(targetName)
	defer func() {
		if result != nil {
			result = errors.Join(result, reportMigrationSource(ctx, pool, sourceName, scope, false))
		}
	}()

	if workers > 1 {
		fmt.Fprintf(os.Stderr, "WARNING: running %d migration workers in parallel; ensure the source backend, target backend, and database can handle the load\n", workers)
	}

	// ── Dry-Run ──────────────────────────────────────────────────────────────
	if dryRun {
		if err := runDryRun(ctx, pool, source, target, sourceName, targetName, bucketFn, renderer, store, scope); err != nil {
			return err
		}
		return reportMigrationSource(ctx, pool, sourceName, scope, false)
	}

	// ── Set maintenance mode ──────────────────────────────────────────────────
	reason := fmt.Sprintf("migrate-storage %s→%s started at %s", sourceName, targetName, time.Now().UTC().Format(time.RFC3339))
	if _, err := pool.Exec(ctx,
		`INSERT INTO system_flags (key, value, expires_at)
		 VALUES ('maintenance_mode', $1, 'infinity'::timestamptz)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, set_at = NOW(), expires_at = EXCLUDED.expires_at`,
		reason); err != nil {
		return fmt.Errorf("migrate-storage: set maintenance_mode: %w", err)
	}
	slog.Info("migrate-storage: maintenance mode set", "reason", reason)

	// Clear maintenance mode on success (deferred, only runs on clean exit).
	success := false
	defer func() {
		if success {
			if _, err := pool.Exec(context.Background(),
				`DELETE FROM system_flags WHERE key = 'maintenance_mode'`); err != nil {
				slog.Error("migrate-storage: failed to clear maintenance_mode", "error", err)
			} else {
				slog.Info("migrate-storage: maintenance mode cleared")
			}
		} else {
			slog.Warn("migrate-storage: maintenance mode NOT cleared — migration did not complete successfully")
		}
	}()

	// ── Pre-Pass: fill NULL file_hash entries ─────────────────────────────────
	if err := fillNullHashes(ctx, pool, source, sourceName, bucketFn, batchSize, scope); err != nil {
		return fmt.Errorf("migrate-storage: pre-pass hash fill: %w", err)
	}

	// ── Main migration loop ────────────────────────────────────────────────────
	var (
		totalMigrated int64
		totalBytes    int64
		totalErrors   int64
	)

	// Get grand total for progress display.
	var grandTotal int64
	_ = pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM user_files
		 WHERE storage_backend = $1 AND `+AvailableFileSQL+`
		   AND ($2::uuid IS NULL OR user_id = $2::uuid)`,
		sourceName, scope.arg()).Scan(&grandTotal)

	start := time.Now()

	for {
		rows, err := fetchMigrateBatch(ctx, pool, sourceName, batchSize, scope)
		if err != nil {
			return fmt.Errorf("migrate-storage: fetch batch: %w", err)
		}
		if len(rows) == 0 {
			break // Done.
		}

		if err := processBatch(ctx, pool, rows, source, target, targetName, sourceName,
			bucketFn, basePath, renderer, store, workers,
			&totalMigrated, &totalBytes, &totalErrors, grandTotal, start); err != nil {
			return fmt.Errorf("migrate-storage: process batch: %w", err)
		}
	}

	pathOnlySidecars, err := migratePathOnlySidecars(ctx, pool, source, target, bucketFn, scope)
	if err != nil {
		return fmt.Errorf("migrate-storage: path-only sidecars: %w", err)
	}
	if pathOnlySidecars > 0 {
		fmt.Fprintf(os.Stderr, "\nmigrate-storage: migrated %d path-only sidecars\n", pathOnlySidecars)
	}

	fmt.Fprintf(os.Stderr, "\nmigrate-storage: migration complete — %d files, %s, %d errors\n",
		totalMigrated, formatMigrBytes(totalBytes), totalErrors)

	if totalErrors > 0 {
		return fmt.Errorf("migrate-storage: %d files failed — check logs", totalErrors)
	}

	if err := reportMigrationSource(ctx, pool, sourceName, scope, cleanupSource); err != nil {
		return err
	}

	success = true
	return nil
}

// runDryRun prints statistics about files that would be migrated.
func runDryRun(
	ctx context.Context,
	pool *pgxpool.Pool,
	source, target StorageBackend,
	sourceName, targetName string,
	bucketFn func(string) string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
	scope migrateScope,
) error {
	var count int64
	var totalBytes int64
	err := pool.QueryRow(ctx,
		`SELECT COUNT(*), COALESCE(SUM(size_bytes), 0)
		 FROM user_files
		 WHERE storage_backend = $1 AND `+AvailableFileSQL+`
		   AND ($2::uuid IS NULL OR user_id = $2::uuid)`,
		sourceName, scope.arg()).Scan(&count, &totalBytes)
	if err != nil {
		return fmt.Errorf("dry-run: count: %w", err)
	}

	fmt.Fprintf(os.Stderr, "dry-run: %d files to migrate (%s) from %s → %s\n",
		count, formatMigrBytes(totalBytes), sourceName, targetName)

	if err := validateDryRunFiles(ctx, pool, source, target, sourceName, targetName, bucketFn, renderer, store, scope); err != nil {
		return err
	}
	pathOnly, err := validateDryRunPathOnlySidecars(ctx, pool, source, target, bucketFn, scope)
	if err != nil {
		return err
	}
	if pathOnly > 0 {
		fmt.Fprintf(os.Stderr, "dry-run: %d path-only sidecars found on source backend\n", pathOnly)
	}

	probeFileTypes, err := dryRunTargetProbeFileTypes(ctx, pool, sourceName, scope)
	if err != nil {
		return err
	}
	if pathOnly > 0 {
		probeFileTypes = append(probeFileTypes, fusionCompanionFileType)
	}
	if len(probeFileTypes) == 0 {
		probeFileTypes = []string{fusionCompanionFileType}
	}
	for _, fileType := range probeFileTypes {
		opts := migrBucketOpts(bucketFn, fileType)
		if exists, err := target.Exists(ctx, "migrate-storage-probe-do-not-create", opts); err != nil {
			return fmt.Errorf("dry-run: target backend %s reachability for file_type=%s: %w", targetName, fileType, err)
		} else {
			_ = exists
		}
	}
	fmt.Fprintf(os.Stderr, "dry-run: source files, declared sidecars, path-only sidecars, and target buckets validated\n")

	return nil
}

// fillNullHashes fills NULL file_hash values by reading + hashing from source.
func fillNullHashes(
	ctx context.Context,
	pool *pgxpool.Pool,
	source StorageBackend,
	sourceName string,
	bucketFn func(string) string,
	batchSize int,
	scope migrateScope,
) error {
	var filled int64
	for {
		rows, err := pool.Query(ctx,
			`SELECT id, file_type, storage_path
			 FROM user_files
			 WHERE storage_backend = $1 AND file_hash IS NULL AND `+AvailableFileSQL+`
			   AND ($3::uuid IS NULL OR user_id = $3::uuid)
			 LIMIT $2`,
			sourceName, batchSize, scope.arg())
		if err != nil {
			return fmt.Errorf("fillNullHashes: query: %w", err)
		}

		type hashRow struct {
			id          string
			fileType    string
			storagePath string
		}
		var batch []hashRow
		for rows.Next() {
			var r hashRow
			if err := rows.Scan(&r.id, &r.fileType, &r.storagePath); err != nil {
				rows.Close()
				return fmt.Errorf("fillNullHashes: scan: %w", err)
			}
			batch = append(batch, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		if len(batch) == 0 {
			break
		}

		for _, rec := range batch {
			opts := migrBucketOpts(bucketFn, rec.fileType)
			rc, err := source.Read(ctx, rec.storagePath, opts)
			if err != nil {
				return fmt.Errorf("fillNullHashes: read source %q for row %s: %w", rec.storagePath, rec.id, err)
			}
			h := sha256.New()
			_, copyErr := io.Copy(h, rc)
			closeErr := rc.Close()
			if copyErr != nil {
				return fmt.Errorf("fillNullHashes: hash source %q for row %s: %w", rec.storagePath, rec.id, copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("fillNullHashes: close source %q for row %s: %w", rec.storagePath, rec.id, closeErr)
			}

			hash := hex.EncodeToString(h.Sum(nil))
			if _, err := pool.Exec(ctx,
				`UPDATE user_files SET file_hash = $1 WHERE id = $2 AND `+AvailableFileSQL,
				hash, rec.id); err != nil {
				return fmt.Errorf("fillNullHashes: update row %s: %w", rec.id, err)
			}
			filled++
		}

		fmt.Fprintf(os.Stderr, "pre-pass: filled %d hashes so far...\r", filled)
	}

	if filled > 0 {
		fmt.Fprintf(os.Stderr, "\npre-pass: filled %d NULL file_hash entries\n", filled)
	}
	return nil
}

// fetchMigrateBatch fetches the next batch of files that need migration.
func fetchMigrateBatch(ctx context.Context, pool *pgxpool.Pool, sourceName string, batchSize int, scope migrateScope) ([]migrateRecord, error) {
	rows, err := pool.Query(ctx,
		`SELECT id, user_id, file_type, storage_backend, storage_path, content_type,
		 file_name, size_bytes, COALESCE(file_hash, ''),
		 COALESCE(parent_type, ''), parent_id, has_sidecar
		 FROM user_files
		 WHERE storage_backend = $1 AND `+AvailableFileSQL+`
		   AND ($3::uuid IS NULL OR user_id = $3::uuid)
		 ORDER BY size_bytes ASC
		 LIMIT $2`,
		sourceName, batchSize, scope.arg())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var batch []migrateRecord
	for rows.Next() {
		var r migrateRecord
		var parentType string
		if err := rows.Scan(&r.ID, &r.UserID, &r.FileType, &r.StorageBackend, &r.StoragePath,
			&r.ContentType, &r.FileName, &r.SizeBytes, &r.FileHash,
			&parentType, &r.ParentID, &r.HasSidecar); err != nil {
			return nil, err
		}
		r.ParentType = parentType
		batch = append(batch, r)
	}
	return batch, rows.Err()
}

// processBatch copies a batch of files from source to target using workers goroutines.
func processBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	batch []migrateRecord,
	source, target StorageBackend,
	targetName, sourceName string,
	bucketFn func(string) string,
	basePath string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
	workers int,
	totalMigrated, totalBytes, totalErrors *int64,
	grandTotal int64,
	start time.Time,
) error {
	ch := make(chan migrateRecord, len(batch))
	for _, rec := range batch {
		ch <- rec
	}
	close(ch)

	var wg sync.WaitGroup
	var batchErrors atomic.Int64
	var names localNames
	for range workers {
		wg.Go(func() {
			for rec := range ch {
				if ctx.Err() != nil {
					return
				}
				if err := migrateFile(ctx, pool, rec, source, target, targetName,
					bucketFn, basePath, renderer, store, &names); err != nil {
					slog.Error("migrate-storage: file failed",
						"id", rec.ID, "path", rec.StoragePath, "error", err)
					atomic.AddInt64(totalErrors, 1)
					batchErrors.Add(1)
				} else {
					m := atomic.AddInt64(totalMigrated, 1)
					b := atomic.AddInt64(totalBytes, rec.SizeBytes)
					printMigrProgress(m, grandTotal, b, start)
				}
			}
		})
	}

	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed := batchErrors.Load(); failed > 0 {
		return fmt.Errorf("%d of %d files failed in batch", failed, len(batch))
	}
	return nil
}

// localNames keeps the workers of a migration from choosing the same free name
// in local storage. The registry shows that a name is taken only once the file
// is registered, and the disk only once it is written.
type localNames struct{ owners sync.Map }

func (n *localNames) take(path, fileID string) bool {
	owner, _ := n.owners.LoadOrStore(path, fileID)
	return owner == fileID
}

// migrateFile copies one file from source to target and updates user_files.
func migrateFile(
	ctx context.Context,
	pool *pgxpool.Pool,
	rec migrateRecord,
	source, target StorageBackend,
	targetName string,
	bucketFn func(string) string,
	basePath string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
	names *localNames,
) error {
	srcOpts := migrBucketOpts(bucketFn, rec.FileType)
	if rec.FileHash == "" {
		hash, err := hashMigrateBackendFile(ctx, source, rec.StoragePath, srcOpts)
		if err != nil {
			return fmt.Errorf("hash source before target path %q: %w", rec.StoragePath, err)
		}
		rec.FileHash = hash
	}

	// Compute target path.
	targetPath, targetOpts, err := computeTargetPath(ctx, pool, rec, targetName, bucketFn, renderer, store)
	if err != nil {
		return fmt.Errorf("compute target path: %w", err)
	}

	if targetName == "local" {
		targetPath, err = resolveMigrateLocalTargetPath(ctx, pool, target, rec.ID, targetName, targetPath, targetOpts, rec.FileHash, names)
		if err != nil {
			return err
		}
	}

	if err := ensureMigrateTargetRegistryPathFree(ctx, pool, rec.ID, targetName, targetPath); err != nil {
		return err
	}

	// Check if already exists at target (idempotent only after hash verification).
	exists, err := target.Exists(ctx, targetPath, targetOpts)
	if err != nil {
		return fmt.Errorf("check target %q: %w", targetPath, err)
	}
	if exists {
		if err := verifyExistingMigrateTarget(ctx, target, targetPath, targetOpts, rec.FileHash); err != nil {
			return err
		}
		if rec.HasSidecar {
			if err := copyMigrateSidecar(ctx, source, target, rec.StoragePath+".meta", targetPath+".meta", srcOpts, targetOpts); err != nil {
				return err
			}
		}
		return updateMigrRecord(ctx, pool, rec, targetName, targetPath, rec.FileHash)
	}

	// Read from source.
	rc, err := source.Read(ctx, rec.StoragePath, srcOpts)
	if err != nil {
		return fmt.Errorf("read source %q: %w", rec.StoragePath, err)
	}
	defer rc.Close()

	// Hash-verifying reader.
	h := sha256.New()
	reader := io.TeeReader(rc, h)

	// Write to target.
	_, writtenHash, err := writeMigrateTarget(ctx, target, targetPath, reader, rec.ContentType, rec.FileHash, targetOpts)
	if err != nil {
		return fmt.Errorf("write target %q: %w", targetPath, err)
	}

	// Verify hash.
	computedHash := hex.EncodeToString(h.Sum(nil))
	if rec.FileHash != "" && computedHash != rec.FileHash {
		cleanupMigrateTargetAfterFailure(ctx, pool, target, targetName, targetPath, targetOpts, rec.HasSidecar)
		return fmt.Errorf("hash mismatch: expected %s got %s", rec.FileHash, computedHash)
	}
	if writtenHash != "" && rec.FileHash != "" && writtenHash != rec.FileHash {
		cleanupMigrateTargetAfterFailure(ctx, pool, target, targetName, targetPath, targetOpts, rec.HasSidecar)
		return fmt.Errorf("target hash mismatch: expected %s got %s", rec.FileHash, writtenHash)
	}

	if rec.HasSidecar {
		if err := copyMigrateSidecar(ctx, source, target, rec.StoragePath+".meta", targetPath+".meta", srcOpts, targetOpts); err != nil {
			cleanupMigrateTargetAfterFailure(ctx, pool, target, targetName, targetPath, targetOpts, true)
			return err
		}
	}

	// Persist final hash (use known or computed).
	finalHash := rec.FileHash
	if finalHash == "" {
		finalHash = computedHash
	}

	if err := updateMigrRecord(ctx, pool, rec, targetName, targetPath, finalHash); err != nil {
		cleanupMigrateTargetAfterFailure(ctx, pool, target, targetName, targetPath, targetOpts, rec.HasSidecar)
		return fmt.Errorf("update DB record: %w", err)
	}

	slog.Debug("migrate-storage: migrated file",
		"id", rec.ID, "to", targetName, "path", targetPath)
	return nil
}

// computeTargetPath computes the storage path on the target backend.
//
//   - Local→S3: key per record  {userID}/{dir}[/{parentType}/{parentID}]/{id}/{hash}{ext}
//   - S3→Local: schema-based    {userDir}/{dir}/{hash}{ext}  (fallback: ID-based)
func computeTargetPath(
	ctx context.Context,
	pool *pgxpool.Pool,
	rec migrateRecord,
	targetName string,
	bucketFn func(string) string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
) (path string, opts *BackendOpts, err error) {
	ext := sanitizeExt(filepath.Ext(rec.FileName))

	switch targetName {
	case "s3":
		dir := DirForType(rec.FileType)
		key := rec.FileHash
		if key == "" {
			key = rec.ID // fallback (should not happen after pre-pass)
		}
		// Local storage can hold the same content several times for one item.
		// The ID keeps them apart, and a repeated run finds the same key.
		key = rec.ID + "/" + key
		if rec.ParentType != "" && rec.ParentID != nil && *rec.ParentID != "" {
			parentType, parentID, segErr := safeMigrateS3ParentSegments(rec.ParentType, *rec.ParentID)
			if segErr != nil {
				return "", nil, segErr
			}
			path = fmt.Sprintf("%s/%s/%s/%s/%s%s", rec.UserID, dir, parentType, parentID, key, ext)
		} else {
			path = fmt.Sprintf("%s/%s/%s%s", rec.UserID, dir, key, ext)
		}
		if b := bucketFn(rec.FileType); b != "" {
			opts = &BackendOpts{Bucket: b}
		}

	case "local":
		// Schema-based path: resolve effective library directory name.
		userDir, rErr := ResolveLibraryDirName(ctx, pool, rec.UserID)
		if rErr != nil {
			return "", nil, fmt.Errorf("getUserDir: %w", rErr)
		}
		if strings.Contains(userDir, "..") || strings.Contains(userDir, "/") || strings.Contains(userDir, "\\") {
			return "", nil, fmt.Errorf("invalid library_dir_name: %q", userDir)
		}

		dir := DirForType(rec.FileType)
		key := rec.FileHash
		if key == "" {
			key = rec.ID
		}

		// Try schema-based path when we have enough tags.
		// Use ResolveUserSchema so admin-default settings are respected.
		if renderer != nil && rec.ParentType != "" {
			schema, schemaErr := ResolveUserSchema(ctx, pool, store, renderer, rec.UserID, rec.FileType)
			if schemaErr != nil {
				slog.Warn("migrate-storage: resolve user schema", "user_id", rec.UserID, "file_type", rec.FileType, "error", schemaErr)
				schema = renderer.DefaultSchema(rec.FileType)
			}
			if schema != "" {
				tags := extractTagsForFile(ctx, pool, rec.FileType, rec.ParentType, rec.ParentID)
				if len(tags) > 0 {
					rendered := renderer.RenderPath(rec.FileType, schema, tags, ext)
					path = filepath.Join(userDir, dir, rendered)
					return path, nil, nil
				}
			}
		}

		// Fallback: hash-based local path.
		path = filepath.Join(userDir, dir, key+ext)

	default:
		return "", nil, fmt.Errorf("unknown target backend: %q", targetName)
	}

	return path, opts, nil
}

func updateMigrRecord(ctx context.Context, pool *pgxpool.Pool, source migrateRecord, targetName, targetPath, fileHash string) error {
	tag, err := pool.Exec(ctx,
		`UPDATE user_files SET storage_backend = $1, storage_path = $2, file_hash = $3, updated_at = NOW()
		 WHERE id = $4 AND storage_backend = $5 AND storage_path = $6 AND `+AvailableFileSQL,
		targetName, targetPath, fileHash, source.ID, source.StorageBackend, source.StoragePath)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("registration no longer available for migration")
	}
	if isUniqueViolation(err) {
		return fmt.Errorf("target registry path already exists for %s:%s: %w", targetName, targetPath, err)
	}
	return err
}

func validateDryRunFiles(
	ctx context.Context,
	pool *pgxpool.Pool,
	source, target StorageBackend,
	sourceName, targetName string,
	bucketFn func(string) string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
	scope migrateScope,
) error {
	rows, err := pool.Query(ctx,
		`SELECT id, user_id, file_type, storage_backend, storage_path, content_type,
		 file_name, size_bytes, COALESCE(file_hash, ''),
		 COALESCE(parent_type, ''), parent_id, has_sidecar
		 FROM user_files
		 WHERE storage_backend = $1 AND `+AvailableFileSQL+`
		   AND ($2::uuid IS NULL OR user_id = $2::uuid)
		 ORDER BY size_bytes ASC`,
		sourceName, scope.arg())
	if err != nil {
		return fmt.Errorf("dry-run: list source files: %w", err)
	}
	defer rows.Close()

	var names localNames
	for rows.Next() {
		var rec migrateRecord
		var parentType string
		if err := rows.Scan(&rec.ID, &rec.UserID, &rec.FileType, &rec.StorageBackend, &rec.StoragePath,
			&rec.ContentType, &rec.FileName, &rec.SizeBytes, &rec.FileHash,
			&parentType, &rec.ParentID, &rec.HasSidecar); err != nil {
			return fmt.Errorf("dry-run: scan source file: %w", err)
		}
		rec.ParentType = parentType

		srcOpts := migrBucketOpts(bucketFn, rec.FileType)
		sourceHash, err := hashMigrateBackendFile(ctx, source, rec.StoragePath, srcOpts)
		if err != nil {
			return fmt.Errorf("dry-run: read source file %s (%s): %w", rec.StoragePath, rec.ID, err)
		}
		if rec.FileHash == "" {
			rec.FileHash = sourceHash
		} else if !strings.EqualFold(rec.FileHash, sourceHash) {
			return fmt.Errorf("dry-run: source file %s (%s) sha256 mismatch: registry %s source %s", rec.StoragePath, rec.ID, rec.FileHash, sourceHash)
		}
		if rec.HasSidecar {
			sidecarPath := rec.StoragePath + ".meta"
			if _, err := hashMigrateBackendFile(ctx, source, sidecarPath, srcOpts); err != nil {
				return fmt.Errorf("dry-run: read declared sidecar %s for file %s: %w", sidecarPath, rec.ID, err)
			}
		}

		targetPath, targetOpts, err := computeTargetPath(ctx, pool, rec, targetName, bucketFn, renderer, store)
		if err != nil {
			return fmt.Errorf("dry-run: compute target path for file %s: %w", rec.ID, err)
		}
		if targetName == "local" {
			if _, err := resolveMigrateLocalTargetPath(ctx, pool, target, rec.ID, targetName, targetPath, targetOpts, rec.FileHash, &names); err != nil {
				return fmt.Errorf("dry-run: resolve local target path for file %s: %w", rec.ID, err)
			}
			continue
		}
		if err := ensureMigrateTargetRegistryPathFree(ctx, pool, rec.ID, targetName, targetPath); err != nil {
			return fmt.Errorf("dry-run: target registry path for file %s: %w", rec.ID, err)
		}
		exists, err := target.Exists(ctx, targetPath, targetOpts)
		if err != nil {
			return fmt.Errorf("dry-run: check target %q for file %s: %w", targetPath, rec.ID, err)
		}
		if exists {
			if err := verifyExistingMigrateTarget(ctx, target, targetPath, targetOpts, rec.FileHash); err != nil {
				return fmt.Errorf("dry-run: target conflict for file %s: %w", rec.ID, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("dry-run: iterate source files: %w", err)
	}
	return nil
}

func dryRunTargetProbeFileTypes(ctx context.Context, pool *pgxpool.Pool, sourceName string, scope migrateScope) ([]string, error) {
	rows, err := pool.Query(ctx,
		`SELECT DISTINCT file_type
		 FROM user_files
		 WHERE storage_backend = $1 AND `+AvailableFileSQL+`
		   AND ($2::uuid IS NULL OR user_id = $2::uuid)
		 ORDER BY file_type`,
		sourceName, scope.arg())
	if err != nil {
		return nil, fmt.Errorf("dry-run: target probe file types: %w", err)
	}
	defer rows.Close()

	var fileTypes []string
	for rows.Next() {
		var fileType string
		if err := rows.Scan(&fileType); err != nil {
			return nil, fmt.Errorf("dry-run: scan target probe file type: %w", err)
		}
		fileTypes = append(fileTypes, fileType)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("dry-run: iterate target probe file types: %w", err)
	}
	return fileTypes, nil
}

func validateDryRunPathOnlySidecars(ctx context.Context, pool *pgxpool.Pool, source, target StorageBackend, bucketFn func(string) string, scope migrateScope) (int64, error) {
	var count int64
	err := forEachPathOnlySidecar(ctx, pool, scope, nil, true, func(path string) error {
		opts := migrBucketOpts(bucketFn, fusionCompanionFileType)
		exists, err := source.Exists(ctx, path, opts)
		if err != nil {
			return fmt.Errorf("dry-run: check path-only sidecar %s: %w", path, err)
		}
		if !exists {
			return nil
		}
		sourceHash, err := hashMigrateBackendFile(ctx, source, path, opts)
		if err != nil {
			return fmt.Errorf("dry-run: read path-only sidecar %s: %w", path, err)
		}
		targetExists, err := target.Exists(ctx, path, opts)
		if err != nil {
			return fmt.Errorf("dry-run: check path-only sidecar target %s: %w", path, err)
		}
		if targetExists {
			if err := verifyExistingMigrateTarget(ctx, target, path, opts, sourceHash); err != nil {
				return fmt.Errorf("dry-run: path-only sidecar target conflict %s: %w", path, err)
			}
		}
		count++
		return nil
	})
	return count, err
}

func migratePathOnlySidecars(ctx context.Context, pool *pgxpool.Pool, source, target StorageBackend, bucketFn func(string) string, scope migrateScope) (int64, error) {
	var migrated int64
	opts := migrBucketOpts(bucketFn, fusionCompanionFileType)
	err := forEachPathOnlySidecar(ctx, pool, scope, nil, true, func(path string) error {
		exists, err := source.Exists(ctx, path, opts)
		if err != nil {
			return fmt.Errorf("check path-only sidecar source %s: %w", path, err)
		}
		if !exists {
			return nil
		}

		sourceHash, err := hashMigrateBackendFile(ctx, source, path, opts)
		if err != nil {
			return fmt.Errorf("hash path-only sidecar source %s: %w", path, err)
		}
		targetExists, err := target.Exists(ctx, path, opts)
		if err != nil {
			return fmt.Errorf("check path-only sidecar target %s: %w", path, err)
		}
		if targetExists {
			if err := verifyExistingMigrateTarget(ctx, target, path, opts, sourceHash); err != nil {
				return fmt.Errorf("path-only sidecar target conflict %s: %w", path, err)
			}
			return nil
		}
		if err := copyMigrateSidecar(ctx, source, target, path, path, opts, opts); err != nil {
			_ = target.Delete(ctx, path, opts)
			return err
		}
		migrated++
		return nil
	})
	return migrated, err
}

// forEachPathOnlySidecar calls fn with the sidecar path of every activity
// without a file of its own, whether or not the sidecar exists. A list limits
// it to these activities, nil does not.
func forEachPathOnlySidecar(ctx context.Context, pool *pgxpool.Pool, scope migrateScope, activityIDs []string, migrating bool, fn func(path string) error) error {
	rows, err := pool.Query(ctx,
		`SELECT id::text, user_id::text
		 FROM activities
		 WHERE file_id IS NULL
		   AND ($1::uuid IS NULL OR user_id = $1::uuid)
		   AND ($2::uuid[] IS NULL OR id = ANY($2::uuid[]))
		   AND (NOT $3 OR activities.user_id NOT IN (`+claimedAccountsSQL+`))
		 ORDER BY user_id, id`, scope.arg(), activityIDs, migrating)
	if err != nil {
		return fmt.Errorf("list path-only sidecar candidates: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var activityID, userID string
		if err := rows.Scan(&activityID, &userID); err != nil {
			return fmt.Errorf("scan path-only sidecar candidate: %w", err)
		}
		if err := fn(pathOnlyActivitySidecarPath(userID, activityID)); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate path-only sidecar candidates: %w", err)
	}
	return nil
}

func pathOnlyActivitySidecarPath(userID, activityID string) string {
	return fmt.Sprintf("%s/activity-%s.meta", userID, activityID)
}

func ensureMigrateTargetRegistryPathFree(ctx context.Context, pool *pgxpool.Pool, currentID, targetName, targetPath string) error {
	var existingID string
	err := pool.QueryRow(ctx,
		`SELECT id::text
		 FROM user_files
		 WHERE storage_backend = $1 AND storage_path = $2 AND id <> $3
		 LIMIT 1`,
		targetName, targetPath, currentID,
	).Scan(&existingID)
	if err == nil {
		return fmt.Errorf("target registry path already exists for %s:%s on row %s", targetName, targetPath, existingID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return fmt.Errorf("check target registry path: %w", err)
}

func cleanupMigrateTargetAfterFailure(ctx context.Context, pool *pgxpool.Pool, target StorageBackend, targetName, targetPath string, opts *BackendOpts, hasSidecar bool) {
	claimed, err := migrateTargetRegistryClaimed(ctx, pool, targetName, targetPath)
	if err != nil {
		slog.Warn("migrate-storage: target cleanup skipped; registry claim check failed",
			"target_backend", targetName, "target_path", targetPath, "error", err)
		return
	}
	if claimed {
		slog.Warn("migrate-storage: target cleanup skipped; target path is now claimed in registry",
			"target_backend", targetName, "target_path", targetPath)
		return
	}
	if err := target.Delete(ctx, targetPath, opts); err != nil {
		slog.Warn("migrate-storage: target cleanup failed", "target_path", targetPath, "error", err)
	}
	if hasSidecar {
		if err := target.Delete(ctx, targetPath+".meta", opts); err != nil {
			slog.Warn("migrate-storage: target sidecar cleanup failed", "target_path", targetPath+".meta", "error", err)
		}
	}
}

func migrateTargetRegistryClaimed(ctx context.Context, pool *pgxpool.Pool, targetName, targetPath string) (bool, error) {
	if pool == nil {
		return false, nil
	}
	var existingID string
	err := pool.QueryRow(ctx,
		`SELECT id::text
		 FROM user_files
		 WHERE storage_backend = $1 AND storage_path = $2
		 LIMIT 1`,
		targetName, targetPath,
	).Scan(&existingID)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return false, err
}

func verifyExistingMigrateTarget(ctx context.Context, target StorageBackend, targetPath string, opts *BackendOpts, expectedHash string) error {
	if expectedHash == "" {
		return fmt.Errorf("target exists at %q but source file_hash is empty; cannot verify idempotency", targetPath)
	}
	gotHash, err := hashMigrateBackendFile(ctx, target, targetPath, opts)
	if err != nil {
		return fmt.Errorf("hash existing target %q: %w", targetPath, err)
	}
	if !strings.EqualFold(gotHash, expectedHash) {
		return fmt.Errorf("target exists at %q with sha256 %s, want %s", targetPath, gotHash, expectedHash)
	}
	return nil
}

func resolveMigrateLocalTargetPath(ctx context.Context, pool *pgxpool.Pool, target StorageBackend, currentID, targetName, initialPath string, opts *BackendOpts, expectedHash string, names *localNames) (string, error) {
	for attempt := range 1000 {
		candidate := numberedName(initialPath, attempt)

		if err := ensureMigrateTargetRegistryPathFree(ctx, pool, currentID, targetName, candidate); err != nil {
			if attempt == 999 {
				return "", err
			}
			continue
		}

		exists, err := target.Exists(ctx, candidate, opts)
		if err != nil {
			return "", fmt.Errorf("check local target %q: %w", candidate, err)
		}
		usable := !exists || verifyExistingMigrateTarget(ctx, target, candidate, opts, expectedHash) == nil
		if usable && names.take(candidate, currentID) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("exhausted local target collision candidates for %q", initialPath)
}

func writeMigrateTarget(ctx context.Context, target StorageBackend, targetPath string, data io.Reader, contentType, expectedHash string, opts *BackendOpts) (int64, string, error) {
	if streaming, ok := target.(StreamingBackend); ok {
		return streaming.WriteStream(ctx, targetPath, data, contentType, false, expectedHash, opts)
	}
	return target.Write(ctx, targetPath, data, contentType, false, opts)
}

func copyMigrateSidecar(ctx context.Context, source, target StorageBackend, sourcePath, targetPath string, sourceOpts, targetOpts *BackendOpts) error {
	rc, err := source.Read(ctx, sourcePath, sourceOpts)
	if err != nil {
		return fmt.Errorf("copy sidecar: read %q: %w", sourcePath, err)
	}
	defer rc.Close()

	h := sha256.New()
	_, writtenHash, err := target.Write(ctx, targetPath, io.TeeReader(rc, h), "application/json", false, targetOpts)
	if err != nil {
		return fmt.Errorf("copy sidecar: write %q: %w", targetPath, err)
	}
	computedHash := hex.EncodeToString(h.Sum(nil))
	if writtenHash != "" && !strings.EqualFold(writtenHash, computedHash) {
		_ = target.Delete(ctx, targetPath, targetOpts)
		return fmt.Errorf("copy sidecar: target hash mismatch for %q: wrote %s computed %s", targetPath, writtenHash, computedHash)
	}
	return nil
}

func hashMigrateBackendFile(ctx context.Context, backend StorageBackend, path string, opts *BackendOpts) (string, error) {
	rc, err := backend.Read(ctx, path, opts)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	h := sha256.New()
	if _, err := io.Copy(h, rc); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func safeMigrateS3ParentSegments(parentType, parentID string) (string, string, error) {
	if strings.Contains(parentType, "/") || strings.Contains(parentType, "\\") || strings.Contains(parentType, "..") || parentType == "" {
		return "", "", fmt.Errorf("invalid parent_type for s3 key: %q", parentType)
	}
	if strings.Contains(parentID, "/") || strings.Contains(parentID, "\\") || strings.Contains(parentID, "..") || parentID == "" {
		return "", "", fmt.Errorf("invalid parent_id for s3 key: %q", parentID)
	}
	return parentType, parentID, nil
}

// isUniqueViolation returns true if err is a PostgreSQL unique_violation (23505).
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return true
	}
	return false
}

// A claimed account can still have active and archived registrations.
// Keep the original storage available until the purge has finished.
func reportMigrationSource(ctx context.Context, pool *pgxpool.Pool, source string, scope migrateScope, cleanup bool) error {
	var pending, remaining int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE NOT (`+AvailableFileSQL+`)), count(*)
 FROM user_files WHERE storage_backend=$1 AND ($2::uuid IS NULL OR user_id=$2)`, source, scope.arg()).Scan(&pending, &remaining); err != nil {
		return fmt.Errorf("migrate-storage: check source: %w", err)
	}
	if pending > 0 {
		slog.Warn("migrate-storage: keep the original storage accessible until account deletion finishes", "backend", source, "files", pending)
	} else if cleanup && remaining == 0 {
		fmt.Fprintf(os.Stderr, "cleanup-source: physical objects can now be removed from %s using native tooling\n", source)
	} else if cleanup {
		fmt.Fprintf(os.Stderr, "cleanup-source: WARNING: %d files still registered on %s backend\n", remaining, source)
	}
	return nil
}

// migrBucketOpts constructs BackendOpts with the correct S3 bucket for a file type.
func migrBucketOpts(bucketFn func(string) string, fileType string) *BackendOpts {
	if bucketFn == nil {
		return nil
	}
	b := bucketFn(fileType)
	if b == "" {
		return nil
	}
	return &BackendOpts{Bucket: b}
}

// printMigrProgress prints an ASCII progress bar to stderr.
// Example: [=====>    ] 312/1654 (18.9%) — 4.2 GB / 22.1 GB — ETA: 12m
func printMigrProgress(done, total, bytes int64, start time.Time) {
	if total <= 0 {
		fmt.Fprintf(os.Stderr, "\rmigrated: %d files, %s", done, formatMigrBytes(bytes))
		return
	}

	pct := float64(done) / float64(total) * 100
	elapsed := time.Since(start)
	var eta string
	if done > 0 && pct < 100 {
		remaining := float64(elapsed) * (float64(total) - float64(done)) / float64(done)
		eta = formatMigrDuration(time.Duration(remaining))
	} else {
		eta = "done"
	}

	const barWidth = 20
	filled := min(int(pct/100*barWidth), barWidth)
	bar := strings.Repeat("=", filled)
	if filled < barWidth {
		bar += ">"
		bar += strings.Repeat(" ", barWidth-filled-1)
	}

	fmt.Fprintf(os.Stderr, "\r[%s] %d/%d (%.1f%%) — %s — ETA: %s    ",
		bar, done, total, pct, formatMigrBytes(bytes), eta)
}

// formatMigrBytes formats byte counts for human display.
func formatMigrBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// formatMigrDuration formats a duration for human display.
func formatMigrDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%.1fh", d.Hours())
}

// extractTagsForFile queries domain tables for schema rendering tags.
// Used by S3→Local migration to compute schema-based local paths.
//
// Returns nil when parentID is nil/empty — callers should then fall back to
// a flat path of the form {userDir}/{dir}/{hash}{ext}.
func extractTagsForFile(ctx context.Context, pool *pgxpool.Pool, fileType, parentType string, parentID *string) map[string]string {
	if parentID == nil || *parentID == "" {
		return nil
	}
	tags := make(map[string]string)

	switch parentType {
	case "activity":
		var startedAt time.Time
		var format, source, sportType, subType, title, city, country string
		var distanceM float64
		var elapsedTimeS int
		var elevationGainM float64
		var isElectric, isIndoor, isVirtual, isCommute bool
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(original_file_format, ''), COALESCE(source, ''),
			        started_at, sport_type,
			        COALESCE(sub_type, ''),
			        COALESCE(NULLIF(title, ''), NULLIF(title_auto, ''), ''),
			        COALESCE(start_city, ''), COALESCE(start_country, ''),
			        COALESCE(distance_m, 0), COALESCE(elapsed_time_s, 0),
			        COALESCE(elevation_gain_m, 0),
			        COALESCE(is_electric, false), COALESCE(is_indoor, false),
			        COALESCE(is_virtual, false), COALESCE(is_commute, false)
			 FROM activities WHERE id = $1`, *parentID,
		).Scan(&format, &source, &startedAt, &sportType, &subType, &title, &city, &country,
			&distanceM, &elapsedTimeS, &elevationGainM, &isElectric, &isIndoor, &isVirtual, &isCommute)
		if err == nil {
			tags = ActivitySchemaTags(ActivitySchemaTagsInput{
				Format:         format,
				Source:         source,
				StartedAt:      startedAt,
				SportType:      sportType,
				SubType:        subType,
				Title:          title,
				City:           city,
				Country:        country,
				DistanceM:      distanceM,
				ElapsedTimeS:   elapsedTimeS,
				ElevationGainM: elevationGainM,
				IsElectric:     isElectric,
				IsIndoor:       isIndoor,
				IsVirtual:      isVirtual,
				IsCommute:      isCommute,
			})
		}

	case "route":
		var title, sportType string
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(title, ''), COALESCE(sport_type, '')
			 FROM routes WHERE id = $1`, *parentID,
		).Scan(&title, &sportType)
		if err == nil {
			if title != "" {
				tags["title"] = title
			}
			if sportType != "" {
				tags["sport"] = sportType
			}
		}

	case "gear":
		var name, category string
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(name, ''), COALESCE(category, '')
			 FROM gear WHERE id = $1`, *parentID,
		).Scan(&name, &category)
		if err == nil {
			if name != "" {
				tags["title"] = name
			}
			if category != "" {
				tags["category"] = category
			}
		}

	case "gear_component":
		var name, category string
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(name, ''), COALESCE(category, '')
			 FROM gear_components WHERE id = $1`, *parentID,
		).Scan(&name, &category)
		if err == nil {
			if name != "" {
				tags["title"] = name
			}
			if category != "" {
				tags["category"] = category
			}
		}

	case "tag":
		var name string
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(name, '') FROM tags WHERE id = $1`, *parentID,
		).Scan(&name)
		if err == nil && name != "" {
			tags["title"] = name
		}

	case "marker":
		var name string
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(name, '') FROM markers WHERE id = $1`, *parentID,
		).Scan(&name)
		if err == nil && name != "" {
			tags["title"] = name
		}

	case "photo":
		// Photos are media attached to an activity; pull tags from the activity.
		var activityID string
		err := pool.QueryRow(ctx,
			`SELECT COALESCE(activity_id::text, '') FROM activity_photos WHERE id = $1`, *parentID,
		).Scan(&activityID)
		if err == nil && activityID != "" {
			return extractTagsForFile(ctx, pool, fileType, "activity", &activityID)
		}
	}

	// Always include the current year/month as fallback so schema variables
	// never render as "unknown" for parent types we have partial data on.
	if _, ok := tags["year"]; !ok {
		now := time.Now()
		tags["year"] = now.Format("2006")
		tags["month"] = now.Format("01")
		tags["day"] = now.Format("02")
	}

	return tags
}
