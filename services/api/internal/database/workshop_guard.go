package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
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

// workshopActive reports whether owner keeps its equipment in the workshop,
// in the snapshot of q.
func workshopActive(ctx context.Context, q dbQueryer, owner string) (active bool, err error) {
	if err = q.QueryRow(ctx, `SELECT `+workshopActiveSQL("$1"), owner).Scan(&active); err != nil {
		err = fmt.Errorf("read workshop state: %w", err)
	}
	return active, err
}

// workshopLockKeySQL is the advisory lock key of the account $1. The lock
// also covers an account that has no workshop row yet.
const workshopLockKeySQL = `hashtextextended('workshop:' || $1::uuid::text,0)`

// lockWorkshop waits for the exclusive workshop lock of owner. Callers that
// already hold rows a workshop writer may need use tryLockWorkshop.
func lockWorkshop(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+workshopLockKeySQL+`)`, owner); err != nil {
		return fmt.Errorf("lock workshop: %w", err)
	}
	return nil
}

// tryLockWorkshop takes the exclusive lock without waiting.
func tryLockWorkshop(ctx context.Context, tx pgx.Tx, owner string) (locked bool, err error) {
	err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+workshopLockKeySQL+`)`, owner).Scan(&locked)
	return locked, err
}

// shareWorkshop waits for the shared side of the lock: tx runs next to other
// writers of the older records, but not during a workshop change. Like
// lockWorkshop, it comes before any row lock.
func shareWorkshop(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(`+workshopLockKeySQL+`)`, owner); err != nil {
		return fmt.Errorf("share workshop lock: %w", err)
	}
	return nil
}

// tryShareWorkshop takes the shared side of the lock without waiting: no
// workshop writer runs until the transaction ends.
func tryShareWorkshop(ctx context.Context, tx pgx.Tx, owner string) (locked bool, err error) {
	err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared(`+workshopLockKeySQL+`)`, owner).Scan(&locked)
	return locked, err
}

// lockWorkshopInventory locks the equipment and parts of owner.
func lockWorkshopInventory(ctx context.Context, tx pgx.Tx, owner string) error {
	for _, table := range []string{"gear", "gear_components"} {
		if _, err := tx.Exec(ctx, `SELECT id FROM `+table+` WHERE user_id=$1 ORDER BY id FOR UPDATE`, owner); err != nil {
			return fmt.Errorf("lock %s: %w", table, err)
		}
	}
	return nil
}

// Once we hold the revision until the end of the transaction, writers of
// the source data wait at the end of their transaction. One of them may hold
// a row tx still needs. tx gives up before the server looks for deadlocks
// (deadlock_timeout, one second by default), so that it is never the other
// writer that fails.
func limitWorkshopWait(ctx context.Context, tx pgx.Tx) error {
	if err := dbaccount.SetLocal(ctx, tx, "lock_timeout", "500ms"); err != nil {
		return fmt.Errorf("limit lock waits: %w", err)
	}
	return nil
}

// Borrowed transactions already hold the audit record. Bound their wait
// on the revision too. Independent writers keep their usual queue position.
func holdWorkshopRevision(ctx context.Context, tx pgx.Tx, owner string, borrowed bool) error {
	if borrowed {
		if err := limitWorkshopWait(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT FROM workshop_accounts WHERE user_id=$1 FOR NO KEY UPDATE`, owner); err != nil {
		return fmt.Errorf("lock workshop account: %w", err)
	}
	if !borrowed {
		return limitWorkshopWait(ctx, tx)
	}
	return nil
}

// ensureWorkshopAccount creates the account row. From then on every change
// of the source data raises the revision, so a snapshot taken afterwards
// can be checked for changes, also for an owner without any parts.
func ensureWorkshopAccount(ctx context.Context, tx pgx.Tx, owner string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO workshop_accounts(user_id) VALUES($1) ON CONFLICT DO NOTHING`, owner); err != nil {
		return fmt.Errorf("create workshop account: %w", err)
	}
	return nil
}

// advanceWorkshopAccount stores what the account row takes from a changed
// history, the takeover time and the time zone, and returns the new
// revision. A history without a zone keeps the stored one.
func advanceWorkshopAccount(ctx context.Context, tx pgx.Tx, owner string, p workshop.Projection) (revision string, err error) {
	var takenOver *time.Time
	if p.Legacy != nil {
		takenOver = &p.Legacy.At
	}
	if dbaccount.AgentBound(tx) {
		// A statement of the assistant names the time zone only. The
		// database raises the revision, and the takeover time has to be
		// the stored one already.
		err = tx.QueryRow(ctx, `UPDATE workshop_accounts SET zone=coalesce(nullif($2,''),zone)
 WHERE user_id=$1 AND taken_over_at IS NOT DISTINCT FROM $3 RETURNING revision::text`, owner, p.Zone, takenOver).Scan(&revision)
	} else {
		err = tx.QueryRow(ctx, `UPDATE workshop_accounts SET zone=coalesce(nullif($2,''),zone), taken_over_at=$3, revision=revision+1
 WHERE user_id=$1 RETURNING revision::text`, owner, p.Zone, takenOver).Scan(&revision)
	}
	if err != nil {
		return "", fmt.Errorf("advance workshop account: %w", err)
	}
	return revision, nil
}

// ownWorkshopProjection lets tx write the equipment, parts and records of an
// account kept in the workshop until it ends.
func ownWorkshopProjection(ctx context.Context, tx pgx.Tx, owner string) error {
	if err := dbaccount.SetLocal(ctx, tx, "skadia.workshop_projection_owner", owner); err != nil {
		return fmt.Errorf("own workshop projection: %w", err)
	}
	return nil
}

// publish makes p the current history of the account: the stored equipment
// and parts follow it and the account row takes its takeover, time zone and
// next revision. Every writer of a history ends here, holding the workshop
// lock, the inventory locks and the projection.
func (s *workshopSnapshot) publish(ctx context.Context, tx pgx.Tx, p workshop.Projection) (revision string, err error) {
	if err := s.follow(ctx, tx, p); err != nil {
		return "", err
	}
	// Flush pending invalidations of the projection before the revision
	// that every later preview is compared with.
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS workshop_flush_revisions IMMEDIATE`); err != nil {
		return "", fmt.Errorf("flush workshop revisions: %w", err)
	}
	return advanceWorkshopAccount(ctx, tx, s.owner, p)
}

// follow makes the stored equipment and parts follow p. A history that keeps
// the account in the workshop must know all of its equipment. An item it
// does not know has no state, and every later update of its usage or
// activities would be refused.
func (s *workshopSnapshot) follow(ctx context.Context, tx pgx.Tx, p workshop.Projection) error {
	if p.Legacy != nil {
		for _, item := range s.items {
			if workshop.Confirmed(item.Review) && p.Identities[item.Target] == nil {
				return &WorkshopInvalidError{Condition: WorkshopInvalidHistory, Details: s.itemDetails(item.Target),
					cause: fmt.Errorf("%w: %s %s", errWorkshopUncovered, item.Target.Kind, item.Target.ID)}
			}
		}
	}
	return s.projectCurrent(ctx, tx, p, nil)
}

var errWorkshopUncovered = errors.New("equipment missing from the workshop history")

// withWorkshopPreview runs plan on a read-only snapshot whose revision a
// later commit can compare. The preview of a request and the evaluation of
// the automatic takeover read through it.
func (db *DB) withWorkshopPreview(ctx context.Context, owner string, plan func(tx pgx.Tx, s *workshopSnapshot) error) error {
	if err := db.WithUserTx(ctx, owner, func(tx pgx.Tx) error {
		if !db.Accounts.Enabled() {
			return ensureWorkshopAccount(ctx, tx, owner)
		}
		var readOnly bool
		if err := tx.QueryRow(ctx, "SELECT current_setting('transaction_read_only')::boolean").Scan(&readOnly); err != nil {
			return err
		}
		if readOnly {
			var exists bool
			return tx.QueryRow(ctx, "SELECT true FROM workshop_accounts WHERE user_id=$1", owner).Scan(&exists)
		}
		return ensureWorkshopAccount(ctx, tx, owner)
	}); err != nil {
		return err
	}
	tx, err := db.workshopTx(ctx, owner, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	s, err := loadWorkshopSnapshot(ctx, tx, owner)
	if err != nil {
		return err
	}
	if err := plan(tx, s); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var ErrWorkshopPreviewRequired = errors.New("workshop_preview_required")

// IsWorkshopPreviewRequired recognizes both preflight conflicts and rejected
// writes, including wrapped errors from legacy methods and assistant tools.
func IsWorkshopPreviewRequired(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return errors.Is(err, ErrWorkshopPreviewRequired) || ok && pgErr.Code == "SK409"
}

// IsWorkshopBusy recognizes a legacy write refused only because another
// writer holds the account's workshop lock. Retrying later succeeds.
func IsWorkshopBusy(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return errors.Is(err, ErrWorkshopBusy) || ok && pgErr.Code == "SK423"
}

// RequireLegacyWorkshopTx rejects ambiguous operations even if a particular
// payload happens to change no guarded columns (e.g. a full component list).
func RequireLegacyWorkshopTx(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `SELECT workshop_require_legacy($1)`, userID)
	if IsWorkshopPreviewRequired(err) {
		return ErrWorkshopPreviewRequired
	}
	if IsWorkshopBusy(err) {
		return ErrWorkshopBusy
	}
	return err
}
