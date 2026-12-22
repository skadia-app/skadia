// Package fileutil holds file operations that several packages share.
package fileutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// ErrNotRegular is the error of RemoveRegular for an entry that is not a
// regular file.
var ErrNotRegular = errors.New("not a regular file")

// RemoveRegular removes the regular file at path and returns its size. A
// missing file is fine, also when it goes between the check and the
// removal. Any other entry (a directory, a symbolic link, a device) stays,
// with an error that names it by name and wraps ErrNotRegular.
func RemoveRegular(path, name string) (int64, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	return fi.Size(), nil
}
