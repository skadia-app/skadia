package shadowfs

import (
	"context"
	"io"
)

// BackendOpts carries optional per-call parameters.
// LocalBackend ignores Bucket. S3Backend uses it for multi-bucket dispatch.
type BackendOpts struct {
	Bucket string // S3 bucket override (leer = Default-Bucket)
}

// StorageBackend handles physical file I/O for a single storage type.
// UnifiedShadowFS dispatches to the correct backend based on user_files.storage_backend.
type StorageBackend interface {
	// Read opens a file for reading.
	Read(ctx context.Context, path string, opts *BackendOpts) (io.ReadCloser, error)

	// Write stores data, returns bytes written + SHA256 hex hash.
	// When exclusive is true, LocalBackend uses O_EXCL (fail if file exists).
	// S3Backend ignores the exclusive flag (except for sidecars, equal keys mean equal content).
	// S3Backend buffers entire stream in memory (up to 500 MB) — known limitation.
	// NOTE: Content-type detection (first 512 bytes) is the CALLER's responsibility.
	Write(ctx context.Context, path string, data io.Reader, contentType string, exclusive bool, opts *BackendOpts) (written int64, hash string, err error)

	// Delete removes a single file.
	Delete(ctx context.Context, path string, opts *BackendOpts) error

	// Exists checks if a file exists.
	Exists(ctx context.Context, path string, opts *BackendOpts) (bool, error)

	// Size returns the size of a file, or ErrNotFound if the storage answered
	// that it does not have it. A storage that is not there itself, such as a
	// library that is not mounted or a missing bucket, is another error.
	Size(ctx context.Context, path string, opts *BackendOpts) (int64, error)

	// ListFunc iterates all object paths under a prefix, calling fn for each.
	// Streaming — no unbounded []string. Stops on first fn error.
	ListFunc(ctx context.Context, prefix string, opts *BackendOpts, fn func(path string) error) error
}

// StreamingBackend stores data without requiring the caller to buffer the whole
// object in memory. expectedHash is optional; when set it is the expected
// SHA-256 hex digest and the backend must fail before exposing the object if it
// does not match the bytes copied from data.
type StreamingBackend interface {
	WriteStream(ctx context.Context, path string, data io.Reader, contentType string, exclusive bool, expectedHash string, opts *BackendOpts) (written int64, hash string, err error)
}

// newFileBackend is the local storage, where files have readable names that
// two processes can want at the same time.
type newFileBackend interface {
	WriteNew(ctx context.Context, path string, data io.Reader, expectedHash string, nextName func() (string, error)) (storagePath string, written int64, hash string, err error)
}
