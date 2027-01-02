package shadowfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// LocalBackend implements StorageBackend for the local filesystem.
type LocalBackend struct {
	basePath string
}

var _ newFileBackend = (*LocalBackend)(nil)

// NewLocalBackend creates a LocalBackend rooted at basePath.
func NewLocalBackend(basePath string) *LocalBackend {
	return &LocalBackend{basePath: basePath}
}

// BasePath returns the root directory.
func (b *LocalBackend) BasePath() string { return b.basePath }

func (b *LocalBackend) Read(ctx context.Context, path string, opts *BackendOpts) (io.ReadCloser, error) {
	if err := ValidateRelPath(b.basePath, path); err != nil {
		return nil, fmt.Errorf("path traversal blocked: %w", err)
	}
	root, err := os.OpenRoot(b.basePath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(filepath.Clean(path))
}

func (b *LocalBackend) Write(ctx context.Context, path string, data io.Reader, contentType string, exclusive bool, opts *BackendOpts) (int64, string, error) {
	return b.WriteStream(ctx, path, data, contentType, exclusive, "", opts)
}

func (b *LocalBackend) WriteStream(ctx context.Context, path string, data io.Reader, contentType string, exclusive bool, expectedHash string, opts *BackendOpts) (int64, string, error) {
	if exclusive {
		if exists, err := b.Exists(ctx, path, opts); err != nil {
			return 0, "", err
		} else if exists {
			return 0, "", os.ErrExist
		}
	}
	return b.writeAndPlace(ctx, path, data, expectedHash, func(root *os.Root, tmpRel string) error {
		rel := filepath.Clean(path)
		if exclusive {
			return root.Link(tmpRel, rel)
		}
		return root.Rename(tmpRel, rel)
	})
}

// WriteNew stores data under the first name that is still free once the data is
// written. nextName returns a free name in the directory of path. If another
// process takes it first, it is asked again.
func (b *LocalBackend) WriteNew(ctx context.Context, path string, data io.Reader, expectedHash string, nextName func() (string, error)) (storagePath string, written int64, hash string, err error) {
	written, hash, err = b.writeAndPlace(ctx, path, data, expectedHash, func(root *os.Root, tmpRel string) (err error) {
		storagePath, err = b.placeNew(nextName, func(name string) error {
			if err := root.Link(tmpRel, name); !cannotLink(err) {
				return err
			}
			return replaceReserved(root, tmpRel, name)
		})
		return err
	})
	return storagePath, written, hash, err
}

// placeNew calls place with names of nextName until one is not taken by
// another process in the meantime. It returns that name.
func (b *LocalBackend) placeNew(nextName func() (string, error), place func(name string) error) (string, error) {
	for range 100 {
		name, err := nextName()
		if err != nil {
			return "", err
		}
		if err := ValidateRelPath(b.basePath, name); err != nil {
			return "", err
		}
		if err := place(filepath.Clean(name)); !errors.Is(err, os.ErrExist) {
			return name, err
		}
	}
	return "", os.ErrExist
}

// cannotLink tells whether a file cannot get a second name at that place,
// because the file systems differ or do not support it.
func cannotLink(err error) bool {
	for _, unsupported := range []error{syscall.EXDEV, syscall.EPERM, syscall.EMLINK, syscall.ENOSYS, errors.ErrUnsupported} {
		if errors.Is(err, unsupported) {
			return true
		}
	}
	return false
}

// replaceReserved renames a file to a name that it takes with an empty file
// first, so that it never replaces the file of another process.
func replaceReserved(root *os.Root, rel, name string) error {
	reserved, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if err = reserved.Close(); err == nil {
		err = root.Rename(rel, name)
	}
	if err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}

// writeAndPlace writes data to a temporary file next to path. Once it is
// complete, place gives it its name.
func (b *LocalBackend) writeAndPlace(ctx context.Context, path string, data io.Reader, expectedHash string, place func(root *os.Root, tmpRel string) error) (int64, string, error) {
	if err := ValidateRelPath(b.basePath, path); err != nil {
		return 0, "", fmt.Errorf("path traversal blocked: %w", err)
	}
	if err := os.MkdirAll(b.basePath, 0o755); err != nil {
		return 0, "", fmt.Errorf("mkdir base: %w", err)
	}
	root, err := os.OpenRoot(b.basePath)
	if err != nil {
		return 0, "", fmt.Errorf("open root: %w", err)
	}
	defer root.Close()

	rel := filepath.Clean(path)
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return 0, "", fmt.Errorf("mkdir: %w", err)
		}
	}

	tmpRel := filepath.Join(filepath.Dir(rel), "."+filepath.Base(rel)+".tmp-"+uuid.NewString())
	tmp, err := root.OpenFile(tmpRel, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, "", err
	}
	removeTmp := true
	defer func() {
		if removeTmp {
			if rmErr := root.Remove(tmpRel); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				slog.Warn("shadowfs: cleanup temp file failed", "reason", importdiag.LogReason(rmErr))
			}
		}
	}()

	h := sha256.New()
	mw := io.MultiWriter(tmp, h)
	written, copyErr := io.Copy(mw, data)
	if closeErr := tmp.Close(); closeErr != nil && copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return 0, "", copyErr
	}
	hash := hex.EncodeToString(h.Sum(nil))
	if expectedHash != "" && !strings.EqualFold(expectedHash, hash) {
		return 0, "", fmt.Errorf("sha256 mismatch: expected %s got %s", expectedHash, hash)
	}
	if err := root.Chmod(tmpRel, 0o644); err != nil {
		return 0, "", fmt.Errorf("chmod temp: %w", err)
	}
	if ctx.Err() != nil {
		return 0, "", ctx.Err()
	}
	if err := place(root, tmpRel); err != nil {
		return 0, "", err
	}
	removeTmp = true
	return written, hash, nil
}

func (b *LocalBackend) Delete(ctx context.Context, path string, opts *BackendOpts) error {
	if err := ValidateRelPath(b.basePath, path); err != nil {
		return fmt.Errorf("path traversal blocked: %w", err)
	}
	root, err := os.OpenRoot(b.basePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()
	err = root.Remove(filepath.Clean(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (b *LocalBackend) Exists(ctx context.Context, path string, opts *BackendOpts) (bool, error) {
	if err := ValidateRelPath(b.basePath, path); err != nil {
		return false, fmt.Errorf("path traversal blocked: %w", err)
	}
	root, err := os.OpenRoot(b.basePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer root.Close()
	_, err = root.Stat(filepath.Clean(path))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (b *LocalBackend) Size(_ context.Context, path string, _ *BackendOpts) (int64, error) {
	if err := ValidateRelPath(b.basePath, path); err != nil {
		return 0, fmt.Errorf("path traversal blocked: %w", err)
	}
	root, err := os.OpenRoot(b.basePath)
	if err != nil {
		return 0, fmt.Errorf("open library: %w", err)
	}
	defer root.Close()
	info, err := root.Stat(filepath.Clean(path))
	if errors.Is(err, os.ErrNotExist) {
		if err := requireEntries(root); err != nil {
			return 0, err
		}
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("not a regular file")
	}
	return info.Size(), nil
}

// requireEntries returns an error for an empty library. The folder of a mount
// that is missing is empty, but one that lost a file still has its folders.
func requireEntries(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err := dir.ReadDir(1); errors.Is(err, io.EOF) {
		return errors.New("library folder is empty: check the mount")
	} else if err != nil {
		return err
	}
	return nil
}

func (b *LocalBackend) ListFunc(ctx context.Context, prefix string, opts *BackendOpts, fn func(string) error) error {
	if err := ValidateRelPath(b.basePath, prefix); err != nil {
		return fmt.Errorf("path traversal blocked: %w", err)
	}
	root := filepath.Join(b.basePath, filepath.Clean(prefix))
	var count int
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // skip inaccessible
		}
		if d.IsDir() {
			return nil
		}
		// Check context cancellation every 1000 files
		count++
		if count%1000 == 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		rel, _ := filepath.Rel(b.basePath, path)
		return fn(rel)
	})
}

var _ StorageBackend = (*LocalBackend)(nil)
var _ StreamingBackend = (*LocalBackend)(nil)
