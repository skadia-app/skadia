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

	if _, err := tx.Exec(ctx, `
		DELETE FROM target_collection_member_reverse_index
		WHERE collection_id IN (SELECT id FROM target_collections WHERE owner_user_id = $1)
	`, userID); err != nil {
		return fmt.Errorf("delete target collection reverse index: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO target_collection_member_reverse_index (
			member_kind, member_id, collection_id, collection_member_id, contributes_bounds
		)
		SELECT member_kind, member_id, collection_id, id,
		       member_kind IN ('course', 'place', 'region', 'collection')
		FROM target_collection_members
		WHERE collection_id IN (SELECT id FROM target_collections WHERE owner_user_id = $1)
		  AND removed_at IS NULL
		  AND member_id IS NOT NULL
		  AND member_kind <> 'external_ref'
	`, userID); err != nil {
		return fmt.Errorf("rebuild target collection reverse index: %w", err)
	}

	if err := database.RebuildOwnedTargetCollectionSummariesTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("rebuild target collection summary projection: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("target object state commit: %w", err)
	}
	return nil
}
