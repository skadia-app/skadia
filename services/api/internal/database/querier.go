package database

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// rowQuerier supports statements and single-row queries on a pool or transaction.
type rowQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Querier is implemented by both *pgxpool.Pool and pgx.Tx.
// Use it to pass either a pool or a transaction to functions that execute SQL.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

type dbQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// withOptionalSavepoint isolates best-effort metadata lookups in a PostgreSQL
// SAVEPOINT when q is a pgx.Tx so a permission/missing-schema failure cannot
// leave the enclosing transaction in an aborted state (SQLSTATE 25P02).
// Context cancellation and unexpected DB errors are propagated to the caller.
func withOptionalSavepoint(ctx context.Context, q dbQueryer, fn func(dbQueryer) error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	var runErr error
	if tx, ok := q.(pgx.Tx); ok {
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := fn(sp); err != nil {
			_ = sp.Rollback(ctx)
			runErr = err
		} else {
			return sp.Commit(ctx)
		}
	} else {
		runErr = fn(q)
	}
	if runErr == nil || errors.Is(runErr, pgx.ErrNoRows) {
		return nil
	}
	if isOptionalMetadataIgnorableErr(runErr) {
		return nil
	}
	return runErr
}

func isOptionalMetadataIgnorableErr(err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code {
		case "42501", // insufficient_privilege
			"42P01", // undefined_table
			"42703": // undefined_column
			return true
		}
	}
	return false
}
