package shadowfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Fold only to find candidates. Two spellings can name different files.
func libraryKey(path string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFD.String(path)))
}

// Keep relative object keys verbatim. Only legacy absolute paths need
// translating to a path relative to the configured library.
func libraryPath(base, name, backend string) (string, bool) {
	if filepath.IsAbs(name) {
		if base == "" {
			return "", false
		}
		rel, err := filepath.Rel(base, name)
		if err != nil {
			return "", false
		}
		name = rel
	}
	if !filepath.IsLocal(name) || filepath.Clean(name) == "." {
		return "", false
	}
	if backend == "local" {
		name = filepath.Clean(name)
	}
	return name, true
}

var errParent = errors.New("library parent is not a directory")

func checkParents(root *os.Root, path string) error {
	for i, c := range path {
		if c != '/' {
			continue
		}
		info, err := root.Lstat(path[:i])
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errParent
		}
	}
	return nil
}

func localFileInfo(root *os.Root, path string) (os.FileInfo, error) {
	if err := checkParents(root, path); err != nil {
		return nil, err
	}
	return root.Lstat(path)
}

type registeredNames map[string][]string

func (names registeredNames) add(path string) {
	key := libraryKey(path)
	names[key] = append(names[key], path)
}

func (names registeredNames) contains(root *os.Root, path string) (bool, error) {
	key := libraryKey(path)
	if found, err := names.matches(root, path, key, ""); found || err != nil {
		return found, err
	}
	if main, ok := companionBase(key); ok {
		return names.matches(root, path, main, key[len(main):])
	}
	return false, nil
}

func (names registeredNames) matches(root *os.Root, path, key, suffix string) (bool, error) {
	for _, name := range names[key] {
		candidate := name + suffix
		if candidate == path {
			return true, nil
		}
		a, err := localFileInfo(root, candidate)
		if absent(err, suffix) {
			continue
		}
		if err != nil {
			return false, err
		}
		b, err := localFileInfo(root, path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if os.SameFile(a, b) {
			return true, nil
		}
	}
	return false, nil
}

func isTempPath(path string) bool {
	return strings.HasPrefix(path, "_temp/") || strings.Contains(path, "/_temp/")
}

func (j *ReconcileJob) tempRegistrations(ctx context.Context) (registeredNames, error) {
	rows, err := j.pool.Query(ctx, `SELECT storage_path FROM user_files WHERE storage_backend='local'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := registeredNames{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if path, ok := libraryPath(j.basePath, raw, "local"); ok && isTempPath(libraryKey(path)) {
			names.add(path)
		}
	}
	return names, rows.Err()
}
