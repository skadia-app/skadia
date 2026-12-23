package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The conditions that decide which data an account uses, the lock that
// orders its writers and the revision its previews are checked against.
// Every reader and writer uses the helpers of this file. The database guard
// (workshop_require_legacy) reads the same column.

// workshopActiveSQL is the condition that the account named by the SQL
// expression owner keeps its equipment in the workshop.
func workshopActiveSQL(owner string) string {
	return `EXISTS(SELECT FROM workshop_accounts active WHERE active.user_id=` + owner + ` AND active.taken_over_at IS NOT NULL)`
}

// workshopLockKeySQL is the advisory lock key of the account $1. The lock
// also covers an account that has no workshop row yet.
const workshopLockKeySQL = `hashtextextended('workshop:' || $1::uuid::text,0)`

// shareWorkshop waits for the shared side of the lock: tx runs next to other
// writers of the older records, but not during a workshop change. Like
// lockWorkshop, it comes before any row lock.
func shareWorkshop(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(`+workshopLockKeySQL+`)`, owner); err != nil {
		return fmt.Errorf("share workshop lock: %w", err)
	}
	return nil
}
