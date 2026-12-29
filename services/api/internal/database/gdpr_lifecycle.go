package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const purgeGracePeriodSQL = `INTERVAL '30 days'`

// claimUserPurge is the irreversible boundary before the first data deletion.
// The conditional UPDATE serializes with restores on the user row across all
// processes. The claim survives cancellation or a crash; retries retain it.
// The database guard prevents any writer from restoring a claimed account.
// Scheduled purges recheck the grace period here; already-claimed retries
// remain eligible because their irreversible deletion may be incomplete.
func claimUserPurge(ctx context.Context, conn interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, userID string, onlyExpired bool) error {
	var id string
	err := conn.QueryRow(ctx, `UPDATE users
  SET purge_started_at = COALESCE(purge_started_at, NOW()), is_active = false
  WHERE id = $1 AND deleted_at IS NOT NULL
    AND (NOT $2::boolean OR purge_started_at IS NOT NULL OR deleted_at < NOW() - `+purgeGracePeriodSQL+`)
  RETURNING id`, userID, onlyExpired).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPurgeSkipped
	}
	if err != nil {
		return fmt.Errorf("claim user purge: %w", err)
	}
	return nil
}

// IsUserPurgeStarted identifies the database refusal to restore or reactivate
// an account whose irreversible purge was already claimed.
func IsUserPurgeStarted(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName == "users_purge_irreversible"
}
