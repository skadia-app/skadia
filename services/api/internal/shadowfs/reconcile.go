package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"golang.org/x/sync/errgroup"
)

// ReconcileJob performs consistency checks between the filesystem and the
// user_files registry. It is designed to be run periodically (daily cron)
// or triggered manually via the admin API.
type ReconcileJob struct {
	pool         *pgxpool.Pool
	local        StorageBackend      // nil when no local path configured
	s3           StorageBackend      // nil when no S3 configured
	basePath     string              // for local orphan walk
	bucketFn     func(string) string // fileType → S3 bucket
	renderer     *SchemaRenderer
	settings     *settings.SettingsStore
	keepVersions int
	KeepMissing  bool // Keep records of missing files during a storage override.
}

// ReconcileResult summarises all findings from a reconciliation run.
type ReconcileResult struct {
	OrphanedFiles   int      `json:"orphaned_files"`
	DanglingRecords int      `json:"dangling_records"`
	MissingKept     int      `json:"missing_kept,omitempty"`
	DanglingCleaned int      `json:"dangling_cleaned"` // S3 records with missing objects
	SizeMismatches  int      `json:"size_mismatches"`
	ArchivedCleaned int      `json:"archived_cleaned"`
	TempCleaned     int      `json:"temp_cleaned"`
	DuplicatePaths  int      `json:"duplicate_paths"`
	PurgingCleaned  int      `json:"purging_cleaned"`
	RenameFixed     int      `json:"rename_fixed"`
	OrphanWarnings  int      `json:"orphan_warnings"`            // S3 objects with no registry entry
	UnknownAccounts int      `json:"unknown_account_objects"`    // those of OrphanWarnings whose account does not exist
	ArchiveWarnings []string `json:"archive_warnings,omitempty"` // users with >1GB archives
}

// NewReconcileJob creates a new reconciliation job.
// local and s3 may be nil if the respective backend is not configured.
// bucketFn maps fileType → S3 bucket name (may be nil when s3 is nil).
// A nil settings store skips lockdown enforcement.
func NewReconcileJob(pool *pgxpool.Pool, local, s3 StorageBackend, basePath string, bucketFn func(string) string, renderer *SchemaRenderer, store *settings.SettingsStore, keepVersions int) *ReconcileJob {
	return &ReconcileJob{
		pool:         pool,
		local:        local,
		s3:           s3,
		basePath:     basePath,
		bucketFn:     bucketFn,
		renderer:     renderer,
		settings:     store,
		keepVersions: keepVersions,
	}
}

// ReconcileChecks is the number of checks Run executes.
const ReconcileChecks = 11

// Run executes all reconciliation checks and returns the combined result.
// A failed check does not stop the others; its error is part of the returned
// one, next to the result of the checks that worked.
// The provided progressFn is called after each check with the current check
// index (1–ReconcileChecks); passing nil is valid if progress tracking is not needed.
func (j *ReconcileJob) Run(ctx context.Context, progressFn func(current int)) (ReconcileResult, error) {
	var result ReconcileResult

	type check struct {
		name string
		fn   func(ctx context.Context, r *ReconcileResult) error
	}

	checks := [ReconcileChecks]check{
		{"orphaned_files", j.checkOrphanedFiles},
		{"dangling_records", j.checkDanglingRecords},
		{"size_mismatches", j.checkSizeMismatches},
		{"archived_cleanup", j.checkArchivedVersionCleanup},
		{"temp_cleanup", j.checkTempCleanup},
		{"duplicate_paths", j.checkDuplicatePaths},
		{"purging_cleanup", j.checkPurgingCleanup},
		{"rename_cleanup", j.checkRenameCleanup},
		{"archive_warnings", j.checkArchiveWarnings},
		{"s3_dangling", j.checkS3Dangling},
		{"s3_orphans", j.checkS3Orphans},
	}

	var errs []error
	for i, c := range checks {
		if ctx.Err() != nil {
			return result, errors.Join(append(errs, ctx.Err())...)
		}
		slog.Info("shadowfs reconcile: running check", "check", c.name, "index", i+1)
		if err := c.fn(ctx, &result); err != nil {
			slog.Error("shadowfs reconcile: check failed", "check", c.name, "error", err)
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
		}
		if progressFn != nil {
			progressFn(i + 1)
		}
	}

	slog.Info("shadowfs reconcile: complete",
		"orphaned_files", result.OrphanedFiles,
		"dangling_records", result.DanglingRecords,
		"dangling_cleaned", result.DanglingCleaned,
		"missing_kept", result.MissingKept,
		"size_mismatches", result.SizeMismatches,
		"archived_cleaned", result.ArchivedCleaned,
		"temp_cleaned", result.TempCleaned,
		"duplicate_paths", result.DuplicatePaths,
		"purging_cleaned", result.PurgingCleaned,
		"rename_fixed", result.RenameFixed,
		"orphan_warnings", result.OrphanWarnings,
		"unknown_account_objects", result.UnknownAccounts,
		"archive_warnings", len(result.ArchiveWarnings),
	)
	return result, errors.Join(errs...)
}

// ---------- Check 1: Orphaned files ----------
// Files on disk with no registry entry. Only considers files with mtime >1h ago.
// Logs only — does NOT delete.
// By design: orphaned files are logged but NOT auto-deleted. Manual cleanup via admin dashboard. This prevents data loss from false positives during concurrent writes.
//
// Memory constraint: all registry storage_paths are loaded into a map for O(1)
// lookup during the filesystem walk. At ~100 bytes per path this is ~10 MB for
// 100k files, which is acceptable. For future large deployments (>100k files)
// consider a batched/streaming approach (e.g., sort both sets and merge-scan).
func (j *ReconcileJob) checkOrphanedFiles(ctx context.Context, r *ReconcileResult) error {
	if j.local == nil {
		return nil
	}
	// L11: Build a set of ALL known storage_paths (including archived) from the registry.
	// Archived files have storage_paths pointing into _archive/ directories, and these
	// must be in knownPaths so they are not flagged as orphans during the walk.
	rows, err := j.pool.Query(ctx,
		`SELECT storage_path FROM user_files WHERE storage_backend = 'local'`)
	if err != nil {
		return fmt.Errorf("query registry paths: %w", err)
	}
	defer rows.Close()

	knownPaths := make(map[string]struct{})
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return fmt.Errorf("scan storage_path: %w", err)
		}
		if rel, ok := libraryPath(j.basePath, p, "local"); ok {
			knownPaths[rel] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate registry paths: %w", err)
	}

	const largeRegistryThreshold = 100_000
	if len(knownPaths) > largeRegistryThreshold {
		slog.Warn("shadowfs reconcile: registry is very large, checkOrphanedFiles loads all paths into memory",
			"count", len(knownPaths),
			"hint", "consider batched reconciliation for registries with >100k files")
	}

	cutoff := time.Now().Add(-1 * time.Hour)

	err = filepath.WalkDir(j.basePath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil // skip unreadable entries
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			name := d.Name()
			// Skip special directories — these are not tracked in user_files.
			// L11: Do NOT skip _archive/ — archived files are tracked in user_files
			// and must be included in orphan detection.
			// NOTE: _edits is NOT skipped — edit sidecars are tracked in user_files
			// (file_type='edit') and must be included in orphan detection so that
			// edits whose parent activity was deleted are caught and logged.
			if name == "_temp" || name == "_cache" {
				return fs.SkipDir
			}
			return nil
		}

		// Skip sidecar/metadata files.
		if strings.HasSuffix(path, ".meta") || strings.HasSuffix(path, ".meta.json") {
			return nil
		}

		relPath, err := filepath.Rel(j.basePath, path)
		if err != nil {
			return nil
		}

		if _, ok := knownPaths[relPath]; ok {
			return nil // registered — not orphaned
		}

		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().After(cutoff) {
			return nil // too recent — might be an in-flight write
		}

		slog.Warn("shadowfs reconcile: orphaned file (no registry entry)",
			"path", relPath, "size", info.Size(), "mtime", info.ModTime())
		r.OrphanedFiles++
		return nil
	})
	return err
}

// keepIfMostMissing returns an error when more than half of the registered files
// of a storage location are missing. Then the location itself is the likely
// cause (mount missing, other or empty bucket configured), and no record may be
// deleted: the files may still exist elsewhere.
func keepIfMostMissing(missing, total int, what string) error {
	if 2*missing <= total {
		return nil
	}
	return fmt.Errorf("%d of %d %s not found, records kept: check the storage settings", missing, total, what)
}

func (j *ReconcileJob) retainMissing(r *ReconcileResult, backend string, missing int) bool {
	if !j.KeepMissing {
		return false
	}
	if missing > 0 {
		r.MissingKept += missing
		slog.Warn("reconcile: keeping records of missing files because SKADIA_ALLOW_STORAGE_MISMATCH=true", "backend", backend, "missing", missing)
	}
	return true
}

// missingFile is a registry record whose file was not found.
type missingFile struct {
	id, path, userID string
	updatedAt        time.Time
}

// deleteMissing deletes the record of a missing file and reports whether it
// did. A record that changed since the check stays: the file may have been
// moved or stored again.
func (j *ReconcileJob) deleteMissing(ctx context.Context, backend string, f missingFile) (bool, error) {
	// L60: Include user_id as defense-in-depth to prevent accidental cross-user
	// deletion if the id column ever has an unexpected collision.
	tag, err := j.pool.Exec(ctx,
		`DELETE FROM user_files WHERE id = $1 AND user_id = $2 AND storage_backend = $3
		    AND storage_path = $4 AND updated_at = $5 AND NOT is_renaming`,
		f.id, f.userID, backend, f.path, f.updatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ---------- Check 2: Dangling records ----------
// Registry entries with no physical file. DELETE the record.
func (j *ReconcileJob) checkDanglingRecords(ctx context.Context, r *ReconcileResult) error {
	if j.local == nil {
		return nil
	}
	rows, err := j.pool.Query(ctx,
		`SELECT id, storage_path, user_id, updated_at FROM user_files
		 WHERE storage_backend = 'local' AND status != 'purging'
		   AND is_renaming = false
		   AND updated_at < NOW() - INTERVAL '1 hour'`)
	if err != nil {
		return fmt.Errorf("query records: %w", err)
	}
	defer rows.Close()

	var toDelete []missingFile
	var scanned int

	for rows.Next() {
		var d missingFile
		if err := rows.Scan(&d.id, &d.path, &d.userID, &d.updatedAt); err != nil {
			return fmt.Errorf("scan record: %w", err)
		}
		scanned++
		rel, ok := libraryPath(j.basePath, d.path, "local")
		if !ok {
			continue
		}
		fullPath := filepath.Join(j.basePath, rel)
		if _, err := os.Stat(fullPath); os.IsNotExist(err) {
			toDelete = append(toDelete, d)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate records: %w", err)
	}

	if scanned > 100_000 {
		slog.Warn("shadowfs reconcile: checkDanglingRecords scanned large number of records — consider batched approach",
			"scanned", scanned, "dangling", len(toDelete))
	}

	if j.retainMissing(r, "local", len(toDelete)) {
		return nil
	}

	var totalLocal int
	if countErr := j.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM user_files WHERE storage_backend = 'local' AND status != 'purging'`,
	).Scan(&totalLocal); countErr != nil {
		return fmt.Errorf("count local records for safety check: %w", countErr)
	}
	if err := keepIfMostMissing(len(toDelete), totalLocal, "local files"); err != nil {
		return err
	}

	for _, d := range toDelete {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		deleted, err := j.deleteMissing(ctx, "local", d)
		if err != nil {
			slog.Error("shadowfs reconcile: failed to delete dangling record",
				"file_id", d.id, "error", err)
			continue
		}
		if !deleted {
			continue
		}
		r.DanglingRecords++
		slog.Warn("shadowfs reconcile: removed dangling record (no physical file)",
			"file_id", d.id, "path", d.path, "user_id", d.userID)
	}
	return nil
}

// ---------- Check 3: Size mismatch ----------
// File size on disk differs from registry size_bytes. UPDATE the registry.
func (j *ReconcileJob) checkSizeMismatches(ctx context.Context, r *ReconcileResult) error {
	if j.local == nil {
		return nil
	}
	rows, err := j.pool.Query(ctx,
		`SELECT id, storage_path, size_bytes FROM user_files
		 WHERE storage_backend = 'local' AND status = 'active'`)
	if err != nil {
		return fmt.Errorf("query records: %w", err)
	}
	defer rows.Close()

	type mismatch struct {
		id       string
		path     string
		dbSize   int64
		diskSize int64
	}
	var fixes []mismatch

	for rows.Next() {
		var id, path string
		var dbSize int64
		if err := rows.Scan(&id, &path, &dbSize); err != nil {
			return fmt.Errorf("scan record: %w", err)
		}
		rel, ok := libraryPath(j.basePath, path, "local")
		if !ok {
			continue
		}
		fullPath := filepath.Join(j.basePath, rel)
		info, err := os.Stat(fullPath)
		if err != nil {
			continue // missing file handled by check 2
		}
		if info.Size() != dbSize {
			fixes = append(fixes, mismatch{id: id, path: rel, dbSize: dbSize, diskSize: info.Size()})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate records: %w", err)
	}

	for _, m := range fixes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Also rehash: a size change means the old hash is stale. Without this,
		// watcher move-detection (hash+size) produces false negatives.
		fullPath := filepath.Join(j.basePath, m.path)
		// L63: Validate path is not a symlink escaping basePath before hashing.
		// os.Stat follows symlinks, so a symlink to a large external file could
		// produce a misleading size. Reject it here for safety.
		if err := validateWatcherPath(fullPath, j.basePath); err != nil {
			slog.Warn("shadowfs reconcile: size mismatch path validation failed — skipping",
				"file_id", m.id, "path", m.path, "error", err)
			continue
		}
		var newHash *string
		if h, err := hashFile(fullPath); err == nil {
			newHash = &h
		} else {
			slog.Warn("shadowfs reconcile: rehash failed for size mismatch",
				"file_id", m.id, "path", m.path, "error", err)
		}
		slog.Warn("shadowfs reconcile: size mismatch, updating registry",
			"file_id", m.id, "path", m.path, "db_size", m.dbSize, "disk_size", m.diskSize)
		if newHash != nil {
			if _, err := j.pool.Exec(ctx,
				`UPDATE user_files SET size_bytes = $1, file_hash = $2, updated_at = NOW() WHERE id = $3`,
				m.diskSize, *newHash, m.id); err != nil {
				slog.Error("shadowfs reconcile: failed to update size+hash",
					"file_id", m.id, "error", err)
				continue
			}
		} else if _, err := j.pool.Exec(ctx,
			`UPDATE user_files SET size_bytes = $1, updated_at = NOW() WHERE id = $2`,
			m.diskSize, m.id); err != nil {
			slog.Error("shadowfs reconcile: failed to update size",
				"file_id", m.id, "error", err)
			continue
		}
		r.SizeMismatches++
	}
	return nil
}

// ---------- Check 4: Archived version cleanup ----------
// If keepVersions >= 0, delete oldest archived versions beyond the limit per
// (user_id, file_type, parent_id) group.
func (j *ReconcileJob) checkArchivedVersionCleanup(ctx context.Context, r *ReconcileResult) error {
	if j.keepVersions < 0 {
		return nil // -1 means keep all
	}

	// Find groups that exceed the version limit.
	rows, err := j.pool.Query(ctx, `
		SELECT user_id, file_type, parent_id, COUNT(*) as cnt
		FROM user_files
		WHERE status = 'archived' AND storage_backend = 'local' AND parent_id IS NOT NULL
		GROUP BY user_id, file_type, parent_id
		HAVING COUNT(*) > $1`, j.keepVersions)
	if err != nil {
		return fmt.Errorf("query archived groups: %w", err)
	}
	defer rows.Close()

	type group struct {
		userID, fileType string
		parentID         *string
		count            int
	}
	var groups []group

	for rows.Next() {
		var g group
		if err := rows.Scan(&g.userID, &g.fileType, &g.parentID, &g.count); err != nil {
			return fmt.Errorf("scan group: %w", err)
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate groups: %w", err)
	}

	for _, g := range groups {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Get the IDs to delete: oldest first, skip keepVersions newest.
		excess, err := j.pool.Query(ctx, `
			SELECT id, storage_path FROM user_files
			WHERE user_id = $1 AND file_type = $2 AND parent_id = $3 AND status = 'archived'
				AND storage_backend = 'local'
			ORDER BY created_at ASC
			LIMIT $4`,
			g.userID, g.fileType, g.parentID, g.count-j.keepVersions)
		if err != nil {
			slog.Error("shadowfs reconcile: failed to query excess archives",
				"user_id", g.userID, "error", err)
			continue
		}

		type entry struct {
			id, path string
		}
		var toRemove []entry
		for excess.Next() {
			var e entry
			if err := excess.Scan(&e.id, &e.path); err != nil {
				slog.Error("shadowfs reconcile: scan excess archive", "error", err)
				continue
			}
			toRemove = append(toRemove, e)
		}
		excess.Close()
		if err := excess.Err(); err != nil {
			slog.Error("shadowfs reconcile: archived cleanup scan", "err", err)
		}

		for _, e := range toRemove {
			rel, ok := libraryPath(j.basePath, e.path, "local")
			if !ok {
				continue
			}
			fullPath := filepath.Join(j.basePath, rel)

			// M12: Validate path is not a symlink escaping basePath before removal.
			if err := validateWatcherPath(fullPath, j.basePath); err != nil {
				slog.Warn("shadowfs reconcile: archived file path validation failed — skipping",
					"file_id", e.id, "path", fullPath, "error", err)
				continue
			}

			// M42/L45: Delete DB record first, then file.
			// A dangling file is safe (reconciler catches orphans);
			// a dangling DB record pointing at a deleted file is worse.
			if _, err := j.pool.Exec(ctx,
				`DELETE FROM user_files WHERE id = $1`, e.id); err != nil {
				slog.Error("shadowfs reconcile: failed to delete archive record",
					"file_id", e.id, "error", err)
				continue
			}
			if err := os.Remove(fullPath); err != nil && !os.IsNotExist(err) {
				slog.Error("shadowfs reconcile: failed to remove archived file",
					"file_id", e.id, "path", fullPath, "error", err)
			}
			cleanEmptyDirs(filepath.Dir(fullPath), j.basePath)
			r.ArchivedCleaned++
		}
	}
	return nil
}

// ---------- Check 5: Temp cleanup ----------
// Files in _temp/ directories older than 30 days without a registration or pending import.
func (j *ReconcileJob) checkTempCleanup(ctx context.Context, r *ReconcileResult) error {
	if j.local == nil {
		return nil
	}
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	var names registeredNames
	var root *os.Root
	defer func() {
		if root != nil {
			root.Close()
		}
	}()

	var failures []error
	err := walkExpiredTemp(ctx, j.basePath, cutoff, func(path, relPath string, mtime time.Time) error {
		// Load the registry only when the walk finds an expired file.
		if names == nil {
			var err error
			names, err = j.tempRegistrations(ctx)
			if err != nil {
				return err
			}
			root, err = os.OpenRoot(j.basePath)
			if err != nil {
				return err
			}
		}
		registered, err := names.contains(root, relPath)
		if err == nil && !registered {
			err = j.removeStaleTemp(ctx, r, path, relPath, mtime)
		}
		if err != nil {
			failures = append(failures, err)
		}
		return nil
	})
	return errors.Join(append(failures, err)...)
}

func walkExpiredTemp(ctx context.Context, base string, cutoff time.Time, visit func(string, string, time.Time) error) error {
	var failures []error
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, walkErr error) error {
		if errors.Is(walkErr, fs.ErrNotExist) {
			return nil
		}
		if walkErr != nil {
			failures = append(failures, walkErr)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		relPath, info, err := expiredTempFile(base, path, d, cutoff)
		if err != nil {
			failures = append(failures, err)
			return nil
		}
		if info == nil {
			return nil
		}
		return visit(path, relPath, info.ModTime())
	})
	return errors.Join(append(failures, err)...)
}

func expiredTempFile(base, path string, d fs.DirEntry, cutoff time.Time) (string, fs.FileInfo, error) {
	if d.IsDir() {
		return "", nil, nil
	}
	rel, err := filepath.Rel(base, path)
	if err != nil || !isTempPath(rel) {
		return "", nil, err
	}
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil || info.ModTime().After(cutoff) {
		return "", nil, err
	}
	return rel, info, nil
}

func (j *ReconcileJob) removeStaleTemp(ctx context.Context, r *ReconcileResult, path, relPath string, mtime time.Time) error {
	// Check if this file is referenced by an active import_queue entry.
	// import_queue only stores original_filename (no storage_path column),
	// so we match by bare filename. The match is NOT user-scoped: two users
	// with identically-named temp files produce a false positive (we skip
	// deletion). This is safe-side: conservative skip beats accidental removal.
	// Future: add a storage_path column to import_queue for exact matching.
	var exists bool
	if err := j.pool.QueryRow(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM import_queue
			WHERE status IN ('pending', 'processing')
			  AND original_filename = $1
		)`, filepath.Base(path)).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil // still referenced
	}

	// M12: Validate path is not a symlink escaping basePath before removal.
	if err := validateWatcherPath(path, j.basePath); err != nil {
		info, statErr := os.Lstat(path)
		if errors.Is(statErr, fs.ErrNotExist) {
			return nil
		}
		if statErr == nil && info.Mode()&fs.ModeSymlink != 0 {
			slog.Warn("shadowfs reconcile: keeping temp link without a target in the library", "path", relPath)
			return nil
		}
		return err
	}

	slog.Info("shadowfs reconcile: removing stale temp file",
		"path", relPath, "mtime", mtime)
	if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	cleanEmptyDirs(filepath.Dir(path), j.basePath)
	r.TempCleaned++
	return nil
}

// ---------- Check 6: Duplicate storage_path ----------
// Multiple registry entries with the same storage_path. Log warning.
func (j *ReconcileJob) checkDuplicatePaths(ctx context.Context, r *ReconcileResult) error {
	rows, err := j.pool.Query(ctx, `
		SELECT storage_path FROM user_files WHERE storage_backend = 'local'`)
	if err != nil {
		return fmt.Errorf("query duplicate paths: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return fmt.Errorf("scan duplicate: %w", err)
		}
		if path, ok := libraryPath(j.basePath, raw, "local"); ok {
			counts[path]++
		}
	}
	for path, cnt := range counts {
		if cnt < 2 {
			continue
		}
		slog.Warn("shadowfs reconcile: duplicate storage_path",
			"path", path, "count", cnt)
		r.DuplicatePaths++
	}
	return rows.Err()
}

// ---------- Check 7: Purging cleanup ----------
// Records with status='purging' where the physical file is already gone. DELETE record.
func (j *ReconcileJob) checkPurgingCleanup(ctx context.Context, r *ReconcileResult) error {
	if j.local == nil {
		return nil
	}
	rows, err := j.pool.Query(ctx,
		`SELECT id, storage_path, user_id FROM user_files
		 WHERE storage_backend = 'local' AND status = 'purging'`)
	if err != nil {
		return fmt.Errorf("query purging records: %w", err)
	}
	defer rows.Close()

	type entry struct {
		id, path, userID string
	}
	var toDelete []entry

	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.id, &e.path, &e.userID); err != nil {
			return fmt.Errorf("scan purging record: %w", err)
		}
		rel, ok := libraryPath(j.basePath, e.path, "local")
		if !ok {
			continue
		}
		fullPath := filepath.Join(j.basePath, rel)
		if _, err := os.Stat(fullPath); os.IsNotExist(err) {
			toDelete = append(toDelete, e)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate purging records: %w", err)
	}

	for _, e := range toDelete {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Info("shadowfs reconcile: cleaning purging record (file already deleted)",
			"file_id", e.id, "path", e.path)
		// L60: Include user_id as defense-in-depth to prevent accidental cross-user deletion.
		if _, err := j.pool.Exec(ctx,
			`DELETE FROM user_files WHERE id = $1 AND user_id = $2`, e.id, e.userID); err != nil {
			slog.Error("shadowfs reconcile: failed to delete purging record",
				"file_id", e.id, "error", err)
			continue
		}
		r.PurgingCleaned++
	}
	return nil
}

// ---------- Check 8: Rename cleanup ----------
// Records with is_renaming=true: re-render the path from current schema,
// retry the rename, or finalize if already at target.
// NOTE: Crashed renames may leave a second name of a file. These are detected
// by checkOrphanedFiles (Check 1) and logged. The name in the record counts.
func (j *ReconcileJob) checkRenameCleanup(ctx context.Context, r *ReconcileResult) error {
	if j.local == nil {
		return nil
	}
	rows, err := j.pool.Query(ctx,
		`SELECT uf.id, uf.user_id, uf.storage_path, uf.file_type, uf.file_name,
		        COALESCE(u.library_dir_name, uf.user_id::text) AS user_dir
		 FROM user_files uf
		 JOIN users u ON u.id = uf.user_id
		 WHERE uf.is_renaming = true AND uf.storage_backend = 'local'`)
	if err != nil {
		return fmt.Errorf("query renaming records: %w", err)
	}
	defer rows.Close()

	type renaming struct {
		id, userID, storagePath, fileType, fileName, userDir string
	}
	var items []renaming

	for rows.Next() {
		var item renaming
		if err := rows.Scan(&item.id, &item.userID, &item.storagePath,
			&item.fileType, &item.fileName, &item.userDir); err != nil {
			return fmt.Errorf("scan renaming record: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate renaming records: %w", err)
	}

	for _, item := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Resolve schema via ResolveUserSchema so that lockdown (library.user_can_edit_schemas=false)
		// prevents user overrides from being applied during reconcile.
		schema, err := ResolveUserSchema(ctx, j.pool, j.settings, j.renderer, item.userID, item.fileType)
		if err != nil {
			slog.Warn("shadowfs reconcile: resolve user schema failed, using built-in default",
				"user_id", item.userID, "file_type", item.fileType, "error", err)
			schema = j.renderer.DefaultSchema(item.fileType)
		}

		rel, ok := libraryPath(j.basePath, item.storagePath, "local")
		if !ok {
			continue
		}
		ext := filepath.Ext(item.fileName)
		// Extract best-effort tags from the existing storage_path so that schema
		// variables ({year}, {sport}, etc.) can be resolved. This may produce a
		// different path than the original rename intent if the path structure
		// doesn't match the schema. Case 1 handles "already at target"; Case 3
		// handles "rename happened but DB not updated". Case 2 uses this as
		// best-effort recovery for interrupted renames.
		tags := extractTagsFromPath(rel, item.fileType)
		rendered := j.renderer.RenderPath(item.fileType, schema, tags, ext)
		targetRel := filepath.Join(item.userDir, DirForType(item.fileType), rendered)

		currentFull := filepath.Join(j.basePath, rel)
		targetFull := filepath.Join(j.basePath, targetRel)

		// Case 1: File is already at the target (or current == target) — just finalize.
		if rel == targetRel {
			if _, err := j.pool.Exec(ctx,
				`UPDATE user_files SET is_renaming = false, updated_at = NOW() WHERE id = $1`,
				item.id); err != nil {
				slog.Error("shadowfs reconcile: failed to finalize rename",
					"file_id", item.id, "error", err)
				continue
			}
			r.RenameFixed++
			continue
		}

		// Case 2: Source file exists — attempt the move.
		if _, err := os.Stat(currentFull); err == nil {
			file := LocalFile{BasePath: j.basePath, ID: item.id, UserID: item.userID, Path: item.storagePath}
			newRel, err := file.Relocate(ctx, j.pool, targetRel, "")
			if err != nil {
				slog.Error("shadowfs reconcile: rename retry failed",
					"file_id", item.id, "from", currentFull, "to", targetFull, "error", err)
				continue
			}
			slog.Info("shadowfs reconcile: rename retry succeeded",
				"file_id", item.id, "from", item.storagePath, "to", newRel)
			r.RenameFixed++
			continue
		}

		// Case 3: Source file missing — check if target already exists
		// (rename happened but DB update failed).
		if _, err := os.Stat(targetFull); err == nil {
			if _, err := j.pool.Exec(ctx,
				`UPDATE user_files SET storage_path = $1, is_renaming = false, updated_at = NOW()
				 WHERE id = $2`, targetRel, item.id); err != nil {
				slog.Error("shadowfs reconcile: failed to finalize moved rename",
					"file_id", item.id, "error", err)
				continue
			}
			slog.Info("shadowfs reconcile: rename finalized (file already at target)",
				"file_id", item.id, "target", targetRel)
			r.RenameFixed++
			continue
		}

		// Both source and target missing — will be caught by check 2 (dangling records).
		slog.Warn("shadowfs reconcile: renaming record with no file at source or target",
			"file_id", item.id, "source", item.storagePath, "target", targetRel)
	}
	return nil
}

// ---------- Check 9: Archive size warning ----------
// Per-user SUM(size_bytes) WHERE status='archived'. Warn if >1GB.
func (j *ReconcileJob) checkArchiveWarnings(ctx context.Context, r *ReconcileResult) error {
	const warnThreshold int64 = 1024 * 1024 * 1024 // 1 GB

	rows, err := j.pool.Query(ctx, `
		SELECT uf.user_id, COALESCE(u.username, uf.user_id::text) AS username,
		       SUM(uf.size_bytes) AS total
		FROM user_files uf
		JOIN users u ON u.id = uf.user_id
		WHERE uf.status = 'archived'
		GROUP BY uf.user_id, u.username
		HAVING SUM(uf.size_bytes) > $1`, warnThreshold)
	if err != nil {
		return fmt.Errorf("query archive sizes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var userID, username string
		var total int64
		if err := rows.Scan(&userID, &username, &total); err != nil {
			return fmt.Errorf("scan archive size: %w", err)
		}
		mb := total / (1024 * 1024)
		msg := fmt.Sprintf("user %s (%s): %d MB archived", username, userID, mb)
		slog.Warn("shadowfs reconcile: large archive", "user_id", userID,
			"username", username, "archive_mb", mb)
		r.ArchiveWarnings = append(r.ArchiveWarnings, msg)
	}
	return rows.Err()
}

// ---------- Check 10: S3 dangling records ----------
// Registry entries with storage_backend='s3' where the S3 object no longer exists.
// DELETE the record, unless the bucket itself cannot be read or most files of
// the type are missing.
func (j *ReconcileJob) checkS3Dangling(ctx context.Context, r *ReconcileResult) error {
	if j.s3 == nil {
		return nil
	}
	rows, err := j.pool.Query(ctx,
		`SELECT id, storage_path, user_id, updated_at, file_type FROM user_files WHERE storage_backend = 's3' AND status IN ('active', 'archived')`)
	if err != nil {
		return fmt.Errorf("query s3 records: %w", err)
	}
	defer rows.Close()

	type entry struct {
		missingFile
		fileType, bucket string
		missing, failed  bool
	}
	var entries []*entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.id, &e.path, &e.userID, &e.updatedAt, &e.fileType); err != nil {
			continue
		}
		if j.bucketFn != nil {
			e.bucket = j.bucketFn(e.fileType)
		}
		entries = append(entries, &e)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate s3 records: %w", err)
	}

	// Fan out S3 HeadObject checks with a bounded worker pool (16 goroutines).
	// Sequential checks would take ~13 min for 10k files at 80ms/request.
	var eg errgroup.Group
	eg.SetLimit(16)
	for _, e := range entries {
		eg.Go(func() error {
			exists, err := j.s3.Exists(ctx, e.path, &BackendOpts{Bucket: e.bucket})
			if err != nil {
				slog.Warn("reconcile: s3 exists check failed", "path", e.path, "err", err)
			}
			e.failed, e.missing = err != nil, err == nil && !exists
			return nil
		})
	}
	_ = eg.Wait() // The checks return no error.

	// The file type decides about the bucket, so each type is judged on its own:
	// other types in the same bucket must not hide that one is looked for in the
	// wrong place. Only files the store gave an answer for count.
	failed, totalMissing := 0, 0
	missing, checked := map[string]int{}, map[string]int{}
	for _, e := range entries {
		switch {
		case e.failed:
			failed++
			continue
		case e.missing:
			totalMissing++
			missing[e.fileType]++
		}
		checked[e.fileType]++
	}
	var errs []error
	if failed > 0 {
		errs = append(errs, fmt.Errorf("%d of %d files not checked", failed, len(entries)))
	}
	if j.retainMissing(r, "s3", totalMissing) {
		return errors.Join(errs...)
	}
	keep := map[string]bool{}
	for fileType, n := range missing {
		if err := keepIfMostMissing(n, checked[fileType], fileType+" files"); err != nil {
			errs = append(errs, err)
			keep[fileType] = true
		}
	}
	buckets := map[string]error{}
	for _, d := range entries {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if !d.missing || keep[d.fileType] {
			continue
		}
		bucketErr, seen := buckets[d.bucket]
		if !seen {
			if bucketErr = j.checkS3BucketReadable(ctx, d.bucket); bucketErr != nil {
				errs = append(errs, fmt.Errorf("bucket %s, records kept: %w", d.bucket, bucketErr))
			}
			buckets[d.bucket] = bucketErr
		}
		if bucketErr != nil {
			continue
		}
		deleted, err := j.deleteMissing(ctx, "s3", d.missingFile)
		if err != nil {
			slog.Error("reconcile: failed to delete dangling S3 record", "id", d.id, "err", err)
			continue
		}
		if !deleted {
			continue
		}
		r.DanglingCleaned++
		slog.Info("reconcile: removed dangling S3 record", "id", d.id, "path", d.path)
	}
	return errors.Join(errs...)
}

// checkS3BucketReadable fails unless the bucket exists and can be listed. A
// request for an object gets the same answer 404 from a missing bucket as for
// a missing object.
func (j *ReconcileJob) checkS3BucketReadable(ctx context.Context, bucket string) error {
	errFound := errors.New("found")
	err := j.s3.ListFunc(ctx, "", &BackendOpts{Bucket: bucket}, func(string) error { return errFound })
	if errors.Is(err, errFound) {
		return nil
	}
	return err
}

// extractTagsFromPath extracts best-effort schema variables from an existing storage path.
// This allows RenderPath to resolve variables like {year}, {sport} during rename cleanup.
//
// L62: The extraction is intentionally best-effort: paths that do not follow the
// canonical schema (e.g. legacy flat layouts) will produce incomplete tags, causing
// RenderPath to leave some variables unreplaced (rendered as empty strings or their
// literal placeholder). This is acceptable — the rename reconciler's Case 1 handles
// "already at target" and Case 3 handles "file already moved"; only Case 2 relies on
// tags for path rendering, and a path that is taken is resolved by Relocate.
func extractTagsFromPath(storagePath, fileType string) map[string]string {
	tags := make(map[string]string)
	parts := strings.Split(filepath.Clean(storagePath), string(filepath.Separator))

	// Walk parts looking for 4-digit year (first match).
	for i, p := range parts {
		if len(p) == 4 && p >= "2000" && p <= "2099" {
			tags["year"] = p
			if i+1 < len(parts) && len(parts[i+1]) == 2 {
				tags["month"] = parts[i+1]
			}
			break
		}
	}

	// Extract sport/title from filename.
	if len(parts) > 0 {
		base := parts[len(parts)-1]
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		segments := strings.SplitN(stem, "_", 4)
		if fileType == "activity" && len(segments) >= 3 {
			tags["day"] = segments[0]
			tags["time"] = segments[1]
			tags["sport"] = segments[2]
		} else {
			tags["title"] = stem
		}
	}

	return tags
}
