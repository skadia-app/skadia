package offlinemap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Store kinds as reported by Store.Kind and config.OfflineMapStoreKind.
const (
	StoreKindLocal = "local"
	StoreKindS3    = "s3"
)

var (
	// ErrNotFound is returned by Store.Open for a key without an object.
	ErrNotFound = errors.New("offlinemap: object not found")
	// ErrKeyExists is returned by Store.Put when the key already holds an
	// object. Keys are immutable: a published object is never replaced.
	ErrKeyExists = errors.New("offlinemap: key already exists")
)

// Store holds published archives under their keys (see Key). Every method
// that takes a key accepts only the canonical form ParseKey admits.
type Store interface {
	// Kind returns StoreKindLocal or StoreKindS3.
	Kind() string
	// Open opens the object of key for reading; ErrNotFound when it is
	// missing.
	Open(ctx context.Context, key string) (Object, error)
	// Put publishes the finished file at path under key. It fails with
	// ErrKeyExists when key already holds an object. Readers never see a
	// partial object.
	Put(ctx context.Context, key, path string) error
	// Delete removes the object of key; a missing object is no error.
	Delete(ctx context.Context, key string) error
	// List returns the published objects whose key starts with prefix.
	// Names that are not canonical keys are skipped.
	List(ctx context.Context, prefix string) ([]ObjectInfo, error)
	// Probe checks that the store can publish: it writes and removes a
	// probe object.
	Probe(ctx context.Context) error
}

// Object is an opened published archive. ReadAtContext is ReadAt bound to a
// context; ReadAt uses context.Background. Both return io.EOF (possibly with
// n > 0) when the range ends after the object. An object that keeps part of
// the archive in memory while open reports it with a method
// CachedBytes() int64; the archive cache counts those bytes.
type Object interface {
	io.ReaderAt
	io.Closer
	Size() int64
	ReadAtContext(ctx context.Context, p []byte, off int64) (int, error)
}

// ObjectInfo describes one listed object.
type ObjectInfo struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// StoreDir returns the directory of published archives below the offline
// map directory (OFFLINE_MAP_DIR).
func StoreDir(dir string) string { return filepath.Join(dir, "store") }

// ScratchDir returns the directory of archives in progress below the offline
// map directory. It lies on the same file system as StoreDir, so the local
// store publishes with a rename; the bucket store uploads from it too.
func ScratchDir(dir string) string { return filepath.Join(dir, "scratch") }

// StoreConfig selects and configures a store. The API builds it from its
// configuration (config.OfflineMapStoreKind, OFFLINE_MAP_DIR, the S3
// settings and S3_BUCKET_OFFLINE_MAP); the package itself does not depend on
// the configuration package, so the capability probe can import it.
type StoreConfig struct {
	Kind string   // StoreKindLocal or StoreKindS3
	Dir  string   // OFFLINE_MAP_DIR; the local store's directory
	S3   S3Config // the bucket store's endpoint, credentials and bucket
}

// NewStore builds the store cfg.Kind selects: the local store in cfg.Dir or
// the bucket store cfg.S3.
func NewStore(cfg StoreConfig) (Store, error) {
	switch cfg.Kind {
	case StoreKindLocal:
		return NewLocalStore(cfg.Dir)
	case StoreKindS3:
		return NewS3Store(cfg.S3)
	default:
		return nil, fmt.Errorf("offlinemap: unknown store kind %q", cfg.Kind)
	}
}

// fileObject is an Object over a local file.
type fileObject struct {
	f    *os.File
	size int64
}

// OpenFile opens a local archive file as an Object (used for the manually
// placed legacy archive). A missing file yields an error wrapping
// ErrNotFound.
func OpenFile(path string) (Object, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, filepath.Base(path))
		}
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("offlinemap: %s is not a regular file", filepath.Base(path))
	}
	return &fileObject{f: f, size: st.Size()}, nil
}

func (o *fileObject) Size() int64 { return o.size }

func (o *fileObject) Close() error { return o.f.Close() }

func (o *fileObject) ReadAt(p []byte, off int64) (int, error) { return o.f.ReadAt(p, off) }

func (o *fileObject) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return o.f.ReadAt(p, off)
}

// readFull reads exactly len(p) bytes at off; a short read is an error.
func readFull(ctx context.Context, obj Object, p []byte, off int64) error {
	n, err := obj.ReadAtContext(ctx, p, off)
	if n == len(p) {
		return nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		return fmt.Errorf("offlinemap: short read: %d of %d bytes at offset %d", n, len(p), off)
	}
	return err
}
