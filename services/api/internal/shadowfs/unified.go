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
	"slices"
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

// ErrOriginalOwnerGone means the activity disappeared while writing its file.
var ErrOriginalOwnerGone = errors.New("original file owner no longer exists")

var ErrQuotaExceeded = importdiag.ErrQuotaExceeded
var ErrStorageMaintenance = importdiag.ErrStorageMaintenance

// UnifiedShadowFS implements ShadowFS with per-file backend dispatch.
// Replaces LocalShadowFS + S3ShadowFS.
type UnifiedShadowFS struct {
	// Library cleanup uses the same reserved names and override as startup.
	LibraryDirs          LibraryDirs
	AllowStorageMismatch bool
	pool                 *pgxpool.Pool
	local                StorageBackend // nil when no local path configured
	s3                   StorageBackend // nil when no S3 credentials configured
	target               atomic.Value   // stores string: "local" or "s3"
	basePath             string         // LIBRARY_BASE_PATH (for getUserDir, schema rendering)
	renderer             *SchemaRenderer
	settings             *settings.SettingsStore
	maxUserBytes         int64
	s3BucketDefault      string
	s3BucketActivity     string
	s3BucketMedia        string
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
	if _, ok := u.s3.(*S3Backend); !ok {
		return nil
	}

	const cacheTTL = 30
	if u.s3PingOK.Load() && time.Now().Unix()-u.s3PingAt.Load() < cacheTTL {
		return nil
	}

	return u.checkBuckets(ctx)
}

func (u *UnifiedShadowFS) configuredBuckets() []string {
	buckets := []string{u.s3BucketDefault}
	for _, name := range []string{u.s3BucketActivity, u.s3BucketMedia} {
		if name != "" && !slices.Contains(buckets, name) {
			buckets = append(buckets, name)
		}
	}
	return buckets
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

type bucketGroup string

const (
	activityGroup bucketGroup = "activities and health"
	mediaGroup    bucketGroup = "media and documents"
	otherGroup    bucketGroup = "other files"
)

// Keep the group even if its dedicated bucket is unset. Otherwise files
// from another group in the default bucket can mask a configuration change.
func (u *UnifiedShadowFS) bucketAndGroup(fileType string) (string, bucketGroup) {
	switch fileType {
	case "activity", "health":
		if u.s3BucketActivity != "" {
			return u.s3BucketActivity, activityGroup
		}
		return u.s3BucketDefault, activityGroup
	case "media", "document", "thumb", "preview":
		if u.s3BucketMedia != "" {
			return u.s3BucketMedia, mediaGroup
		}
		return u.s3BucketDefault, mediaGroup
	default:
		return u.s3BucketDefault, otherGroup
	}
}

func (u *UnifiedShadowFS) bucketFor(fileType string) string {
	bucket, _ := u.bucketAndGroup(fileType)
	return bucket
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

func (u *UnifiedShadowFS) checkQuota(ctx context.Context, entry FileEntry, maxUserBytes int64) error {
	if maxUserBytes <= 0 {
		return nil
	}
	used, err := diskUsageBeforeUpload(ctx, u.pool, entry)
	if err != nil {
		return fmt.Errorf("shadowfs: quota check: %w", err)
	}
	if used+entry.SizeBytes > maxUserBytes {
		return fmt.Errorf("%w: used %d + %d > %d", ErrQuotaExceeded, used, entry.SizeBytes, maxUserBytes)
	}
	return nil
}

// CheckQuota returns ErrQuotaExceeded if Put would refuse a new file of this size.
// A store without a quota has room for every file.
func CheckQuota(ctx context.Context, fs ShadowFS, entry FileEntry) error {
	u, ok := fs.(*UnifiedShadowFS)
	if !ok {
		return nil
	}
	return u.checkQuota(ctx, entry, u.effectiveMaxUserBytes(ctx))
}

func diskUsageBeforeUpload(ctx context.Context, q database.Querier, entry FileEntry) (int64, error) {
	if entry.FileType != "edit" {
		return diskUsageWithQuotaCredit(ctx, q, entry.UserID, entry.QuotaCreditFileIDs...)
	}
	old, err := previousEdits(ctx, q, entry, false)
	if err != nil {
		return 0, err
	}
	credits := make([]string, len(old))
	for i, loc := range old {
		credits[i] = loc.ID
	}
	return diskUsageWithQuotaCredit(ctx, q, entry.UserID, credits...)
}

func diskUsageWithQuotaCredit(ctx context.Context, q database.Querier, userID string, creditFileIDs ...string) (int64, error) {
	used, err := diskUsage(ctx, q, userID)
	if err != nil {
		return 0, err
	}
	creditFileIDs = slices.DeleteFunc(slices.Clone(creditFileIDs), func(id string) bool { return id == "" })
	if len(creditFileIDs) == 0 {
		return used, nil
	}
	var credit int64
	err = q.QueryRow(ctx,
		`SELECT COALESCE(SUM(size_bytes), 0)
		 FROM user_files
		 WHERE id = ANY($1::uuid[]) AND user_id = $2 AND status = 'active'
		   AND file_type NOT IN ('thumb', 'preview')`,
		creditFileIDs, userID,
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

// DistinctBuckets returns the S3 buckets bucketFn names for the library files.
func DistinctBuckets(bucketFn func(string) string) []string {
	if bucketFn == nil {
		return nil
	}
	var buckets []string
	for _, ft := range UserFacingFileTypes {
		if b := bucketFn(ft); b != "" && !slices.Contains(buckets, b) {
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
			if err := u.requireStored(ctx, rec); err != nil {
				return FileRecord{}, fmt.Errorf("shadowfs: registered file: %w", err)
			}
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

	if entry.FileType == "edit" {
		entry.DistinctUpload = true
	}

	// 3. Quota pre-check (excludes thumb/preview — they don't count toward quota).
	maxUserBytes := int64(0) // unlimited
	if entry.FileType != "thumb" && entry.FileType != "preview" {
		maxUserBytes = u.effectiveMaxUserBytes(ctx)
	}
	if err := u.checkQuota(ctx, entry, maxUserBytes); err != nil {
		return FileRecord{}, err
	}

	ext := sanitizeExt(filepath.Ext(entry.FileName))

	// 4. Get target backend.
	be, targetName, err := u.targetBackend()
	if err != nil {
		return FileRecord{}, err
	}
	if entry.FileType == "edit" && (entry.LinkActivityEdits || targetName == "local") && (entry.ParentID == nil || *entry.ParentID == "") {
		return FileRecord{}, errors.New("shadowfs: edit sidecar requires ParentID")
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
			// Leave the fixed name free for older writers and never reuse a
			// location that a reader could still have open.
			storagePath = filepath.Join(userDir, dir, *entry.ParentID+"_"+uuid.NewString()+".json")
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

		newFileBE, ok := be.(newFileBackend)
		if !ok {
			return FileRecord{}, fmt.Errorf("shadowfs: backend %q cannot name new files", targetName)
		}
		wanted := storagePath
		storagePath, written, fileHash, err = newFileBE.WriteNew(ctx, wanted, stream, expectedHash, func() (string, error) {
			return freeName(ctx, u.pool, u.basePath, wanted, "")
		})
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
	discard := func() {
		discardUnregistered(ctx, u.pool, be, targetName, entry.UserID, storagePath, targetName == "s3" && !entry.hasOwnObject(), opts)
	}
	if err != nil {
		discard()
		return FileRecord{}, fmt.Errorf("shadowfs: insert user_files: %w", err)
	}
	if entry.OncePerContent && (rec.StorageBackend != targetName || rec.StoragePath != storagePath) {
		// Another import stored the same content in the meantime.
		discard()
	}
	return rec, nil
}

// requireStored returns an error unless the file of a record is in its storage.
// A caller that takes a file for stored may delete the last copy.
func (u *UnifiedShadowFS) requireStored(ctx context.Context, rec FileRecord) error {
	be, err := u.backendFor(rec.StorageBackend)
	if err != nil {
		return err
	}
	if _, err := be.Size(ctx, rec.StoragePath, u.bucketOpts(rec.FileType)); err != nil {
		return fmt.Errorf("%s storage: %w", rec.StorageBackend, err)
	}
	return nil
}

// CheckFile implements ShadowFS.
func (u *UnifiedShadowFS) CheckFile(ctx context.Context, userID, fileID string, size int64) (FileState, error) {
	if fileID == "" {
		return FileMissing, nil
	}
	for missingAt := ""; ; {
		be, path, opts, err := u.availableFile(ctx, userID, fileID)
		if errors.Is(err, pgx.ErrNoRows) {
			return FileMissing, nil
		}
		if err != nil {
			return FileMissing, err
		}
		stored, err := be.Size(ctx, path, opts)
		if errors.Is(err, ErrNotFound) {
			if path == missingAt {
				return FileMissing, nil
			}
			// It may have been moved since its path was read.
			missingAt = path
			continue
		}
		if err != nil {
			return FileMissing, fmt.Errorf("shadowfs: check file: %w", err)
		}
		switch {
		case stored == 0:
			return FileMissing, nil
		case size != 0 && stored != size:
			return FileChanged, nil
		}
		return FileIntact, nil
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
	if entry.FileType == "edit" {
		return u.registerEdit(ctx, entry, file, maxUserBytes)
	}
	if !entry.OncePerContent && maxUserBytes <= 0 {
		return insertFile(ctx, u.pool, entry, file)
	}
	var rec FileRecord
	err := pgx.BeginFunc(ctx, u.pool, func(tx pgx.Tx) error {
		if err := lockFileRegistration(ctx, tx, entry); err != nil {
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
		return checkRegisteredQuota(ctx, tx, entry.UserID, entry.QuotaCreditFileIDs, maxUserBytes)
	})
	if err != nil {
		return FileRecord{}, err
	}
	return rec, nil
}

func checkRegisteredQuota(ctx context.Context, tx pgx.Tx, userID string, creditIDs []string, maxUserBytes int64) error {
	if maxUserBytes <= 0 {
		return nil
	}
	used, err := diskUsageWithQuotaCredit(ctx, tx, userID, creditIDs...)
	if err != nil {
		return fmt.Errorf("quota check: %w", err)
	}
	if used > maxUserBytes {
		return fmt.Errorf("%w: used %d > %d", ErrQuotaExceeded, used, maxUserBytes)
	}
	return nil
}

func lockFileRegistration(ctx context.Context, tx pgx.Tx, entry FileEntry) error {
	// The bytes are already written. A concurrent delete must not leave
	// a registration for an activity that no longer exists.
	if entry.OncePerContent && entry.FileType == "activity" && entry.ParentID != nil {
		var exists bool
		err := tx.QueryRow(ctx, `SELECT true FROM activities WHERE user_id = $1 AND id = $2 FOR KEY SHARE`,
			entry.UserID, entry.ParentID).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrOriginalOwnerGone
		}
		if err != nil {
			return err
		}
	}
	return lockRegistration(ctx, tx, entry.UserID)
}

func insertFile(ctx context.Context, q database.Querier, entry FileEntry, file FileRecord) (FileRecord, error) {
	// Local: plain insert, the file has a name of its own.
	onConflict := ""
	if file.StorageBackend == "s3" && entry.FileType != "edit" {
		// S3: files without an object of their own have the same key when their
		// content is stored again for the same parent.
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
	if entry.hasOwnObject() {
		prefix += uuid.NewString() + "/"
	}
	return prefix + fileHash + ext
}

// Keep legacy paths inside the configured library and use the same claim
// check for main files and companions.
func (u *UnifiedShadowFS) availableFile(ctx context.Context, userID, fileID string) (StorageBackend, string, *BackendOpts, error) {
	var backend, storagePath, fileType string
	err := u.pool.QueryRow(ctx,
		`SELECT storage_backend, storage_path, file_type FROM user_files WHERE id = $1 AND user_id = $2 AND `+AvailableFileSQL,
		fileID, userID).Scan(&backend, &storagePath, &fileType)
	if err != nil {
		return nil, "", nil, fmt.Errorf("shadowfs: file not found: %w", err)
	}
	path, ok := libraryPath(u.basePath, storagePath, backend)
	if !ok {
		return nil, "", nil, errors.New("shadowfs: invalid registered path")
	}
	be, err := u.backendFor(backend)
	return be, path, u.bucketOpts(fileType), err
}

// Get returns an io.ReadCloser for the file identified by fileID.
// Dispatches to the correct backend based on the file's storage_backend.
func (u *UnifiedShadowFS) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	be, path, opts, err := u.availableFile(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	return be.Read(ctx, path, opts)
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
		FROM user_files WHERE id = $1 AND user_id = $2 AND `+AvailableFileSQL, fileID, userID,
	).Scan(&rec.ID, &rec.UserID, &rec.FileType, &rec.StorageBackend, &rec.StoragePath,
		&rec.ContentType, &rec.FileName, &rec.SizeBytes, &rec.FileHash, &rec.ParentType,
		&rec.ParentID, &rec.HasSidecar, &rec.IsRenaming, &rec.Status, &rec.ReplacedBy,
		&rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		return ResolvedFile{}, fmt.Errorf("shadowfs: file not found: %w", err)
	}

	path, ok := libraryPath(u.basePath, rec.StoragePath, rec.StorageBackend)
	if !ok {
		return ResolvedFile{}, errors.New("shadowfs: invalid registered path")
	}
	rec.StoragePath = path
	switch rec.StorageBackend {
	case "local":
		if err := ValidateRelPath(u.basePath, rec.StoragePath); err != nil {
			return ResolvedFile{}, err
		}
		fullPath := filepath.Join(u.basePath, rec.StoragePath)
		return ResolvedFile{
			Type:        "local",
			FileID:      rec.ID,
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
			FileID:      rec.ID,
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

var errArchiveFileStillLinked = errors.New("shadowfs: original file is still linked by an activity")

// Archive marks a file as archived, optionally moving it physically (local) or metadata-only (S3).
// Activity originals still linked by an activity are left active and unchanged.
func (u *UnifiedShadowFS) Archive(ctx context.Context, userID, fileID, replacedByID string) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	var storagePath, fileType, backend string
	var hasSidecar, ownerGone, alreadyArchived bool
	err := u.pool.QueryRow(ctx,
		`SELECT storage_path, file_type, storage_backend, has_sidecar,
			COALESCE(f.file_type = 'activity' AND f.parent_type = 'activity'
				AND f.parent_id IS NOT NULL AND `+database.ActivityOriginalUnownedSQL("f")+`, false),
			f.file_type = 'activity' AND status = 'archived'
		 FROM user_files f WHERE id = $1 AND user_id = $2`,
		fileID, userID).Scan(&storagePath, &fileType, &backend, &hasSidecar, &ownerGone, &alreadyArchived)
	if err != nil {
		return fmt.Errorf("shadowfs: file not found: %w", err)
	}
	if alreadyArchived {
		return nil
	}
	// A deletion during storage may have missed a just registered file.
	// The reference check under the file lock still protects a concurrent link.
	if ownerGone {
		_, err := u.DeleteUnreferencedWithCleanup(ctx, userID, fileID)
		return err
	}

	be, err := u.backendFor(backend)
	if err != nil {
		return fmt.Errorf("shadowfs: archive backend: %w", err)
	}

	if fileType == "activity" {
		return u.archiveActivityOriginal(ctx, be, userID, fileID, replacedByID, storagePath, backend, hasSidecar)
	}

	switch backend {
	case "local":
		base := filepath.Base(storagePath)
		ext := filepath.Ext(base)
		wanted := filepath.Join(filepath.Dir(storagePath), "_archive", strings.TrimSuffix(base, ext)+"_v1"+ext)
		file := LocalFile{BasePath: u.basePath, ID: fileID, UserID: userID, Path: storagePath}
		archived, err := file.Relocate(ctx, u.pool, wanted,
			`, status = 'archived', replaced_by = $5, has_sidecar = false`, replacedByID)
		if err != nil {
			return fmt.Errorf("shadowfs: archive: %w", err)
		}

		// Delete companion sidecar (best-effort): archived activities are re-processed on
		// restore, so the companion will be regenerated.
		if hasSidecar {
			_ = deleteInlineCompanions(ctx, be, archived, fileType, u.bucketOpts(fileType))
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

func originalInUse(ctx context.Context, q database.Querier, userID, fileID string) (bool, error) {
	free, err := database.UnreferencedFileIDs(ctx, q, userID, []string{fileID})
	return len(free) == 0, err
}

func (u *UnifiedShadowFS) archiveActivityOriginal(ctx context.Context, be StorageBackend, userID, fileID, replacedByID, storagePath, backend string, hasSidecar bool) error {
	switch backend {
	case "local":
		return u.archiveLocalActivityOriginal(ctx, be, userID, fileID, replacedByID, storagePath, hasSidecar)
	case "s3":
		return u.archiveS3ActivityOriginal(ctx, be, userID, fileID, replacedByID, storagePath, hasSidecar)
	default:
		return fmt.Errorf("shadowfs: unknown backend: %q", backend)
	}
}

func (u *UnifiedShadowFS) archiveLocalActivityOriginal(ctx context.Context, be StorageBackend, userID, fileID, replacedByID, storagePath string, hasSidecar bool) error {
	linked, err := originalInUse(ctx, u.pool, userID, fileID)
	if err != nil {
		return fmt.Errorf("shadowfs: archive: %w", err)
	}
	if linked {
		return nil
	}
	base := filepath.Base(storagePath)
	ext := filepath.Ext(base)
	wanted := filepath.Join(filepath.Dir(storagePath), "_archive", strings.TrimSuffix(base, ext)+"_v1"+ext)
	file := LocalFile{BasePath: u.basePath, ID: fileID, UserID: userID, Path: storagePath}
	guard := func(ctx context.Context, tx pgx.Tx) error {
		stillLinked, err := originalInUse(ctx, tx, userID, fileID)
		if err != nil {
			return err
		}
		if stillLinked {
			return errArchiveFileStillLinked
		}
		return nil
	}
	archived, err := file.relocateChecked(ctx, u.pool, wanted,
		`, status = 'archived', replaced_by = NULLIF($5::text, '')::uuid, has_sidecar = false`, guard, replacedByID)
	if errors.Is(err, errArchiveFileStillLinked) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("shadowfs: archive: %w", err)
	}
	if hasSidecar {
		_ = deleteInlineCompanions(ctx, be, archived, "activity", u.bucketOpts("activity"))
	}
	return nil
}

func (u *UnifiedShadowFS) archiveS3ActivityOriginal(ctx context.Context, be StorageBackend, userID, fileID, replacedByID, storagePath string, hasSidecar bool) error {
	var archived bool
	err := pgx.BeginFunc(ctx, u.pool, func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx,
			`SELECT status FROM user_files WHERE id = $1 AND user_id = $2 FOR UPDATE`,
			fileID, userID,
		).Scan(&status); err != nil {
			return err
		}
		stillLinked, err := originalInUse(ctx, tx, userID, fileID)
		if err != nil || stillLinked {
			return err
		}
		if status != "active" {
			return pgx.ErrNoRows
		}
		_, err = tx.Exec(ctx,
			`UPDATE user_files SET status = 'archived', replaced_by = NULLIF($1::text, '')::uuid,
			 has_sidecar = false, updated_at = NOW()
			 WHERE id = $2 AND user_id = $3 AND status = 'active'`,
			replacedByID, fileID, userID,
		)
		archived = err == nil
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("shadowfs: file not found or already archived")
	}
	if err != nil {
		return fmt.Errorf("shadowfs: archive: %w", err)
	}
	if archived && hasSidecar {
		_ = deleteInlineCompanions(ctx, be, storagePath, "activity", u.bucketOpts("activity"))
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
	be, storagePath, opts, err := u.availableFile(ctx, userID, fileID)
	if err != nil {
		return err
	}
	companionPath := storagePath + suffix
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
	be, storagePath, opts, err := u.availableFile(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	rc, err := be.Read(ctx, storagePath+suffix, opts)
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

func (u *UnifiedShadowFS) checkCompanionOwner(ctx context.Context, key string) error {
	owner, _, ok := strings.Cut(key, "/")
	if !ok || !isUUID(owner) || !filepath.IsLocal(key) || filepath.Clean(key) != key {
		return errors.New("invalid companion path")
	}
	var allowed bool
	if err := u.pool.QueryRow(ctx, `SELECT $1::uuid NOT IN (`+claimedAccountsSQL+`)`, owner).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrNotFound
	}
	return nil
}

// PutCompanionAt writes raw bytes to a caller-supplied path without touching
// user_files. path is a relative ShadowFS key (e.g. "{user_id}/activity-{id}.meta").
func (u *UnifiedShadowFS) PutCompanionAt(ctx context.Context, path string, data []byte) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		return err
	}

	if err := u.checkCompanionOwner(ctx, path); err != nil {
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
	if err := u.checkCompanionOwner(ctx, path); err != nil {
		return nil, err
	}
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
