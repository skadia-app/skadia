package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// RunUserWork visits each selected account once. Work returns false without
// an error only for a deliberate skip (e.g. another worker won the insert).
func (db *DB) RunUserWork(ctx context.Context, users []string, work func(context.Context, string) (bool, error)) (int, error) {
	seen := make(map[string]bool, len(users))
	var failures []error
	done := 0
	for _, id := range users {
		if ctx.Err() != nil {
			break
		}
		if seen[id] {
			failures = append(failures, fmt.Errorf("duplicate account %s", id))
			continue
		}
		seen[id] = true
		account, err := db.Accounts.WorkAccount(ctx, id)
		var completed bool
		if err == nil {
			completed, err = work(account, id)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("user %s: %w", id, err))
		} else if completed {
			done++
		}
	}
	return done, errors.Join(append(failures, ctx.Err())...)
}

var errUserPageRead = errors.New("read account page")

// userPages closes each reader before visiting the page, including on a
// single-connection pool. A failed visit does not discard later pages.
func (db *DB) userPages(ctx context.Context, purpose dbaccount.Purpose, selection string, visit func([]string) error, args ...any) error {
	const size = 100
	var cursor *string
	var failures error
	for {
		rows, err := db.Pool.Query(dbaccount.System(ctx, purpose),
			"SELECT DISTINCT user_id FROM ("+selection+") candidates(user_id) WHERE ($1::uuid IS NULL OR user_id>$1) ORDER BY user_id LIMIT $2", append([]any{cursor, size}, args...)...)
		if err != nil {
			return errors.Join(failures, err)
		}
		users, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return errors.Join(failures, errUserPageRead, err)
		}
		if len(users) == 0 {
			return failures
		}
		cursor = &users[len(users)-1]
		if err = visit(users); err != nil {
			failures = errors.Join(failures, err)
		}
		if len(users) < size || ctx.Err() != nil {
			return errors.Join(failures, ctx.Err())
		}
	}
}

// ForEachUser visits non-deleted accounts in ID order.
func (db *DB) ForEachUser(ctx context.Context, fn func(context.Context, string) error) error {
	return db.forSelectedUsers(ctx, dbaccount.Upkeep, "SELECT id FROM users WHERE deleted_at IS NULL", fn)
}

func (db *DB) forSelectedUsers(ctx context.Context, purpose dbaccount.Purpose, selection string, fn func(context.Context, string) error, args ...any) error {
	return db.userPages(ctx, purpose, selection, func(users []string) error {
		_, err := db.RunUserWork(ctx, users, func(account context.Context, id string) (bool, error) { return true, fn(account, id) })
		return err
	}, args...)
}

// ForEachRenameUser reads only IDs until the account callback.
func (db *DB) ForEachRenameUser(ctx context.Context, fileType string, fn func(context.Context, string) error) error {
	return db.forSelectedUsers(ctx, dbaccount.Upkeep, `SELECT u.id FROM users u
 WHERE u.is_active AND u.deleted_at IS NULL AND EXISTS (
 SELECT FROM user_files uf WHERE uf.user_id=u.id AND uf.file_type=$3
 AND uf.storage_backend='local' AND uf.status='active')`, fn, fileType)
}
