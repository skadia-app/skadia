package shadowfs

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// LibraryDirs reserves the roots of other stores that can share a bucket.
type LibraryDirs []string

func (dirs LibraryDirs) Reserved(name string) bool {
	key := libraryKey(name)
	if storagecleanup.ReservedLibraryRoot(key) {
		return true
	}
	for _, prefix := range dirs {
		first, _, _ := strings.Cut(storagecleanup.S3Prefix(prefix), "/")
		if first != "" && libraryKey(first) == key {
			return true
		}
	}
	return false
}

// LibraryDirTaken also considers archived and pending files under earlier
// names. The caller serializes name assignments through commit.
func LibraryDirTaken(ctx context.Context, tx pgx.Tx, base, userID, name string) (bool, error) {
	var taken bool
	err := dbaccount.InSystem(ctx, tx, dbaccount.Admin, func(ctx context.Context) error {
		var err error
		taken, err = libraryDirTaken(ctx, tx, base, userID, name)
		return err
	})
	return taken, err
}

func libraryDirTaken(ctx context.Context, q pgx.Tx, base, userID, name string) (bool, error) {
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
