package shadowfs

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"time"
)

// ErrNotFound is returned by GetCompanionAt (and similar path-based readers)
// when the requested object does not exist in the underlying storage.
var ErrNotFound = errors.New("shadowfs: object not found")

// FileState is what the storage has of a file.
type FileState int

const (
	// FileMissing stands for a file without a record, without content or that
	// the storage does not have. Nothing is lost by giving it up.
	FileMissing FileState = iota
	// FileChanged stands for a file with content of another size: somebody
	// edited it, or it is damaged.
	FileChanged
	// FileIntact is a file the caller can rely on to give up another copy of it.
	FileIntact
)

// ShadowFS is the unified storage abstraction for all user files.
type ShadowFS interface {
	Put(ctx context.Context, entry FileEntry, data io.Reader) (FileRecord, error)
	Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error)
	// CheckFile compares a stored file with the size it should have, without
	// reading it. A size of 0 stands for an unknown one. A storage that cannot be
	// asked is an error and never means that the file is missing.
	CheckFile(ctx context.Context, userID, fileID string, size int64) (FileState, error)
	Delete(ctx context.Context, userID, fileID string) error
	DeleteAllForUser(ctx context.Context, userID string) error
	List(ctx context.Context, userID string, fileType *string) ([]FileRecord, error)
	StreamExportFiles(ctx context.Context, userID string, sink ExportFileSink) (failedPaths []string, err error)
	// StreamToZip writes all exportable user files into zw. The return value
	// `failedPaths` lists ZIP entry paths whose content could NOT be copied
	// (e.g. corrupt S3 blobs, transient network errors): the entry exists in
	// the ZIP but is empty/truncated. Callers SHOULD surface this list in the
	// export manifest so the user knows the export is incomplete.
	StreamToZip(ctx context.Context, userID string, zw *zip.Writer) (failedPaths []string, err error)
	Resolve(ctx context.Context, userID, fileID string) (ResolvedFile, error)
	DiskUsage(ctx context.Context, userID string) (int64, error)
	Archive(ctx context.Context, userID, fileID, replacedByID string) error
	PutCompanion(ctx context.Context, userID, fileID, suffix string, data []byte) error
	GetCompanion(ctx context.Context, userID, fileID, suffix string) ([]byte, error)
	DeleteCompanions(ctx context.Context, userID, fileID string) error

	// PutCompanionAt writes raw bytes to an arbitrary ShadowFS path without
	// requiring a user_files row. Used for fusion + manual-entry sidecars that
	// do not correspond to a source file.
	// path must be a relative key such as "{user_id}/activity-{activity_id}.meta".
	PutCompanionAt(ctx context.Context, path string, data []byte) error

	// GetCompanionAt reads raw bytes from an arbitrary ShadowFS path.
	// Returns (nil, ErrNotFound) when the object does not exist.
	GetCompanionAt(ctx context.Context, path string) ([]byte, error)

	// DeleteCompanionAt removes an arbitrary-path sidecar.
	// Errors are silently swallowed (idempotent cleanup).
	DeleteCompanionAt(ctx context.Context, path string) error
}

// ExportFile describes one ShadowFS object as it appears in a GDPR export.
type ExportFile struct {
	ZIPPath    string
	FileName   string
	FileType   string
	SizeBytes  int64
	Modified   time.Time
	HasSidecar bool
}

// ExportFileSink receives ShadowFS file streams for GDPR export writers.
type ExportFileSink interface {
	AddExportFile(ctx context.Context, file ExportFile, data io.Reader) error
}

type zipExportFileSink struct {
	zw *zip.Writer
}

// NewZipExportFileSink adapts a zip.Writer to the streaming export sink.
func NewZipExportFileSink(zw *zip.Writer) ExportFileSink {
	return &zipExportFileSink{zw: zw}
}

func (s *zipExportFileSink) AddExportFile(_ context.Context, file ExportFile, data io.Reader) error {
	w, err := s.zw.CreateHeader(&zip.FileHeader{
		Name:     file.ZIPPath,
		Method:   zip.Deflate,
		Modified: file.Modified,
	})
	if err != nil {
		return err
	}
	_, err = io.Copy(w, data)
	return err
}

// FileEntry is the input for Put().
type FileEntry struct {
	UserID      string
	FileType    string // "activity", "media", "document", "health", "route", "edit", "chat"
	ContentType string // MIME type
	FileName    string // Original filename (display)
	SizeBytes   int64
	FileHash    string            // SHA256
	ParentType  *string           // "activity", "gear", "gear_component", "route", "tag", "marker"
	ParentID    *string           // ID of owner
	HasSidecar  bool              // true if .meta sidecar will follow
	Tags        map[string]string // Metadata for schema rendering
	// DistinctUpload gives each write its own object and record, even when
	// their contents and parent are identical. Use for files that are deleted
	// independently of each other. Media and documents always are.
	DistinctUpload bool
	// OncePerContent returns the record of an active file of the same user and
	// type with the same content. Activity originals also have to belong to
	// the same activity.
	OncePerContent bool
	// QuotaCreditFileIDs are active files that the new one replaces. They do
	// not count towards the quota. Empty IDs are ignored.
	QuotaCreditFileIDs []string
	// LinkActivityEdits saves an editor draft and its activity link together.
	// Account restores link their files separately, after importing activities.
	LinkActivityEdits bool
}

// PhotoDerivative describes a JPEG thumbnail or preview attached to a photo.
// The source key is the original hash or, for a missing thumbnail, its file ID.
func PhotoDerivative(userID, photoID, sourceKey, kind string, data []byte) FileEntry {
	hash := sourceKey + "_" + kind
	return FileEntry{
		UserID: userID, FileType: kind, ContentType: "image/jpeg",
		FileName: hash + ".jpg", FileHash: hash, SizeBytes: int64(len(data)),
		ParentType: new("photo"), ParentID: new(photoID),
	}
}

// hasOwnObject reports whether the upload never shares its object and record
// with another upload of the same content. Whoever stores a photo or document
// also deletes it by its ID, so a shared one would take the other's file along.
func (e FileEntry) hasOwnObject() bool {
	return e.DistinctUpload || e.FileType == "media" || e.FileType == "document"
}

// FileRecord is a registry entry returned from Put()/List().
type FileRecord struct {
	// Reused is set only by Put when the caller did not create this record.
	Reused         bool `json:"-"`
	ID             string
	UserID         string
	FileType       string
	StorageBackend string // "local" or "s3"
	StoragePath    string // Relative path (local) or S3 key
	ContentType    string
	FileName       string
	SizeBytes      int64
	FileHash       *string
	ParentType     *string
	ParentID       *string
	HasSidecar     bool
	IsRenaming     bool
	Status         string  // "active", "archived", "purging"
	ReplacedBy     *string // file_id of replacement (when archived)
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ResolvedFile contains access metadata for serving a file.
type ResolvedFile struct {
	Type        string    // "local" or "s3"
	FileID      string    // ID of the stored file
	Path        string    // Filesystem path (local only)
	URL         string    // Pre-signed URL (S3 only)
	ExpiresAt   time.Time // URL expiry (S3 only)
	ContentType string
	FileName    string
	SizeBytes   int64
}

// Ptr returns a pointer to the given string value.
// Exported for use by handlers constructing FileEntry values.
//
//go:fix inline
func Ptr(s string) *string { return new(s) }

// fileTypeDirName maps file types to their directory names in the library.
var fileTypeDirName = map[string]string{
	"activity": "activities",
	"media":    "media",
	"document": "documents",
	"health":   "health",
	"route":    "routes",
	"report":   "reports",
	"edit":     "activities/_edits",
	"chat":     "chat",
	"thumb":    "media/_thumbs",
	"preview":  "media/_previews",
}

// DirForType returns the directory name for a file type.
// Returns "other" for unknown file types so that unrecognised types land in a
// predictable, non-traversable directory rather than inheriting the raw fileType
// string which could contain characters unsafe in path construction.
func DirForType(fileType string) string {
	if d, ok := fileTypeDirName[fileType]; ok {
		return d
	}
	return "other"
}
