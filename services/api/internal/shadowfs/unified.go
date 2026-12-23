package shadowfs

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

var ErrQuotaExceeded = importdiag.ErrQuotaExceeded
var ErrStorageMaintenance = importdiag.ErrStorageMaintenance

// UnifiedShadowFS implements ShadowFS with per-file backend dispatch.
// Replaces LocalShadowFS + S3ShadowFS.
type UnifiedShadowFS struct {
	pool             *pgxpool.Pool
	local            StorageBackend // nil when no local path configured
	s3               StorageBackend // nil when no S3 credentials configured
	target           atomic.Value   // stores string: "local" or "s3"
	basePath         string         // LIBRARY_BASE_PATH (for getUserDir, schema rendering)
	renderer         *SchemaRenderer
	settings         *settings.SettingsStore
	keepVersions     int
	maxUserBytes     int64
	s3BucketDefault  string
	s3BucketActivity string
	s3BucketMedia    string
	// S3 ping cache — avoids a HeadBucket call on every readiness probe.
	s3PingOK atomic.Bool
	s3PingAt atomic.Int64 // unix timestamp of last ping attempt
}

// NewUnifiedShadowFS creates a UnifiedShadowFS.
func NewUnifiedShadowFS(
	pool *pgxpool.Pool,
	local, s3 StorageBackend,
	targetBackend string,
	basePath string,
	renderer *SchemaRenderer,
	store *settings.SettingsStore,
	keepVersions int,
	maxUserBytes int64,
	s3BucketDefault, s3BucketActivity, s3BucketMedia string,
) *UnifiedShadowFS {
	u := &UnifiedShadowFS{
		pool:             pool,
		local:            local,
		s3:               s3,
		basePath:         basePath,
		renderer:         renderer,
		settings:         store,
		keepVersions:     keepVersions,
		maxUserBytes:     maxUserBytes,
		s3BucketDefault:  s3BucketDefault,
		s3BucketActivity: s3BucketActivity,
		s3BucketMedia:    s3BucketMedia,
	}
	u.target.Store(targetBackend)
	return u
}

// PingS3 checks S3 connectivity if an S3 backend is configured.
// Returns nil if S3 is not configured or if the ping succeeds.
//
// Results are cached for 30 seconds to avoid a HeadBucket round-trip on every
// readiness probe (K8s typically probes every 10–15 s). A transient S3 latency
// spike will therefore not immediately flip the pod out of the load balancer.
// All configured unique buckets (default, activity, media) are checked.
func (u *UnifiedShadowFS) PingS3(ctx context.Context) error {
	if u.s3 == nil {
		return nil
	}
	s3be, ok := u.s3.(*S3Backend)
	if !ok {
		return nil
	}

	const cacheTTL = 30
	if u.s3PingOK.Load() && time.Now().Unix()-u.s3PingAt.Load() < cacheTTL {
		return nil
	}

	// Collect unique buckets to check.
	seen := make(map[string]struct{})
	buckets := []string{u.s3BucketDefault}
	seen[u.s3BucketDefault] = struct{}{}
	for _, bkt := range []string{u.s3BucketActivity, u.s3BucketMedia} {
		if bkt != "" {
			if _, dup := seen[bkt]; !dup {
				buckets = append(buckets, bkt)
				seen[bkt] = struct{}{}
			}
		}
	}

	for _, bkt := range buckets {
		if err := s3be.PingBucket(ctx, bkt); err != nil {
			u.s3PingOK.Store(false)
			u.s3PingAt.Store(time.Now().Unix())
			return err
		}
	}

	u.s3PingOK.Store(true)
	u.s3PingAt.Store(time.Now().Unix())
	return nil
}

// S3Configured reports whether an S3 backend is wired up.
func (u *UnifiedShadowFS) S3Configured() bool {
	return u.s3 != nil
}

// backendFor returns the StorageBackend for the given storage_backend value.
func (u *UnifiedShadowFS) backendFor(storageBackend string) (StorageBackend, error) {
	switch storageBackend {
	case "local":
		if u.local == nil {
			return nil, fmt.Errorf("local backend not configured but file has storage_backend=local")
		}
		return u.local, nil
	case "s3":
		if u.s3 == nil {
			return nil, fmt.Errorf("s3 backend not configured but file has storage_backend=s3")
		}
		return u.s3, nil
	default:
		return nil, fmt.Errorf("unknown storage_backend: %q", storageBackend)
	}
}

// targetBackend returns the current write target.
func (u *UnifiedShadowFS) targetBackend() (StorageBackend, string, error) {
	t := u.target.Load().(string)
	be, err := u.backendFor(t)
	return be, t, err
}

// bucketFor returns the S3 bucket for a given file type (Spec §2.2).
func (u *UnifiedShadowFS) bucketFor(fileType string) string {
	switch fileType {
	case "activity", "health":
		if u.s3BucketActivity != "" {
			return u.s3BucketActivity
		}
	case "media", "document", "thumb", "preview":
		if u.s3BucketMedia != "" {
			return u.s3BucketMedia
		}
	}
	return u.s3BucketDefault
}

// BucketFor returns the S3 bucket for a given file type. Exported for Reconciler + admin_storage.
func (u *UnifiedShadowFS) BucketFor(fileType string) string {
	return u.bucketFor(fileType)
}

// bucketOpts returns BackendOpts with the correct bucket for a file type.
func (u *UnifiedShadowFS) bucketOpts(fileType string) *BackendOpts {
	b := u.bucketFor(fileType)
	if b == "" {
		return nil
	}
	return &BackendOpts{Bucket: b}
}

func (u *UnifiedShadowFS) effectiveMaxUserBytes(ctx context.Context) int64 {
	if u.settings != nil {
		cs := u.settings.Get("limits.max_user_storage_bytes")
		if cs.Value != "" {
			n, err := strconv.ParseInt(cs.Value, 10, 64)
			if err == nil && n >= 0 {
				return n
			}
			slog.WarnContext(ctx, "shadowfs: ignoring invalid live storage quota",
				"reason", importdiag.SafeErrorReason(err))
		}
	}
	return u.maxUserBytes
}

func diskUsageWithQuotaCredit(ctx context.Context, q database.Querier, userID, creditFileID string) (int64, error) {
	used, err := diskUsage(ctx, q, userID)
	if err != nil {
		return 0, err
	}
	if creditFileID == "" {
		return used, nil
	}
	var credit int64
	err = q.QueryRow(ctx,
		`SELECT COALESCE(size_bytes, 0)
		 FROM user_files
		 WHERE id = $1 AND user_id = $2 AND status = 'active'
		   AND file_type NOT IN ('thumb', 'preview')`,
		creditFileID, userID,
	).Scan(&credit)
	if err != nil && err != pgx.ErrNoRows {
		return 0, err
	}
	used -= credit
	if used < 0 {
		used = 0
	}
	return used, nil
}

func (u *UnifiedShadowFS) ensureWritableStorage(ctx context.Context) error {
	if u.pool == nil {
		return nil
	}
	var value string
	err := u.pool.QueryRow(ctx,
		`SELECT value
		 FROM system_flags
		 WHERE key = 'maintenance_mode' AND expires_at > NOW()`,
	).Scan(&value)
	if err == nil {
		if value == "" {
			return ErrStorageMaintenance
		}
		return fmt.Errorf("%w: %s", ErrStorageMaintenance, value)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return fmt.Errorf("shadowfs: check storage maintenance mode: %w", err)
}

// getUserDir returns the library directory name for a user.
func (u *UnifiedShadowFS) getUserDir(ctx context.Context, userID string) (string, error) {
	return ResolveLibraryDirName(ctx, u.pool, userID)
}

// getUserDirOrFallback returns the user's library directory name, falling back to the
// raw userID if the user row is gone (e.g. CASCADE delete already ran). Used by
// DeleteAllForUser for the safety-net local RemoveAll.
func (u *UnifiedShadowFS) getUserDirOrFallback(ctx context.Context, userID string) string {
	dir, err := u.getUserDir(ctx, userID)
	if err == nil {
		return dir
	}
	slog.Warn("shadowfs: getUserDir failed, falling back to userID", "userID", userID, "reason", importdiag.LogReason(err))
	return userID // User row gone (CASCADE) — fall back to UUID
}

// allBuckets returns all distinct configured S3 buckets.
func (u *UnifiedShadowFS) allBuckets() []string {
	seen := map[string]bool{}
	var buckets []string
	for _, ft := range UserFacingFileTypes {
		b := u.bucketFor(ft)
		if b != "" && !seen[b] {
			seen[b] = true
			buckets = append(buckets, b)
		}
	}
	return buckets
}

func readerWithContentPeek(data io.Reader) (io.Reader, []byte, error) {
	peek := make([]byte, 512)
	n, err := io.ReadFull(data, peek)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, nil, err
	}
	peek = peek[:n]
	return io.MultiReader(bytes.NewReader(peek), data), peek, nil
}

func canonicalSHA256(value string) (string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 64 {
		return "", false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "", false
		}
	}
	return value, true
}

// Put stores a file and registers it in user_files.
func (u *UnifiedShadowFS) Put(ctx context.Context, entry FileEntry, data io.Reader) (FileRecord, error) {
	return u.PutStream(ctx, entry, data)
}

// PutStream stores a file without forcing callers to buffer the entire object.
func (u *UnifiedShadowFS) PutStream(ctx context.Context, entry FileEntry, data io.Reader) (FileRecord, error) {
	if hash, ok := canonicalSHA256(entry.FileHash); ok && entry.OncePerContent {
		rec, err := findContent(ctx, u.pool, entry, hash)
		if err == nil {
			return rec, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return FileRecord{}, fmt.Errorf("shadowfs: find content: %w", err)
		}
	}
	if err := u.ensureWritableStorage(ctx); err != nil {
		return FileRecord{}, err
	}

	// 1. Validate file_type.
	dir, ok := fileTypeDirName[entry.FileType]
	if !ok {
		return FileRecord{}, fmt.Errorf("shadowfs: unknown file_type: %q", entry.FileType)
	}

	// 2. Validate ParentID as UUID (if set).
	if entry.ParentID != nil && *entry.ParentID != "" {
		if _, err := uuid.Parse(*entry.ParentID); err != nil {
			return FileRecord{}, fmt.Errorf("shadowfs: invalid parent_id: %w", err)
		}
	}

	// 3. Quota pre-check (excludes thumb/preview — they don't count toward quota).
	maxUserBytes := int64(0) // unlimited
	if entry.FileType != "thumb" && entry.FileType != "preview" {
		maxUserBytes = u.effectiveMaxUserBytes(ctx)
	}
	if maxUserBytes > 0 {
		used, err := diskUsageWithQuotaCredit(ctx, u.pool, entry.UserID, entry.QuotaCreditFileID)
		if err != nil {
			return FileRecord{}, fmt.Errorf("shadowfs: quota check: %w", err)
		}
		if used+entry.SizeBytes > maxUserBytes {
			return FileRecord{}, fmt.Errorf("%w: used %d + %d > %d", ErrQuotaExceeded, used, entry.SizeBytes, maxUserBytes)
		}
	}

	ext := sanitizeExt(filepath.Ext(entry.FileName))

	// 4. Get target backend.
	be, targetName, err := u.targetBackend()
	if err != nil {
		return FileRecord{}, err
	}
	opts := u.bucketOpts(entry.FileType)

	stream, peek, readErr := readerWithContentPeek(data)
	if readErr != nil {
		return FileRecord{}, fmt.Errorf("shadowfs: read content header: %w", readErr)
	}
	contentType := DetectContentType(entry.FileName, entry.ContentType, peek)
	expectedHash, hasExpectedSHA := canonicalSHA256(entry.FileHash)

	// 5. Path computation + write (differs by target).
	var storagePath string
	var written int64
	var fileHash string

	streamingBE, ok := be.(StreamingBackend)
	if !ok {
		return FileRecord{}, fmt.Errorf("shadowfs: backend %q does not support streaming writes", targetName)
	}

	switch targetName {
	case "local":
		userDir, err := u.getUserDir(ctx, entry.UserID)
		if err != nil {
			return FileRecord{}, err
		}

		if entry.FileType == "edit" {
			if entry.ParentID == nil {
				return FileRecord{}, fmt.Errorf("shadowfs: edit sidecar requires ParentID")
			}
			storagePath = filepath.Join(userDir, DirForType("edit"), *entry.ParentID+".json")
		} else {
			schema, schemaErr := ResolveUserSchema(ctx, u.pool, u.settings, u.renderer, entry.UserID, entry.FileType)
			if schemaErr != nil {
				return FileRecord{}, fmt.Errorf("shadowfs: resolve schema: %w", schemaErr)
			}
			rendered := u.renderer.RenderPath(entry.FileType, schema, entry.Tags, ext)
			storagePath = filepath.Join(userDir, DirForType(entry.FileType), rendered)
		}

		// Security check.
		if err := ValidateRelPath(u.basePath, storagePath); err != nil {
			return FileRecord{}, err
		}

		if entry.FileType == "edit" { // Edit sidecars replace the previous one.
			written, fileHash, err = streamingBE.WriteStream(ctx, storagePath, stream, contentType, false, expectedHash, opts)
		} else {
			newFileBE, ok := be.(newFileBackend)
			if !ok {
				return FileRecord{}, fmt.Errorf("shadowfs: backend %q cannot name new files", targetName)
			}
			wanted := storagePath
			storagePath, written, fileHash, err = newFileBE.WriteNew(ctx, wanted, stream, expectedHash, func() (string, error) {
				return u.freeName(ctx, wanted)
			})
		}
		if err != nil {
			return FileRecord{}, fmt.Errorf("shadowfs: write: %w", err)
		}

	case "s3":
		if !hasExpectedSHA {
			allData, err := io.ReadAll(io.LimitReader(stream, s3MaxUploadBytes+1))
			if err != nil {
				return FileRecord{}, fmt.Errorf("shadowfs: read s3 upload data: %w", err)
			}
			if len(allData) > s3MaxUploadBytes {
				return FileRecord{}, fmt.Errorf("shadowfs: s3 PutStream requires canonical SHA-256 FileHash for uploads over %d bytes", s3MaxUploadBytes)
			}
			sum := sha256.Sum256(allData)
			fileHash = hex.EncodeToString(sum[:])
			storagePath = s3UploadPath(entry, dir, fileHash, ext)
			w, hash, writeErr := be.Write(ctx, storagePath, bytes.NewReader(allData), contentType, false, opts)
			if writeErr != nil {
				return FileRecord{}, fmt.Errorf("shadowfs: s3 write: %w", writeErr)
			}
			written = w
			fileHash = hash
			break
		}

		fileHash = expectedHash
		storagePath = s3UploadPath(entry, dir, fileHash, ext)
		w, hash, writeErr := streamingBE.WriteStream(ctx, storagePath, stream, contentType, false, expectedHash, opts)
		if writeErr != nil {
			return FileRecord{}, fmt.Errorf("shadowfs: s3 write: %w", writeErr)
		}
		written = w
		fileHash = hash
	}

	// 6. Database INSERT/UPSERT.
	sizeBytes := entry.SizeBytes
	if sizeBytes == 0 {
		sizeBytes = written
	}
	rec, err := u.register(ctx, entry, FileRecord{
		ContentType:    contentType,
		StorageBackend: targetName,
		StoragePath:    storagePath,
		SizeBytes:      sizeBytes,
		FileHash:       &fileHash,
	}, maxUserBytes)
	if err != nil {
		u.discardWritten(ctx, be, targetName, entry, storagePath, opts)
		return FileRecord{}, fmt.Errorf("shadowfs: insert user_files: %w", err)
	}
	if entry.OncePerContent && (rec.StorageBackend != targetName || rec.StoragePath != storagePath) {
		// Another import stored the same content in the meantime.
		u.discardWritten(ctx, be, targetName, entry, storagePath, opts)
	}
	return rec, nil
}

// freeName returns path or, if that is taken, the next name that neither a
// local file nor a record has. The file of a record can be missing.
func (u *UnifiedShadowFS) freeName(ctx context.Context, path string) (string, error) {
	var lookupErr error
	name := resolveCollision(u.basePath, path, func(candidate string) bool {
		if lookupErr != nil {
			return false
		}
		registered := false
		lookupErr = u.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files
			WHERE storage_backend = 'local' AND storage_path = $1)`, candidate).Scan(&registered)
		return registered
	})
	return name, lookupErr
}

// discardWritten removes a file that was written but not registered. It stays
// if a record refers to its path, which also happens when the confirmation of a
// commit is lost; the lock waits for a commit that is still running. An S3 key
// made from the content stays too, because another import may just be
// registering the same object, unless the account is gone.
func (u *UnifiedShadowFS) discardWritten(ctx context.Context, be StorageBackend, backend string, entry FileEntry, storagePath string, opts *BackendOpts) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var keep bool
	err := pgx.BeginFunc(ctx, u.pool, func(tx pgx.Tx) error {
		if err := lockRegistration(ctx, tx, entry.UserID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM user_files WHERE storage_backend = $1 AND storage_path = $2)
			    OR ($3 AND EXISTS (SELECT 1 FROM users WHERE id = $4))`,
			backend, storagePath, backend == "s3" && !entry.DistinctUpload, entry.UserID).Scan(&keep)
	})
	if err == nil && !keep {
		err = be.Delete(ctx, storagePath, opts)
	}
	if err != nil {
		slog.Error("shadowfs: cleanup of an unregistered file failed", "reason", importdiag.LogReason(err))
	}
}

// register adds a written file to user_files. With OncePerContent it returns
// the record of an import that has stored the same content since the check
// before the write instead. A file over the quota (0: none) is not registered,
// so nothing ever refers to a file that is taken back.
//
// The lock is per user and held for this short transaction only, not while the
// file is written.
func (u *UnifiedShadowFS) register(ctx context.Context, entry FileEntry, file FileRecord, maxUserBytes int64) (FileRecord, error) {
	if !entry.OncePerContent && maxUserBytes <= 0 {
		return insertFile(ctx, u.pool, entry, file)
	}
	var rec FileRecord
	err := pgx.BeginFunc(ctx, u.pool, func(tx pgx.Tx) error {
		if err := lockRegistration(ctx, tx, entry.UserID); err != nil {
			return err
		}
		var err error
		if entry.OncePerContent {
			if rec, err = findContent(ctx, tx, entry, *file.FileHash); !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if rec, err = insertFile(ctx, tx, entry, file); err != nil {
			return err
		}
		if entry.OncePerContent && rec.Status != "active" {
			return errors.New("shadowfs: file is being deleted; retry import")
		}
		if maxUserBytes <= 0 {
			return nil
		}
		used, err := diskUsageWithQuotaCredit(ctx, tx, entry.UserID, entry.QuotaCreditFileID)
		if err != nil {
			return fmt.Errorf("quota check: %w", err)
		}
		if used > maxUserBytes {
			return fmt.Errorf("%w: used %d > %d", ErrQuotaExceeded, used, maxUserBytes)
		}
		return nil
	})
	if err != nil {
		return FileRecord{}, err
	}
	return rec, nil
}

// lockRegistration waits for the other registrations of the user.
func lockRegistration(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, advisoryLockKey("shadowfs:register:"+userID))
	return err
}

func insertFile(ctx context.Context, q database.Querier, entry FileEntry, file FileRecord) (FileRecord, error) {
	// Local: plain insert, the file has a name of its own.
	onConflict := ""
	if entry.FileType == "edit" {
		// Edit sidecar: upsert by (user_id, file_type, parent_id) per spec §3.2.
		onConflict = `
			 ON CONFLICT (user_id, file_type, parent_id) WHERE file_type = 'edit' AND parent_id IS NOT NULL DO UPDATE SET
			    size_bytes = EXCLUDED.size_bytes, file_hash = EXCLUDED.file_hash,
			    content_type = EXCLUDED.content_type, storage_backend = EXCLUDED.storage_backend,
			    storage_path = EXCLUDED.storage_path,
			    updated_at = NOW()`
	} else if file.StorageBackend == "s3" {
		// S3: content-addressed — upsert by (storage_backend, storage_path).
		onConflict = `
			 ON CONFLICT (storage_backend, storage_path)
			 DO UPDATE SET file_name = EXCLUDED.file_name, content_type = EXCLUDED.content_type,
			    size_bytes = EXCLUDED.size_bytes, file_hash = EXCLUDED.file_hash, updated_at = NOW()`
	}
	return scanFileRecord(q.QueryRow(ctx,
		`INSERT INTO user_files (user_id, file_type, file_name, content_type, storage_backend,
		    storage_path, size_bytes, file_hash, parent_type, parent_id, has_sidecar, status)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'active')`+onConflict+`
		 RETURNING `+fileRecordColumns,
		entry.UserID, entry.FileType, entry.FileName, file.ContentType, file.StorageBackend,
		file.StoragePath, file.SizeBytes, file.FileHash, entry.ParentType, entry.ParentID, entry.HasSidecar))
}

func s3UploadPath(entry FileEntry, dir, fileHash, ext string) string {
	prefix := entry.UserID + "/" + dir + "/"
	if entry.ParentType != nil && *entry.ParentType != "" && entry.ParentID != nil && *entry.ParentID != "" {
		prefix += *entry.ParentType + "/" + *entry.ParentID + "/"
	}
	if entry.DistinctUpload {
		prefix += uuid.NewString() + "/"
	}
	return prefix + fileHash + ext
}

// Get returns an io.ReadCloser for the file identified by fileID.
// Dispatches to the correct backend based on the file's storage_backend.
func (u *UnifiedShadowFS) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	var backend, storagePath, fileType, status string
	err := u.pool.QueryRow(ctx,
		`SELECT storage_backend, storage_path, file_type, status FROM user_files WHERE id = $1 AND user_id = $2`,
		fileID, userID).Scan(&backend, &storagePath, &fileType, &status)
	if err != nil {
		return nil, fmt.Errorf("shadowfs: file not found: %w", err)
	}
	if status == "purging" {
		return nil, fmt.Errorf("shadowfs: file is being purged")
	}
	be, err := u.backendFor(backend)
	if err != nil {
		return nil, err
	}
	return be.Read(ctx, storagePath, u.bucketOpts(fileType))
}

// Delete removes a file record and its physical storage.
// Physical cleanup failures are logged but do not fail the record deletion.
func (u *UnifiedShadowFS) Delete(ctx context.Context, userID, fileID string) error {
	_, err := u.DeleteWithCleanup(ctx, userID, fileID)
	return err
}

// DeleteWithCleanup removes the record first, then its physical storage.
// cleanupPending reports failed physical cleanup after the record was removed;
// it does not imply an automatic retry. Errors retain Delete's record semantics.
func (u *UnifiedShadowFS) DeleteWithCleanup(ctx context.Context, userID, fileID string) (cleanupPending bool, err error) {
	return u.deleteWithCleanup(ctx, userID, fileID, false)
}

// DeleteUnreferencedWithCleanup retains files with a live reference. A row
// lock prevents another transaction from attaching the file during deletion.
func (u *UnifiedShadowFS) DeleteUnreferencedWithCleanup(ctx context.Context, userID, fileID string) (bool, error) {
	return u.deleteWithCleanup(ctx, userID, fileID, true)
}

type deletedFile struct {
	storagePath, fileType, backend string
	hasSidecar                     bool
}

func deleteFileRow(ctx context.Context, q database.Querier, userID, fileID string) (deletedFile, error) {
	var file deletedFile
	err := q.QueryRow(ctx, `
		DELETE FROM user_files WHERE id = $1 AND user_id = $2
		RETURNING storage_path, file_type, storage_backend, has_sidecar
	`, fileID, userID).Scan(&file.storagePath, &file.fileType, &file.backend, &file.hasSidecar)
	return file, err
}

func (u *UnifiedShadowFS) deleteUnreferencedFileRow(ctx context.Context, userID, fileID string) (deletedFile, error) {
	var file deletedFile
	err := pgx.BeginFunc(ctx, u.pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM user_files WHERE id = $1 AND user_id = $2 FOR UPDATE`, fileID, userID).Scan(&locked); err != nil {
			return err
		}

		// A separate statement sees references committed while acquiring the lock.
		ids, err := database.UnreferencedFileIDs(ctx, tx, userID, []string{locked})
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return pgx.ErrNoRows
		}
		file, err = deleteFileRow(ctx, tx, userID, fileID)
		return err
	})
	return file, err
}

func (u *UnifiedShadowFS) deleteWithCleanup(ctx context.Context, userID, fileID string, unreferencedOnly bool) (cleanupPending bool, err error) {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return false, err
	}

	var file deletedFile
	if unreferencedOnly {
		file, err = u.deleteUnreferencedFileRow(ctx, userID, fileID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
	} else {
		file, err = deleteFileRow(ctx, u.pool, userID, fileID)
	}
	if err != nil {
		return false, fmt.Errorf("shadowfs: delete record: %w", err)
	}
	storagePath, fileType, backend := file.storagePath, file.fileType, file.backend

	be, err := u.backendFor(backend)
	if err != nil {
		slog.Warn("shadowfs: backend not available for cleanup", "file_id", fileID, "backend", backend, "reason", importdiag.LogReason(err))
		return true, nil // DB record deleted, physical cleanup skipped
	}

	if delErr := be.Delete(ctx, storagePath, u.bucketOpts(fileType)); delErr != nil {
		slog.Warn("shadowfs: physical delete failed; manual cleanup may be required", "file_id", fileID, "reason", importdiag.LogReason(delErr))
		cleanupPending = true
	}

	if file.hasSidecar {
		if err := deleteInlineCompanions(ctx, be, storagePath, fileType, u.bucketOpts(fileType)); err != nil {
			slog.Warn("shadowfs: companion delete failed; manual cleanup may be required", "file_id", fileID, "reason", importdiag.LogReason(err))
			cleanupPending = true
		}
	}

	// Clean empty local directories.
	if backend == "local" {
		if localBE, ok := u.local.(*LocalBackend); ok {
			fullPath := filepath.Join(localBE.BasePath(), storagePath)
			cleanEmptyDirs(filepath.Dir(fullPath), localBE.BasePath())
		}
	}

	return cleanupPending, nil
}

// deleteInlineCompanions removes companion sidecars for the given file.
// NOTE: If PutCompanion runs concurrently with Delete on the same file,
// the companion may become orphaned. The reconciler only reports orphaned
// files; removing them requires separate cleanup.
func deleteInlineCompanions(ctx context.Context, be StorageBackend, storagePath, fileType string, opts *BackendOpts) error {
	// All file types use unified .meta suffix.
	return be.Delete(ctx, storagePath+".meta", opts)
}

// Resolve returns metadata for serving a file (local path or S3 presigned URL).
func (u *UnifiedShadowFS) Resolve(ctx context.Context, userID, fileID string) (ResolvedFile, error) {
	var rec FileRecord
	err := u.pool.QueryRow(ctx,
		`SELECT id, user_id, file_type, storage_backend, storage_path, content_type,
			file_name, size_bytes, file_hash, parent_type, parent_id, has_sidecar,
			is_renaming, status, replaced_by, created_at, updated_at
		FROM user_files WHERE id = $1 AND user_id = $2 AND status != 'purging'`, fileID, userID,
	).Scan(&rec.ID, &rec.UserID, &rec.FileType, &rec.StorageBackend, &rec.StoragePath,
		&rec.ContentType, &rec.FileName, &rec.SizeBytes, &rec.FileHash, &rec.ParentType,
		&rec.ParentID, &rec.HasSidecar, &rec.IsRenaming, &rec.Status, &rec.ReplacedBy,
		&rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		return ResolvedFile{}, fmt.Errorf("shadowfs: file not found: %w", err)
	}

	switch rec.StorageBackend {
	case "local":
		if err := ValidateRelPath(u.basePath, rec.StoragePath); err != nil {
			return ResolvedFile{}, err
		}
		fullPath := filepath.Join(u.basePath, rec.StoragePath)
		return ResolvedFile{
			Type:        "local",
			Path:        fullPath,
			ContentType: rec.ContentType,
			FileName:    rec.FileName,
			SizeBytes:   rec.SizeBytes,
		}, nil

	case "s3":
		s3be, ok := u.s3.(*S3Backend)
		if !ok {
			slog.Warn("shadowfs: S3 backend does not implement *S3Backend, presigning not available", "file_id", fileID, "backend_type", fmt.Sprintf("%T", u.s3))
			return ResolvedFile{}, fmt.Errorf("shadowfs: S3 backend does not support presigning")
		}
		presigned, err := s3be.Presigner().PresignGetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String(u.bucketFor(rec.FileType)),
			Key:    aws.String(rec.StoragePath),
		}, s3.WithPresignExpires(15*time.Minute))
		if err != nil {
			return ResolvedFile{}, fmt.Errorf("shadowfs: presign: %w", err)
		}
		return ResolvedFile{
			Type:        "s3",
			URL:         presigned.URL,
			ExpiresAt:   time.Now().Add(15 * time.Minute),
			ContentType: rec.ContentType,
			FileName:    rec.FileName,
			SizeBytes:   rec.SizeBytes,
		}, nil

	default:
		return ResolvedFile{}, fmt.Errorf("shadowfs: unknown backend: %q", rec.StorageBackend)
	}
}

// Archive marks a file as archived, optionally moving it physically (local) or metadata-only (S3).
func (u *UnifiedShadowFS) Archive(ctx context.Context, userID, fileID, replacedByID string) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	if u.keepVersions == 0 {
		return u.Delete(ctx, userID, fileID)
	}

	var storagePath, fileType, backend string
	var hasSidecar bool
	err := u.pool.QueryRow(ctx,
		`SELECT storage_path, file_type, storage_backend, has_sidecar FROM user_files WHERE id = $1 AND user_id = $2`,
		fileID, userID).Scan(&storagePath, &fileType, &backend, &hasSidecar)
	if err != nil {
		return fmt.Errorf("shadowfs: file not found: %w", err)
	}

	be, err := u.backendFor(backend)
	if err != nil {
		return fmt.Errorf("shadowfs: archive backend: %w", err)
	}

	switch backend {
	case "local":
		if err := ValidateRelPath(u.basePath, storagePath); err != nil {
			return err
		}
		fullPath := filepath.Join(u.basePath, storagePath)
		dir := filepath.Dir(storagePath)
		base := filepath.Base(storagePath)
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)

		archiveRel := filepath.Join(dir, "_archive", stem+"_v1"+ext)
		archiveRel = ResolveCollision(u.basePath, archiveRel)
		archiveFull := filepath.Join(u.basePath, archiveRel)

		if err := ValidateRelPath(u.basePath, archiveRel); err != nil {
			return err
		}

		if err := os.MkdirAll(filepath.Dir(archiveFull), 0o755); err != nil {
			return fmt.Errorf("shadowfs: mkdir archive: %w", err)
		}

		// Set is_renaming=true BEFORE os.Rename so reconciler can recover crashed archives.
		_, err = u.pool.Exec(ctx,
			`UPDATE user_files SET is_renaming = true, updated_at = NOW() WHERE id = $1 AND user_id = $2`,
			fileID, userID)
		if err != nil {
			return fmt.Errorf("shadowfs: set is_renaming: %w", err)
		}

		if err := os.Rename(fullPath, archiveFull); err != nil {
			_, _ = u.pool.Exec(ctx,
				`UPDATE user_files SET is_renaming = false, updated_at = NOW() WHERE id = $1 AND user_id = $2`,
				fileID, userID)
			return fmt.Errorf("shadowfs: rename to archive: %w", err)
		}

		// Delete companion sidecar (best-effort): archived activities are re-processed on
		// restore, so the companion will be regenerated. Avoids stale .meta at the old path.
		if hasSidecar {
			_ = deleteInlineCompanions(ctx, be, storagePath, fileType, u.bucketOpts(fileType))
		}

		// Clean empty source directories.
		cleanEmptyDirs(filepath.Dir(fullPath), u.basePath)

		_, err = u.pool.Exec(ctx,
			`UPDATE user_files SET storage_path = $1, status = 'archived', replaced_by = $2,
			 is_renaming = false, has_sidecar = false, updated_at = NOW()
			 WHERE id = $3 AND user_id = $4`,
			archiveRel, replacedByID, fileID, userID)
		if err != nil {
			return fmt.Errorf("shadowfs: update archive record: %w", err)
		}

	case "s3":
		// S3: metadata-only archive (no CopyObject). Delete companion sidecar first.
		if hasSidecar {
			_ = deleteInlineCompanions(ctx, be, storagePath, fileType, u.bucketOpts(fileType))
		}

		result, err := u.pool.Exec(ctx,
			`UPDATE user_files SET status = 'archived', replaced_by = $1,
			 has_sidecar = false, updated_at = NOW()
			 WHERE id = $2 AND user_id = $3 AND status = 'active'`,
			replacedByID, fileID, userID)
		if err != nil {
			return fmt.Errorf("shadowfs: archive: %w", err)
		}
		if result.RowsAffected() == 0 {
			return fmt.Errorf("shadowfs: file not found or already archived")
		}

	default:
		return fmt.Errorf("shadowfs: unknown backend: %q", backend)
	}

	return nil
}

// ---------------------------------------------------------------------------
// List / DiskUsage — delegate to db_helpers
// ---------------------------------------------------------------------------

// List returns all file records for a user, optionally filtered by file type.
func (u *UnifiedShadowFS) List(ctx context.Context, userID string, fileType *string) ([]FileRecord, error) {
	return listRecords(ctx, u.pool, userID, fileType)
}

// DiskUsage returns the total bytes used by a user's active files (excluding derivatives).
func (u *UnifiedShadowFS) DiskUsage(ctx context.Context, userID string) (int64, error) {
	return diskUsage(ctx, u.pool, userID)
}

// ---------------------------------------------------------------------------
// StreamToZip — per-file dispatch, skip derivatives
// ---------------------------------------------------------------------------

const maxExportBytesUnified int64 = 4 * 1024 * 1024 * 1024 // 4 GiB

var errExportSizeLimitExceeded = errors.New("shadowfs: export size limit exceeded")

func (u *UnifiedShadowFS) StreamToZip(ctx context.Context, userID string, zw *zip.Writer) ([]string, error) {
	return u.StreamExportFiles(ctx, userID, &limitedExportFileSink{
		sink:  NewZipExportFileSink(zw),
		limit: maxExportBytesUnified,
	})
}

// StreamExportFiles streams every exportable user file into sink.
// Derivatives (thumb/preview) and legacy _cache/ paths are skipped.
//
// Returns `failedPaths` listing every ZIP entry whose content could not be
// fully written (read-from-storage failures, copy-truncation, missing files).
// Callers should surface this list in the export manifest so the user knows
// which files in the ZIP are empty/truncated.
func (u *UnifiedShadowFS) StreamExportFiles(ctx context.Context, userID string, sink ExportFileSink) ([]string, error) {
	records, err := listRecords(ctx, u.pool, userID, nil)
	if err != nil {
		return nil, fmt.Errorf("shadowfs: list records for zip: %w", err)
	}

	var failedPaths []string
	for _, rec := range records {
		// Skip derivatives.
		if rec.FileType == "thumb" || rec.FileType == "preview" {
			continue
		}
		// Legacy _cache/ filter.
		if strings.Contains(rec.StoragePath, "/_cache/") {
			continue
		}

		zipPath, pathErr := ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status)
		if pathErr != nil {
			slog.Warn("shadowfs: skip invalid export attachment", "file_id", rec.ID)
			failedPaths = append(failedPaths, "files/"+path.Base(rec.ID))
			continue
		}

		be, beErr := u.backendFor(rec.StorageBackend)
		if beErr != nil {
			slog.Warn("shadowfs: skip file in zip (backend unavailable)", "file_id", rec.ID, "reason", importdiag.LogReason(beErr))
			failedPaths = append(failedPaths, zipPath)
			continue
		}

		rc, readErr := be.Read(ctx, rec.StoragePath, u.bucketOpts(rec.FileType))
		if readErr != nil {
			slog.Warn("shadowfs: skip file in zip", "file_id", rec.ID, "reason", importdiag.LogReason(readErr))
			failedPaths = append(failedPaths, zipPath)
			continue
		}

		copyErr := sink.AddExportFile(ctx, ExportFile{
			ZIPPath:    zipPath,
			FileName:   rec.FileName,
			FileType:   rec.FileType,
			SizeBytes:  rec.SizeBytes,
			Modified:   rec.CreatedAt,
			HasSidecar: rec.HasSidecar,
		}, rc)
		rc.Close()
		if copyErr != nil {
			if errors.Is(copyErr, errExportSizeLimitExceeded) {
				return failedPaths, copyErr
			}
			// A single corrupt/short file must NOT abort the entire export —
			// otherwise one bad blob hides all subsequent files.
			slog.Warn("shadowfs: zip copy failed, continuing with next file", "file_id", rec.ID, "reason", importdiag.LogReason(copyErr))
			failedPaths = append(failedPaths, zipPath)
			continue
		}

		// Include .meta companion in export (backup/restore without DB).
		if (rec.FileType == "activity" || rec.FileType == "media") && rec.HasSidecar {
			companionPath := rec.StoragePath + ".meta"
			crc, cErr := be.Read(ctx, companionPath, u.bucketOpts(rec.FileType))
			if cErr != nil {
				slog.Warn("shadowfs: read .meta companion failed", "file_id", rec.ID, "reason", importdiag.LogReason(cErr))
				failedPaths = append(failedPaths, zipPath+".meta")
			} else {
				cwErr := sink.AddExportFile(ctx, ExportFile{
					ZIPPath:   zipPath + ".meta",
					FileName:  path.Base(zipPath) + ".meta",
					FileType:  rec.FileType,
					SizeBytes: 0,
					Modified:  rec.UpdatedAt,
				}, crc)
				if cwErr != nil {
					slog.Warn("shadowfs: write .meta companion failed", "file_id", rec.ID, "reason", importdiag.LogReason(cwErr))
					failedPaths = append(failedPaths, zipPath+".meta")
				}
				crc.Close()
			}
		}
	}
	return failedPaths, nil
}

type limitedExportFileSink struct {
	sink  ExportFileSink
	limit int64
	total int64
}

func (s *limitedExportFileSink) AddExportFile(ctx context.Context, file ExportFile, data io.Reader) error {
	if s.limit > 0 {
		s.total += file.SizeBytes
		if s.total > s.limit {
			return fmt.Errorf("%w: export exceeds %d byte limit", errExportSizeLimitExceeded, s.limit)
		}
	}
	return s.sink.AddExportFile(ctx, file, data)
}

// ---------------------------------------------------------------------------
// DeleteAllForUser — advisory lock, per-file delete, safety-net
// ---------------------------------------------------------------------------

// DeleteAllForUser purges all files (physical + registry) for a user.
// Uses an advisory lock to prevent concurrent purges.
func (u *UnifiedShadowFS) DeleteAllForUser(ctx context.Context, userID string) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	conn, err := u.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("shadowfs: acquire conn: %w", err)
	}
	defer conn.Release()

	lockKey := advisoryLockKey("shadowfs:" + userID)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		return fmt.Errorf("shadowfs: advisory lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey)
	}()

	// Mark all as purging.
	_, err = conn.Exec(ctx, `UPDATE user_files SET status = 'purging' WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("shadowfs: mark purging: %w", err)
	}

	// Per-file delete with correct backend + bucket.
	rows, err := conn.Query(ctx,
		`SELECT id, storage_backend, storage_path, file_type, has_sidecar FROM user_files WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("shadowfs: query files: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id, backend, path, fileType string
		var hasSidecar bool
		if err := rows.Scan(&id, &backend, &path, &fileType, &hasSidecar); err != nil {
			slog.Error("shadowfs: scan file for deletion", "err", err)
			continue
		}
		be, beErr := u.backendFor(backend)
		if beErr != nil {
			slog.Warn("shadowfs: skip cleanup (backend unavailable)", "backend", backend)
			continue
		}
		if delErr := be.Delete(ctx, path, u.bucketOpts(fileType)); delErr != nil {
			slog.Warn("shadowfs: delete failed during purge", "path", path, "err", delErr)
		}
		if hasSidecar {
			_ = deleteInlineCompanions(ctx, be, path, fileType, u.bucketOpts(fileType))
		}
	}
	if err := rows.Err(); err != nil {
		slog.Error("shadowfs: iterate files for deletion", "err", err)
	}

	// Safety-Net Local: RemoveAll user directory.
	if u.local != nil {
		userDir := u.getUserDirOrFallback(ctx, userID)
		if localBE, ok := u.local.(*LocalBackend); ok {
			userFullPath := filepath.Join(localBE.BasePath(), userDir)
			if err := os.RemoveAll(userFullPath); err != nil {
				slog.Warn("shadowfs: removeAll user dir", "path", userFullPath, "err", err)
			}
		}
	}

	// Safety-Net S3: legacy prefixes on all configured buckets.
	if u.s3 != nil {
		if s3be, ok := u.s3.(*S3Backend); ok {
			legacyPrefixes := []string{
				userID + "/",
				"_cache/" + userID + "/",
				"_temp/" + userID + "/",
				"activity-photos/" + userID + "/",
				"gear/" + userID + "/",
				"route-photos/" + userID + "/",
				"marker-images/" + userID + "/",
				"tag-covers/" + userID + "/",
				"edits/" + userID + "/",
			}
			for _, bkt := range u.allBuckets() {
				for _, prefix := range legacyPrefixes {
					if delErr := s3be.DeletePrefix(ctx, prefix, &BackendOpts{Bucket: bkt}); delErr != nil {
						slog.Error("shadowfs: deletePrefix failed", "bucket", bkt, "prefix", prefix, "err", delErr)
					}
				}
			}
		}
	}

	// Delete all registry entries.
	_, err = conn.Exec(ctx, `DELETE FROM user_files WHERE user_id = $1`, userID)
	if err != nil {
		return fmt.Errorf("shadowfs: delete records: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Companion file methods (PutCompanion / GetCompanion / DeleteCompanions)
// ---------------------------------------------------------------------------

// validateCompanionSuffix checks that a companion suffix is safe:
// must start with ".", must not contain "/" or "..".
func validateCompanionSuffix(suffix string) error {
	if !strings.HasPrefix(suffix, ".") || strings.Contains(suffix, "/") || strings.Contains(suffix, "..") {
		return fmt.Errorf("shadowfs: invalid companion suffix: %q", suffix)
	}
	return nil
}

// PutCompanion writes a companion sidecar (e.g. ".meta") next to
// the main file identified by fileID, using the same backend and bucket.
// Sets has_sidecar=true on the parent record after a successful write.
func (u *UnifiedShadowFS) PutCompanion(ctx context.Context, userID, fileID, suffix string, data []byte) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	if err := validateCompanionSuffix(suffix); err != nil {
		return err
	}
	var backend, storagePath, fileType string
	err := u.pool.QueryRow(ctx,
		`SELECT storage_backend, storage_path, file_type FROM user_files WHERE id = $1 AND user_id = $2`,
		fileID, userID).Scan(&backend, &storagePath, &fileType)
	if err != nil {
		return fmt.Errorf("shadowfs: companion lookup: %w", err)
	}
	companionPath := storagePath + suffix
	be, err := u.backendFor(backend)
	if err != nil {
		return fmt.Errorf("shadowfs: companion backend: %w", err)
	}
	opts := u.bucketOpts(fileType)
	// exclusive=false: companions are intentionally overwritten on update (not O_EXCL)
	_, _, err = be.Write(ctx, companionPath, bytes.NewReader(data), "application/json", false, opts)
	if err != nil {
		return fmt.Errorf("shadowfs: write companion %s: %w", suffix, err)
	}
	if _, flagErr := u.pool.Exec(ctx,
		`UPDATE user_files SET has_sidecar = true, updated_at = NOW() WHERE id = $1 AND user_id = $2`,
		fileID, userID); flagErr != nil {
		slog.Warn("shadowfs: companion written but has_sidecar flag update failed", "file_id", fileID, "reason", importdiag.LogReason(flagErr))
	}
	return nil
}

// GetCompanion reads a companion sidecar identified by suffix next to fileID.
func (u *UnifiedShadowFS) GetCompanion(ctx context.Context, userID, fileID, suffix string) ([]byte, error) {
	if err := validateCompanionSuffix(suffix); err != nil {
		return nil, err
	}
	var backend, storagePath, fileType string
	err := u.pool.QueryRow(ctx,
		`SELECT storage_backend, storage_path, file_type FROM user_files WHERE id = $1 AND user_id = $2`,
		fileID, userID).Scan(&backend, &storagePath, &fileType)
	if err != nil {
		return nil, fmt.Errorf("shadowfs: companion lookup: %w", err)
	}
	be, err := u.backendFor(backend)
	if err != nil {
		return nil, err
	}
	rc, err := be.Read(ctx, storagePath+suffix, u.bucketOpts(fileType))
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 1<<20)) // 1 MB cap
}

// DeleteCompanions removes all companion sidecars for fileID.
// No-ops silently when the file has no sidecars (has_sidecar=false) or is not found.
func (u *UnifiedShadowFS) DeleteCompanions(ctx context.Context, userID, fileID string) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	var backend, storagePath, fileType string
	var hasSidecar bool
	err := u.pool.QueryRow(ctx,
		`SELECT storage_backend, storage_path, file_type, has_sidecar FROM user_files WHERE id = $1 AND user_id = $2`,
		fileID, userID).Scan(&backend, &storagePath, &fileType, &hasSidecar)
	if err != nil || !hasSidecar {
		return nil
	}
	be, err := u.backendFor(backend)
	if err != nil {
		return nil
	}
	_ = deleteInlineCompanions(ctx, be, storagePath, fileType, u.bucketOpts(fileType))
	_, _ = u.pool.Exec(ctx,
		`UPDATE user_files SET has_sidecar = false, updated_at = NOW() WHERE id = $1 AND user_id = $2`,
		fileID, userID)
	return nil
}

// ---------------------------------------------------------------------------
// Path-based companion methods (PutCompanionAt / GetCompanionAt / DeleteCompanionAt)
// ---------------------------------------------------------------------------
// These bypass the user_files table and are used for sidecars that have no
// corresponding source file (fusion activities, manual-entry activities).
// The current write target ("local" or "s3") is always used.
// For fusion activities the file type is treated as "activity" for bucket
// routing, which keeps them in the same bucket as their source activities.

const fusionCompanionFileType = "activity"

// PutCompanionAt writes raw bytes to a caller-supplied path without touching
// user_files. path is a relative ShadowFS key (e.g. "{user_id}/activity-{id}.meta").
func (u *UnifiedShadowFS) PutCompanionAt(ctx context.Context, path string, data []byte) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	be, _, err := u.targetBackend()
	if err != nil {
		return fmt.Errorf("shadowfs: PutCompanionAt backend: %w", err)
	}
	opts := u.bucketOpts(fusionCompanionFileType)
	_, _, err = be.Write(ctx, path, bytes.NewReader(data), "application/json", false, opts)
	if err != nil {
		return fmt.Errorf("shadowfs: PutCompanionAt %q: %w", path, err)
	}
	return nil
}

// GetCompanionAt reads raw bytes from a caller-supplied path.
// Returns (nil, ErrNotFound) if the object does not exist.
func (u *UnifiedShadowFS) GetCompanionAt(ctx context.Context, path string) ([]byte, error) {
	be, _, err := u.targetBackend()
	if err != nil {
		return nil, fmt.Errorf("shadowfs: GetCompanionAt backend: %w", err)
	}
	opts := u.bucketOpts(fusionCompanionFileType)
	rc, err := be.Read(ctx, path, opts)
	if err != nil {
		// Both local and S3 backends surface os.ErrNotExist / NoSuchKey as wrapped errors.
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("shadowfs: GetCompanionAt %q: %w", path, ErrNotFound)
		}
		return nil, fmt.Errorf("shadowfs: GetCompanionAt %q: %w", path, err)
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 1<<20)) // 1 MB cap
}

// DeleteCompanionAt removes an arbitrary-path sidecar. Errors are silently
// swallowed — this is idempotent cleanup.
func (u *UnifiedShadowFS) DeleteCompanionAt(ctx context.Context, path string) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	be, _, err := u.targetBackend()
	if err != nil {
		return nil // No backend → nothing to delete.
	}
	opts := u.bucketOpts(fusionCompanionFileType)
	_ = be.Delete(ctx, path, opts)
	return nil
}

// Compile-time interface check.
var _ ShadowFS = (*UnifiedShadowFS)(nil)
