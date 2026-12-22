package database

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestOptionalActivityMeasurementRead(t *testing.T) {
	pool := testdb.Open(t)
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Errorf("rollback fixture transaction: %v", err)
			}
		})
		return tx
	}
	assertSQLState := func(t *testing.T, err error, code string) {
		t.Helper()
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Fatalf("error = %v, want SQLSTATE %s", err, code)
		}
	}

	t.Run("success_and_recoverable_sql_error", func(t *testing.T) {
		tx := begin(t)
		var value int
		readErr, txErr := optionalActivityMeasurementRead(t.Context(), tx, func(sp pgx.Tx) error {
			return sp.QueryRow(t.Context(), "SELECT 21").Scan(&value)
		})
		if value != 21 || readErr != nil || txErr != nil {
			t.Fatalf("optional success: value=%d readErr=%v txErr=%v", value, readErr, txErr)
		}
		readErr, txErr = optionalActivityMeasurementRead(t.Context(), tx, func(sp pgx.Tx) error {
			_, err := sp.Exec(t.Context(), "SELECT 1 / 0")
			return err
		})
		if txErr != nil {
			t.Fatalf("recoverable SQL error was routed as transaction error: %v", txErr)
		}
		assertSQLState(t, readErr, "22012")
		// Run the follow-up on the same outer transaction, not on the pool.
		if err := tx.QueryRow(t.Context(), "SELECT 42").Scan(&value); err != nil || value != 42 {
			t.Fatalf("outer transaction after optional failure: value=%d err=%v", value, err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit after clean savepoint rollback: %v", err)
		}
	})

	t.Run("already_failed_transaction", func(t *testing.T) {
		tx := begin(t)
		_, err := tx.Exec(t.Context(), "SELECT 1 / 0")
		assertSQLState(t, err, "22012")
		readErr, txErr := optionalActivityMeasurementRead(t.Context(), tx, func(pgx.Tx) error {
			t.Fatal("optional read started on an aborted outer transaction")
			return nil
		})
		if readErr != nil {
			t.Fatalf("aborted transaction was downgraded to leaf error: %v", readErr)
		}
		assertSQLState(t, txErr, "25P02")
	})

	t.Run("canceled_request_cannot_roll_back_savepoint", func(t *testing.T) {
		tx := begin(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		readErr, txErr := optionalActivityMeasurementRead(ctx, tx, func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, "SELECT 1 / 0")
			assertSQLState(t, err, "22012")
			cancel()
			return err
		})
		if readErr != nil || !errors.Is(txErr, context.Canceled) {
			t.Fatalf("failed savepoint rollback: readErr=%v txErr=%v, want fatal cancellation", readErr, txErr)
		}
		assertSQLState(t, txErr, "22012") // The original leaf error is retained as well.
	})

	for _, tc := range []struct {
		name string
		err  error
	}{{"canceled_leaf_context", context.Canceled}, {"leaf_deadline", context.DeadlineExceeded}} {
		t.Run(tc.name, func(t *testing.T) {
			tx := begin(t)
			// The outer context stays alive, so the rollback itself succeeds.
			readErr, txErr := optionalActivityMeasurementRead(t.Context(), tx, func(pgx.Tx) error {
				return fmt.Errorf("optional query: %w", tc.err)
			})
			if readErr != nil || !errors.Is(txErr, tc.err) {
				t.Fatalf("leaf cancellation: readErr=%v txErr=%v, want fatal %v", readErr, txErr, tc.err)
			}
		})
	}
}
