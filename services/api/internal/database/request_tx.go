package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// withRequestTx binds database operations to the authenticated account. Callers
// inside this package must use only tx for those operations, never the pool.
// The callback receives the same canonical account used to bind the transaction.
// The request role and account are local to the transaction and both must be
// installed before the callback runs. The login must already permit SET ROLE.
func (db *DB) withRequestTx(ctx context.Context, userID string, fn func(pgx.Tx, string) error) error {
	account, err := uuid.Parse(userID)
	accountID := account.String()
	if err != nil || account == uuid.Nil || !strings.EqualFold(userID, accountID) {
		return fmt.Errorf("request account must be a nonzero canonical UUID")
	}
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// Bind under the login before switching roles: the request role need not
		// have permission to call set_config.
		if _, err := tx.Exec(ctx, "SELECT pg_catalog.set_config('app.current_user_id', $1, true)", accountID); err != nil {
			return fmt.Errorf("set local request account: %w", err)
		}
		role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("set local request role: %w", err)
		}
		return fn(tx, accountID)
	})
}
