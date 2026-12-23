package handler

// fusion_merge_mock_test.go — mockTx wraps a real pgx.Tx and injects an error
// when the Exec SQL matches a caller-supplied predicate.  Used by
// TestCopyRelatedTablesUnionPartialFailureRollsBack to simulate a mid-union DB
// failure without any schema manipulation.
//
// Design rationale: this is an integration test that needs real DB behaviour for
// all steps BEFORE the injected failure (advisory lock, stream writes, etc.), and
// only fakes the first Exec inside copyRelatedTablesUnion.  A thin mockTx wrapper
// that embeds the real pgx.Tx and intercepts only the matching Exec call is
// therefore sufficient.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// mockTx wraps a real pgx.Tx. The first statement for which shouldFail returns
// true fails with injectedErr instead of reaching the database. Without an
// injectedErr a failing statement runs in its place, so the transaction or
// savepoint is really aborted and refuses every further statement. The mock
// then stays "tripped" and forwards all later statements, unless repeat is
// set. Savepoints opened with Begin are covered as well.
type mockTx struct {
	pgx.Tx                            // embed real tx — delegates all non-overridden methods
	shouldFail  func(sql string) bool // returns true when this statement should fail
	tripped     atomic.Bool           // true after the first failure has been injected
	injectedErr error                 // error to inject when shouldFail fires
	repeat      bool                  // fail every matching statement
}

// inject returns the error of a statement on tx that has to fail, else nil.
func (m *mockTx) inject(ctx context.Context, tx pgx.Tx, sql string) error {
	if (m.tripped.Load() && !m.repeat) || m.shouldFail == nil || !m.shouldFail(sql) {
		return nil
	}
	m.tripped.Store(true)
	if m.injectedErr != nil {
		return m.injectedErr
	}
	_, err := tx.Exec(ctx, `SELECT 1 / 0`)
	return err
}

// A pool query cannot distinguish a rollback from an open transaction.
// Roll back a leaked transaction before reporting it so cleanup can proceed.
func (m *mockTx) requireClosed(t *testing.T) {
	t.Helper()
	if m.Tx == nil {
		t.Fatal("handler did not start a transaction")
	}
	if err := m.Rollback(t.Context()); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("expected transaction to be closed on handler return, rollback returned %v", err)
	}
}

func (m *mockTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return mockSavepoint{m.Tx, m}.Exec(ctx, sql, args...)
}

func (m *mockTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return mockSavepoint{m.Tx, m}.Query(ctx, sql, args...)
}

func (m *mockTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return mockSavepoint{m.Tx, m}.QueryRow(ctx, sql, args...)
}

func (m *mockTx) Begin(ctx context.Context) (pgx.Tx, error) {
	return mockSavepoint{m.Tx, m}.Begin(ctx)
}

// mockSavepoint is a transaction level whose statements fail as mock decides.
type mockSavepoint struct {
	pgx.Tx
	mock *mockTx
}

func (s mockSavepoint) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := s.mock.inject(ctx, s.Tx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return s.Tx.Exec(ctx, sql, args...)
}

func (s mockSavepoint) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := s.mock.inject(ctx, s.Tx, sql); err != nil {
		return nil, err
	}
	return s.Tx.Query(ctx, sql, args...)
}

func (s mockSavepoint) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := s.mock.inject(ctx, s.Tx, sql); err != nil {
		return mockErrRow{err}
	}
	return s.Tx.QueryRow(ctx, sql, args...)
}

func (s mockSavepoint) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := s.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return mockSavepoint{sp, s.mock}, nil
}

type mockErrRow struct{ err error }

func (r mockErrRow) Scan(...any) error { return r.err }

// sqlContains is a helper predicate for mockTx.shouldFail: returns true when the
// SQL statement contains any of the given substrings (case-insensitive).
func sqlContains(substrings ...string) func(sql string) bool {
	return func(sql string) bool {
		lower := strings.ToLower(sql)
		for _, s := range substrings {
			if strings.Contains(lower, strings.ToLower(s)) {
				return true
			}
		}
		return false
	}
}
