package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// LocalFile is a registered file of the local storage below BasePath.
type LocalFile struct {
	BasePath, ID, UserID, Path string
}

// Relocate moves the file with its .meta sidecar to wanted or, if that is
// taken, to the next free name, and returns the new path. A file that has one
// of these names already stays there. The record gets the new path and, with
// set, other columns: ", column = $5" with the values in args.
//
// The old name is removed after the record has changed, so an interruption
// leaves at most an unused second name or temporary copy. No other registered
// file is ever replaced or removed.
func (f LocalFile) Relocate(ctx context.Context, pool *pgxpool.Pool, wanted, set string, args ...any) (string, error) {
	return f.relocateChecked(ctx, pool, wanted, set, nil, args...)
}

func (f LocalFile) checkRelocateGuardTx(ctx context.Context, tx pgx.Tx, registered string, beforeUpdate func(context.Context, pgx.Tx) error) error {
	if beforeUpdate == nil {
		return nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM user_files
		WHERE id = $1 AND user_id = $2 AND storage_backend = 'local' AND storage_path = $3
		FOR UPDATE`, f.ID, f.UserID, registered).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("record has changed")
	}
	if err != nil {
		return err
	}
	return beforeUpdate(ctx, tx)
}

func (f LocalFile) relocateChecked(ctx context.Context, pool *pgxpool.Pool, wanted, set string, beforeUpdate func(context.Context, pgx.Tx) error, args ...any) (string, error) {
	// Compare against the original registration, including legacy absolute paths.
	registered := f.Path
	rel, ok := libraryPath(f.BasePath, registered, "local")
	if !ok {
		return "", errors.New("shadowfs: invalid registered path")
	}
	f.Path = rel
	storage := NewLocalBackend(f.BasePath)
	newPath, err := f.addName(ctx, storage, wanted, func() (string, error) {
		return freeName(ctx, pool, f.BasePath, wanted, f.Path)
	})
	if err != nil {
		return "", fmt.Errorf("shadowfs: move file: %w", err)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := f.checkRelocateGuardTx(ctx, tx, registered, beforeUpdate); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE user_files SET storage_path = $1, is_renaming = false, updated_at = NOW()`+set+`
			WHERE id = $2 AND user_id = $3 AND storage_backend = 'local' AND storage_path = $4`,
			append([]any{newPath, f.ID, f.UserID, registered}, args...)...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("record has changed")
		}
		// Taken last, so that waiting for the record does not hold up others.
		return lockRegistration(ctx, tx, f.UserID)
	})
	if newPath == f.Path {
		return newPath, err
	}
	if err != nil {
		if discardUnregistered(ctx, pool, storage, "local", f.UserID, newPath, false, nil) != f.ID {
			cleanEmptyDirs(filepath.Dir(filepath.Join(f.BasePath, newPath)), f.BasePath)
			return "", fmt.Errorf("shadowfs: register new place of file: %w", err)
		}
		// Only the confirmation of the commit was lost.
	}
	f.moveSidecar(newPath)
	if err := storage.Delete(context.WithoutCancel(ctx), f.Path, nil); err != nil {
		slog.Warn("shadowfs: removing the old name of a file failed", "file_id", f.ID, "reason", importdiag.LogReason(err))
	}
	cleanEmptyDirs(filepath.Dir(filepath.Join(f.BasePath, f.Path)), f.BasePath)
	return newPath, nil
}

// addName makes the file available under a new name too. It is copied only if
// it cannot be linked, for example to another file system.
func (f LocalFile) addName(ctx context.Context, storage *LocalBackend, wanted string, nextName func() (string, error)) (string, error) {
	for _, path := range []string{f.Path, wanted} {
		if err := ValidateRelPath(f.BasePath, path); err != nil {
			return "", err
		}
	}
	root, err := os.OpenRoot(f.BasePath)
	if err != nil {
		return "", err
	}
	defer root.Close()
	rel := filepath.Clean(f.Path)
	info, err := root.Lstat(rel)
	if err != nil {
		return "", err
	}
	if info.Mode().IsRegular() { // A relative link would point elsewhere from its new place.
		if err := root.MkdirAll(filepath.Dir(filepath.Clean(wanted)), 0o755); err != nil {
			return "", err
		}
		name, err := storage.placeNew(nextName, func(name string) error {
			if name == rel {
				return nil
			}
			return root.Link(rel, name)
		})
		if !cannotLink(err) {
			return name, err
		}
	}
	data, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer data.Close()
	name, _, _, err := storage.WriteNew(ctx, wanted, data, "", nextName)
	return name, err
}

// moveSidecar moves the .meta file, if there is one, next to the new path.
func (f LocalFile) moveSidecar(newPath string) {
	root, err := os.OpenRoot(f.BasePath)
	if err == nil {
		defer root.Close()
		err = root.Rename(filepath.Clean(f.Path)+".meta", filepath.Clean(newPath)+".meta")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("shadowfs: moving the sidecar of a file failed", "file_id", f.ID, "reason", importdiag.LogReason(err))
	}
}

// discardUnregistered removes a file that was written but not registered. It
// stays if a record refers to its path, which also happens when the
// confirmation of a commit is lost, and returns the ID of that record. The lock
// waits for a commit that is still running. With shared, another import may
// just be registering the same object, so it stays unless the account is gone.
func discardUnregistered(ctx context.Context, pool *pgxpool.Pool, storage StorageBackend, backend, userID, path string, shared bool, opts *BackendOpts) (recordID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var keep bool
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockRegistration(ctx, tx, userID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT id::text FROM user_files WHERE storage_backend = $1 AND storage_path = $2), ''),
			    $3 AND EXISTS (SELECT 1 FROM users WHERE id = $4)`,
			backend, path, shared, userID).Scan(&recordID, &keep)
	})
	if err == nil && recordID == "" && !keep {
		err = storage.Delete(ctx, path, opts)
	}
	if err != nil {
		slog.Error("shadowfs: cleanup of an unregistered file failed", "reason", importdiag.LogReason(err))
	}
	return recordID
}

// lockRegistration waits for the other registrations of the user.
func lockRegistration(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, dbutil.AdvisoryLockKey("shadowfs:register:"+userID))
	return err
}
