package dataimport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func refreshImportedTargetObjectState(ctx context.Context, pool *pgxpool.Pool, userID string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("target object state begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("target object state set RLS context: %w", err)
	}

	if err := database.RebuildOwnedTargetObjectProjectionsTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("rebuild target object search projection: %w", err)
	}

	if err := database.RebuildOwnedTargetCollectionSummariesTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("rebuild target collection summary projection: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("target object state commit: %w", err)
	}
	return nil
}
