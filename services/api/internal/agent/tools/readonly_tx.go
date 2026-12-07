package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// readonlyPool resolves the preferred database pool for read-only agent tools.
// When READONLY_DATABASE_URL is configured (deps.Readonly or
// deps.DB.ReadonlyPool), queries run as skadia_readonly so PostgreSQL
// Row-Level Security and read-only privileges are enforced. deps.DB.Pool is
// only used as a fallback when no readonly pool is attached (e.g. focused unit
// tests or instances launched without READONLY_DATABASE_URL).
func readonlyPool(deps *Deps) (*pgxpool.Pool, error) {
	if deps == nil {
		return nil, fmt.Errorf("tool deps are required")
	}
	if deps.Readonly != nil {
		return deps.Readonly, nil
	}
	if deps.DB != nil {
		if deps.DB.ReadonlyPool != nil {
			return deps.DB.ReadonlyPool, nil
		}
		if deps.DB.Pool != nil {
			return deps.DB.Pool, nil
		}
	}
	return nil, fmt.Errorf("readonly database pool is required")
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
	if pool == nil {
		return fmt.Errorf("readonly database pool is required")
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if trimmed := strings.TrimSpace(userID); trimmed != "" {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", trimmed); err != nil {
			return fmt.Errorf("set local rls context: %w", err)
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
