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
	return db.withRequestTxOptions(ctx, userID, pgx.TxOptions{}, "", fn)
}

// requestReadSnapshot makes all statements of a request transaction read the
// same state of the database and refuses writes. Readers with an activity
// scope pass it to their own entry point.
var requestReadSnapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// withRequestReadSnapshot is withRequestTx for a response that reads with
// several statements: they share one read-only snapshot (requestReadSnapshot).
func (db *DB) withRequestReadSnapshot(ctx context.Context, userID string, fn func(pgx.Tx, string) error) error {
	return db.withRequestTxOptions(ctx, userID, requestReadSnapshot, "", fn)
}

// requestActivityScope selects a fixed read surface, not caller-supplied SQL.
type requestActivityScope struct {
	detailID        string
	measurementID   string
	measurementMode string
}

func (db *DB) withRequestTxOptions(ctx context.Context, userID string, opts pgx.TxOptions, activityDetailID string, fn func(pgx.Tx, string) error) error {
	return db.withRequestActivityScope(ctx, db.Pool, userID, opts, requestActivityScope{detailID: activityDetailID}, fn)
}

// requestConn begins the transaction of a request: the pool, or a connection
// that the caller holds for more than this transaction.
type requestConn interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func (db *DB) withRequestActivityScope(ctx context.Context, on requestConn, userID string, opts pgx.TxOptions, scope requestActivityScope, fn func(pgx.Tx, string) error) error {
	if scope.detailID != "" && scope.measurementID != "" {
		return fmt.Errorf("request transaction must select only one activity read scope")
	}
	account, err := uuid.Parse(userID)
	accountID := account.String()
	if err != nil || account == uuid.Nil || !strings.EqualFold(userID, accountID) {
		return fmt.Errorf("request account must be a nonzero canonical UUID")
	}
	return pgx.BeginTxFunc(ctx, on, opts, func(tx pgx.Tx) error {
		bound, err := db.Accounts.AccountBound(ctx, tx, accountID)
		if err != nil {
			return err
		}
		if bound {
			if err := scope.bind(ctx, db, tx); err != nil {
				return err
			}
			return fn(tx, accountID)
		}
		// Bind under the login before switching roles: the request role need not
		// have permission to call set_config.
		bind := "SELECT pg_catalog.set_config('app.current_user_id', $1, true)"
		args := []any{accountID}
		if scope.detailID != "" {
			// Use the same UUID type as the subsequent parent check, then store
			// its canonical form for the detail view's transaction-local scope.
			bind += ", pg_catalog.set_config('skadia.activity_detail_id', $2::uuid::text, true)"
			args = append(args, scope.detailID)
		}
		if scope.measurementID != "" {
			// The UUID codec is the same as the parent lookup. Bind its
			// canonical database representation, not an arbitrary source list.
			bind += ", pg_catalog.set_config('skadia.activity_measurement_id', $2::uuid::text, true)"
			bind += ", pg_catalog.set_config('skadia.activity_measurement_mode', $3, true)"
			args = append(args, scope.measurementID, scope.measurementMode)
		}
		if _, err := tx.Exec(ctx, bind, args...); err != nil {
			return fmt.Errorf("bind local request settings: %w", err)
		}
		role := dbrole.ForDatabase(dbrole.Request, tx.Conn().Config().Database)
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("set local request role: %w", err)
		}
		return fn(tx, accountID)
	})
}

func (scope requestActivityScope) bind(ctx context.Context, db *DB, tx pgx.Tx) error {
	for _, setting := range []struct{ name, value string }{
		{"skadia.activity_detail_id", scope.detailID},
		{"skadia.activity_measurement_id", scope.measurementID},
		{"skadia.activity_measurement_mode", scope.measurementMode},
	} {
		if setting.value == "" {
			continue
		}
		value := setting.value
		if setting.name != "skadia.activity_measurement_mode" {
			id, err := uuid.Parse(value)
			if err != nil {
				return err
			}
			value = id.String()
		}
		if err := db.Accounts.SetLocal(ctx, tx, setting.name, value); err != nil {
			return err
		}
	}
	return nil
}
