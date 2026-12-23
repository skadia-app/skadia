package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// ResolveCollision appends _1, _2 etc. to the file stem if a file already
// exists at basePath + relativePath. Returns the collision-free relative path.
func ResolveCollision(basePath, relativePath string) string {
	for i := range 1000 {
		name := numberedName(relativePath, i)
		if _, err := os.Lstat(filepath.Join(basePath, name)); errors.Is(err, os.ErrNotExist) {
			return name
		}
	}
	return numberedName(relativePath, 1000)
}

// freeName returns path or, if that is taken, the next name (_1, _2, …) that
// neither a file of the local storage nor a record has. The file of a record
// can be missing. If the search gets to own, the present name of the file, it
// returns that. Another process can take the name before it is used: only
// WriteNew and Relocate put a file there without replacing one.
func freeName(ctx context.Context, q database.Querier, basePath, path, own string) (string, error) {
	cleaned := filepath.Clean(path)
	if cleaned == "" || cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return path, nil
	}
	root, err := os.OpenRoot(basePath)
	if err != nil {
		return path, nil
	}
	defer root.Close()

	for i := range 1000 {
		name := numberedName(path, i)
		if name == own {
			return own, nil
		}
		if _, err := root.Lstat(filepath.Clean(name)); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		var registered bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files
			WHERE storage_backend = 'local' AND storage_path = $1)`, name).Scan(&registered); err != nil {
			return "", fmt.Errorf("shadowfs: look up file name: %w", err)
		}
		if !registered {
			return name, nil
		}
	}
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + "_" + uuid.New().String()[:8] + ext, nil
}

// numberedName returns the i-th alternative of a file name, path itself for 0.
func numberedName(path string, i int) string {
	if i == 0 {
		return path
	}
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s_%d%s", strings.TrimSuffix(path, ext), i, ext)
}
