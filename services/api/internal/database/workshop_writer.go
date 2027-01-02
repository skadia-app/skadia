package database

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// WorkshopWriter derives journal entries for one account. Older endpoints
// own their transaction; tools borrow the transaction that owns their audit.
type WorkshopWriter struct {
	db     *DB
	owner  string
	tx     pgx.Tx
	review *WorkshopReview
}

func (db *DB) workshopWriter(owner string) *WorkshopWriter {
	return &WorkshopWriter{db: db, owner: owner}
}

// WorkshopWriterTx selects the write path under the workshop lock. A nil
// writer means this account still uses the older editor. The caller must
// roll back on error and retry the whole action on a transient conflict.
func (db *DB) WorkshopWriterTx(ctx context.Context, tx pgx.Tx, owner string) (*WorkshopWriter, error) {
	active, err := workshopActive(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	if !active {
		// The legacy guard rechecks takeover under its shared, nonblocking lock.
		return nil, RequireLegacyWorkshopTx(ctx, tx, owner)
	}
	return db.workshopWriterTx(ctx, tx, owner, nil)
}

func (db *DB) workshopWriterTx(ctx context.Context, tx pgx.Tx, owner string, review *WorkshopReview) (*WorkshopWriter, error) {
	if review == nil || !review.Preflight {
		if err := lockWorkshop(ctx, tx, owner); err != nil {
			return nil, err
		}
	}
	active, err := workshopActive(ctx, tx, owner)
	if err != nil || !active {
		return nil, err
	}
	return &WorkshopWriter{db: db, owner: owner, tx: tx, review: review}, nil
}

func (w *WorkshopWriter) instant() time.Time {
	if w.review != nil {
		return w.review.Submitted.UTC()
	}
	return time.Now().UTC()
}

func (w *WorkshopWriter) reader() Querier {
	if w.tx != nil {
		return w.tx
	}
	return w.db.Pool
}

func (w *WorkshopWriter) writeWorkshopChanges(ctx context.Context, changes []WorkshopChange, c workshopCommit) (WorkshopResult, error) {
	if w.tx == nil {
		return w.db.commitWorkshopCompatWith(ctx, w.owner, changes, c)
	}
	c.source, c.holdRevision, c.borrowed = WorkshopSourceAssistant, true, true
	c.review = w.review
	r := WorkshopRequest{RequestID: workshopRequestID(ctx, w.owner), Changes: changes}
	if w.review != nil && w.review.Preflight {
		return applyWorkshopTx(ctx, w.tx, w.owner, r, "", c)
	}
	return writeWorkshopTx(ctx, w.tx, w.owner, r, "", c)
}

// RetryWorkshop reports a database conflict that rolled back the attempt.
func RetryWorkshop(err error) bool { return isTransientPgError(err) }
