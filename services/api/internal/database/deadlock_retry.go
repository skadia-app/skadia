package database

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// beginWithDeadlockRetry runs fn in a transaction and repeats it up to
// attempts times when PostgreSQL aborts a transaction with a deadlock.
func (db *DB) beginWithDeadlockRetry(ctx context.Context, opts pgx.TxOptions, attempts int, fn func(pgx.Tx) error) error {
	if attempts < 1 {
		attempts = 1
	}
	var err error
	for attempt := range attempts {
		if attempt > 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		err = pgx.BeginTxFunc(ctx, db.Pool, opts, fn)
		if !IsDeadlock(err) {
			return err
		}
	}
	return err
}
