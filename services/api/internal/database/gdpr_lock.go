package database

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// userPurgeLockKey asks the server for the key of the session-level advisory
// lock that serializes the purge of userID. The server computes the key, so
// it stays the one that a process of an earlier version takes while both
// versions run next to each other.
func userPurgeLockKey(ctx context.Context, pool *pgxpool.Pool, userID string) (int64, error) {
	return dbutil.ServerAdvisoryLockKey(ctx, pool, userPurgeLockName(userID),
		`hashtextextended('gdpr_purge:' || $1, 0)`, userID)
}

// userPurgeLockName names the purge lock of userID in errors and log lines.
func userPurgeLockName(userID string) string {
	return "purge of user " + userID
}
