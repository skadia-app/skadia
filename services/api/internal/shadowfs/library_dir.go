package shadowfs

import (
	"context"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// LibraryDirs reserves the roots of other stores that can share a bucket.
type LibraryDirs []string

func (dirs LibraryDirs) Reserved(name string) bool {
	key := libraryKey(name)
	if key == ".skadia" || slices.Contains(legacyUserRoots, key) || slices.Contains(moreLegacyRoots, key) {
		return true
	}
	for _, prefix := range dirs {
		first, _, _ := strings.Cut(strings.Trim(prefix, "/"), "/")
		if first != "" && libraryKey(first) == key {
			return true
		}
	}
	return false
}

// LibraryDirTaken also considers archived and pending files under earlier
// names. The caller serializes name assignments through commit.
func LibraryDirTaken(ctx context.Context, q database.Querier, base, userID, name string) (bool, error) {
	rows, err := q.Query(ctx, `SELECT library_dir_name, 'local' FROM users WHERE id <> $1 AND library_dir_name IS NOT NULL
 UNION ALL SELECT storage_path,storage_backend FROM user_files WHERE user_id <> $1`, userID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	key := libraryKey(name)
	for rows.Next() {
		var raw, backend string
		if err := rows.Scan(&raw, &backend); err != nil {
			return false, err
		}
		if path, ok := libraryPath(base, raw, backend); ok {
			dir, _, _ := strings.Cut(path, "/")
			if libraryKey(dir) == key {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}
