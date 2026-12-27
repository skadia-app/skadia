package shadowfs

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

const claimedAccountsSQL = database.ClaimedAccountsSQL

// AvailableFileSQL applies to queries on user_files without a table alias.
// Files of a claimed account can disappear at any point during cleanup.
const AvailableFileSQL = database.AvailableFileSQL

// CanonicalizeParentTypes fixes legacy parent_type values.
// Idempotent — safe to run on every startup.
func CanonicalizeParentTypes(ctx context.Context, pool *pgxpool.Pool) error {
	tag, err := pool.Exec(ctx,
		`UPDATE user_files SET parent_type = 'photo' WHERE parent_type = 'activity_photo' AND `+AvailableFileSQL)
	if err != nil {
		return fmt.Errorf("canonicalize parent_type: %w", err)
	}
	if tag.RowsAffected() > 0 {
		slog.Info("canonicalized parent_type values", "rows", tag.RowsAffected())
	}
	return nil
}
