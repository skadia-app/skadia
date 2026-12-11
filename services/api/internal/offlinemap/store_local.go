package offlinemap

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// LocalStore keeps published archives in StoreDir(dir) of the offline map
// directory. Publishing renames a finished file from ScratchDir(dir), which
// lies on the same file system, so readers never see a partial archive.
//
// Reading needs no write access: the store and scratch directories are only
// created by Put and Probe.
type LocalStore struct {
	dir string
}

// NewLocalStore returns the local store of the offline map directory dir
// (OFFLINE_MAP_DIR). dir must be absolute.
func NewLocalStore(dir string) (*LocalStore, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("offlinemap: local store directory must be absolute, got %q", dir)
	}
	return &LocalStore{dir: filepath.Clean(dir)}, nil
}

func (s *LocalStore) Kind() string { return StoreKindLocal }

// path returns the file path of a key, built from its parsed components.
func (s *LocalStore) path(key string) (Key, string, error) {
	k, err := ParseKey(key)
	if err != nil {
		return Key{}, "", err
	}
	return k, filepath.Join(StoreDir(s.dir), filepath.FromSlash(k.String())), nil
}

func (s *LocalStore) Open(ctx context.Context, key string) (Object, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k, p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	obj, err := OpenFile(p)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, k)
		}
		return nil, fmt.Errorf("offlinemap: open %s: %w", k, err)
	}
	return obj, nil
}

func (s *LocalStore) Put(ctx context.Context, key, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, dst, err := s.path(key)
	if err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("offlinemap: publish %s: %w", k, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("offlinemap: publish %s: source is not a regular file", k)
	}
	if err := syncFile(path); err != nil {
		return fmt.Errorf("offlinemap: publish %s: sync source: %w", k, err)
	}
	if err := s.mkdirSynced(filepath.Dir(dst)); err != nil {
		return fmt.Errorf("offlinemap: publish %s: %w", k, err)
	}
	if err := renameNoReplace(path, dst); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %s", ErrKeyExists, k)
		}
		return fmt.Errorf("offlinemap: publish %s: %w", k, err)
	}
	if err := fsyncDir(filepath.Dir(dst)); err != nil {
		return fmt.Errorf("offlinemap: publish %s: sync directory: %w", k, err)
	}
	if err := fsyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("offlinemap: publish %s: sync source directory: %w", k, err)
	}
	return nil
}

func (s *LocalStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("offlinemap: delete %s: %w", k, err)
	}
	if err := fsyncDir(filepath.Dir(p)); err != nil {
		return fmt.Errorf("offlinemap: delete %s: sync directory: %w", k, err)
	}
	return nil
}

func (s *LocalStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	root := StoreDir(s.dir)
	var out []ObjectInfo
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if !strings.HasPrefix(name, prefix) {
			return nil
		}
		k, err := ParseKey(name)
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // deleted while walking
			}
			return err
		}
		out = append(out, ObjectInfo{Key: k.String(), Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("offlinemap: list store: %w", err)
	}
	return out, nil
}

// Probe writes a file in the scratch directory, publishes it into the store
// directory with the same rename Put uses and removes it.
func (s *LocalStore) Probe(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	scratch := ScratchDir(s.dir)
	store := StoreDir(s.dir)
	for _, d := range []string{scratch, store} {
		if err := s.mkdirSynced(d); err != nil {
			return fmt.Errorf("offlinemap: probe: %w", err)
		}
	}
	name := ".probe-" + randomHex(8)
	src := filepath.Join(scratch, name)
	dst := filepath.Join(store, name)
	if err := os.WriteFile(src, []byte("probe\n"), 0o600); err != nil {
		return fmt.Errorf("offlinemap: probe: write scratch: %w", err)
	}
	defer os.Remove(src)
	if err := syncFile(src); err != nil {
		return fmt.Errorf("offlinemap: probe: sync scratch: %w", err)
	}
	if err := renameNoReplace(src, dst); err != nil {
		return fmt.Errorf("offlinemap: probe: publish: %w", err)
	}
	if err := os.Remove(dst); err != nil {
		return fmt.Errorf("offlinemap: probe: remove: %w", err)
	}
	return nil
}

// mkdirSynced creates dir and its missing parents below the offline map
// directory and syncs every directory that gained an entry.
func (s *LocalStore) mkdirSynced(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	parent := filepath.Dir(dir)
	if parent != dir && strings.HasPrefix(parent, s.dir) {
		if err := s.mkdirSynced(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return fsyncDir(parent)
}

// linkNoReplace moves src to dst without ever replacing dst: it links dst
// to src (which fails when dst exists) and removes src. Readers see dst
// either missing or complete. It fails with an error matching fs.ErrExist
// when dst exists.
func linkNoReplace(src, dst string) error {
	if err := os.Link(src, dst); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fs.ErrExist
		}
		return err
	}
	return os.Remove(src)
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var _ Store = (*LocalStore)(nil)
