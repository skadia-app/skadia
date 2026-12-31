package migrate

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// installServerLogins creates the logins of the server processes and makes
// the map login the owner of the tables that map work replaces. Each table
// is a transaction of its own that waits only briefly for its lock. What an
// interrupted import left behind must not keep the setup from finishing.
func installServerLogins(ctx context.Context, db migrationDB) error {
	if err := execBriefly(ctx, db, "SELECT skadia_rules.install_logins()"); err != nil {
		return fmt.Errorf("install the logins of the server: %w", withMigrationAdvice(err))
	}
	rows, err := db.Query(ctx, "SELECT command, needed FROM skadia_rules.map_handover")
	if err != nil {
		return fmt.Errorf("list the map tables: %w", err)
	}
	type step struct {
		Command string
		Needed  bool
	}
	steps, err := pgx.CollectRows(rows, pgx.RowToStructByPos[step])
	if err != nil {
		return fmt.Errorf("list the map tables: %w", err)
	}
	for _, s := range steps {
		err := execBriefly(ctx, db, s.Command)
		switch {
		case err != nil && s.Needed:
			return fmt.Errorf("%s: %w; the tables before this one have been handed over, start the setup again "+
				"when no backup, long query or automatic vacuum holds this table", s.Command, err)
		case err != nil:
			slog.Warn("a leftover of a map import keeps its owner", "statement", s.Command, "error", err)
		}
	}
	return nil
}

// Like the installation of the access rules, the handover waits only briefly
// for a table and tries it many times. An automatic vacuum of a large table
// gives way only after a second or more.
const (
	handoverAttempts   = 100
	handoverRetryDelay = 20 * time.Millisecond
)

// execBriefly runs one statement in a transaction with a short wait for locks
// and repeats it when it lost its place.
func execBriefly(ctx context.Context, db migrationDB, statement string) error {
	return retryAfterDeadlock(ctx, handoverAttempts, handoverRetryDelay, func() error {
		return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '200ms'"); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, statement)
			return err
		})
	})
}
