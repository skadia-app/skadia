package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// readonlyPool returns the pool of the read-only role, under which row-level
// security and the read-only privileges of the assistant apply. Without it the
// tool is not available: there is no other pool to read from in its place.
func readonlyPool(deps *Deps) (*pgxpool.Pool, error) {
	if deps == nil {
		return nil, fmt.Errorf("tool deps are required")
	}
	if deps.Readonly != nil {
		return deps.Readonly, nil
	}
	if deps.DB != nil && deps.DB.ReadonlyPool != nil {
		return deps.DB.ReadonlyPool, nil
	}
	return nil, agent.ReaderUnavailableError{}
}

// withReadonlyUserTx executes fn inside a PostgreSQL READ ONLY transaction on
// the preferred readonly pool. When userID is non-empty, it sets the
// transaction-local RLS context app.current_user_id so skadia_readonly policies
// isolate rows to that user.
func withReadonlyUserTx(ctx context.Context, deps *Deps, userID string, fn func(pgx.Tx) error) error {
	pool, err := readonlyPool(deps)
	if err != nil {
		return err
	}
	return withReadonlyPoolUserTx(ctx, pool, userID, fn)
}

func withReadonlyPoolUserTx(ctx context.Context, pool *pgxpool.Pool, userID string, fn func(pgx.Tx) error) error {
	return withReadonlyPoolUserTxOptions(ctx, pool, userID, pgx.TxOptions{AccessMode: pgx.ReadOnly}, fn)
}

func withReadonlyPoolUserRepeatableReadTx(ctx context.Context, pool *pgxpool.Pool, userID string, fn func(pgx.Tx) error) error {
	return withReadonlyPoolUserTxOptions(ctx, pool, userID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func withReadonlyPoolUserTxOptions(ctx context.Context, pool *pgxpool.Pool, userID string, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	tx, err := beginReadonlyPoolUserTx(ctx, pool, userID, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// beginReadonlyPoolUserTx is for a reader that stays open across other work.
// The caller ends it.
func beginReadonlyPoolUserTx(ctx context.Context, pool *pgxpool.Pool, userID string, opts pgx.TxOptions) (pgx.Tx, error) {
	if pool == nil {
		return nil, agent.ReaderUnavailableError{}
	}
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if trimmed := strings.TrimSpace(userID); trimmed != "" {
		if err := dbaccount.SetAccount(ctx, tx, trimmed); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("set local rls context: %w", err)
		}
	}
	return tx, nil
}

func queryRowsForUser(ctx context.Context, deps *Deps, userID, sql string, args ...any) ([]map[string]any, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("RLS context not initialized: userID is required")
	}
	var out []map[string]any
	err := withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out, err = collectToolRows(rows)
		return err
	})
	return out, err
}

func queryRowsFromPoolForUser(ctx context.Context, pool *pgxpool.Pool, userID, sql string, args ...any) ([]map[string]any, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("RLS context not initialized: userID is required")
	}
	var out []map[string]any
	err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out, err = collectToolRows(rows)
		return err
	})
	return out, err
}

// queryRows runs a read-only query against shared/public tables (such as OSM
// reference tables) inside a PostgreSQL READ ONLY transaction.
func queryRows(ctx context.Context, deps *Deps, sql string, args ...any) ([]map[string]any, error) {
	var out []map[string]any
	err := withReadonlyUserTx(ctx, deps, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out, err = collectToolRows(rows)
		return err
	})
	return out, err
}
