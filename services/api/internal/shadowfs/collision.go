package shadowfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// ResolveCollision appends _1, _2 etc. to the file stem if a file already
// exists at basePath + relativePath. Returns the collision-free relative path.
func ResolveCollision(basePath, relativePath string) string {
	return resolveCollision(basePath, relativePath, func(string) bool { return false })
}

// resolveCollision also passes over the names that are taken although no such
// file exists.
func resolveCollision(basePath, relativePath string, taken func(string) bool) string {
	cleaned := filepath.Clean(relativePath)
	if cleaned == "" || cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return relativePath
	}
	root, err := os.OpenRoot(basePath)
	if err != nil {
		return relativePath
	}
	defer root.Close()

	free := func(name string) bool {
		_, err := root.Lstat(filepath.Clean(name))
		return errors.Is(err, os.ErrNotExist) && !taken(name)
	}
	if free(relativePath) {
		return relativePath
	}

	ext := filepath.Ext(relativePath)
	stem := strings.TrimSuffix(relativePath, ext)

	for i := 1; i < 1000; i++ {
		candidate := fmt.Sprintf("%s_%d%s", stem, i, ext)
		if free(candidate) {
			return candidate
		}
	}
	return stem + "_" + uuid.New().String()[:8] + ext
}
