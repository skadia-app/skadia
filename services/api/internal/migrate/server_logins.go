package migrate

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// installServerLogins creates the logins of the server processes.
func installServerLogins(ctx context.Context, db migrationDB) error {
	if err := execBriefly(ctx, db, "SELECT skadia_rules.install_logins()"); err != nil {
		return fmt.Errorf("install the logins of the server: %w", withMigrationAdvice(err))
	}
	return nil
}

// execBriefly runs one statement in a transaction with a short wait for locks
// and repeats it when it lost its place.
func execBriefly(ctx context.Context, db migrationDB, statement string) error {
	return retryAfterDeadlock(ctx, deadlockRetryDelay, func() error {
		return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '500ms'"); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, statement)
			return err
		})
	})
}
