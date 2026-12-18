package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// unlockUserPurgeSession must confirm release before the connection is reused.
// Cleanup has its own deadline because the purge's context may be canceled.
// On any error the caller must destroy the session instead of returning it.
func unlockUserPurgeSession(conn interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, userID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var unlocked bool
	if err := conn.QueryRow(ctx,
		`SELECT pg_advisory_unlock(hashtextextended('gdpr_purge:' || $1, 0))`, userID).Scan(&unlocked); err != nil {
		return fmt.Errorf("unlock user purge: %w", err)
	}
	if !unlocked {
		return fmt.Errorf("unlock user purge: release not confirmed")
	}
	return nil
}
