package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestWithRequestTxRejectsInvalidAccountBeforeOpeningTransaction(t *testing.T) {
	const id = "a0b1c2d3-e4f5-489a-bcde-123456789abc"
	for _, userID := range []string{
		"", " ", "not-a-uuid", uuid.Nil.String(),
		"x" + id + "y", "{" + id + "}", "urn:uuid:" + id, strings.ReplaceAll(id, "-", ""),
	} {
		t.Run(userID, func(t *testing.T) {
			// No pool: validation must precede any database access.
			db := &DB{}
			err := db.withRequestTx(t.Context(), userID, func(pgx.Tx, string) error {
				t.Fatal("callback ran for an invalid account")
				return nil
			})
			if err == nil {
				t.Fatal("invalid account accepted")
			}
		})
	}
}

type requestTxState struct {
	role, account string
	pid           int
}

func readRequestTxState(ctx context.Context, q rowQuerier) (requestTxState, error) {
	var state requestTxState
	err := q.QueryRow(ctx, `SELECT current_user, COALESCE(current_setting('app.current_user_id', true), ''), pg_backend_pid()`).Scan(&state.role, &state.account, &state.pid)
	return state, err
}

func newRequestTxTestPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestWithRequestTxUsesInstallationRoleAndReusesConnection(t *testing.T) {
	pool := newRequestTxTestPool(t, 1)
	db := &DB{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	baseline, err := readRequestTxState(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	callbackError := errors.New("synthetic callback failure")
	const first = "a0b1c2d3-e4f5-489a-bcde-123456789abc"
	second := uuid.NewString()
	for _, tc := range []struct {
		name        string
		account     string
		callbackErr error
		sqlError    bool
	}{
		{"first commit", first, nil, false},
		{"second account callback rollback", second, callbackError, false},
		{"second account SQL rollback", second, nil, true},
		{"second account commit", second, nil, false},
		{"first account uppercase", strings.ToUpper(first), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := db.withRequestTx(ctx, tc.account, func(tx pgx.Tx, accountID string) error {
				got, err := readRequestTxState(ctx, tx)
				if err != nil {
					return err
				}
				want := requestTxState{role: role, account: strings.ToLower(tc.account), pid: baseline.pid}
				if got != want || accountID != want.account {
					t.Errorf("bound state = %+v, callback account = %q; want %+v", got, accountID, want)
				}
				if tc.sqlError {
					_, err = tx.Exec(ctx, "SELECT 1/0")
					return err
				}
				return tc.callbackErr
			})
			if tc.sqlError {
				pgErr, ok := errors.AsType[*pgconn.PgError](err)
				if !ok || pgErr.Code != "22012" {
					t.Fatalf("withRequestTx error = %v, want division_by_zero", err)
				}
			} else if !errors.Is(err, tc.callbackErr) {
				t.Fatalf("withRequestTx error = %v, want %v", err, tc.callbackErr)
			}
			got, err := readRequestTxState(ctx, pool)
			if err != nil || got != baseline {
				t.Fatalf("reused connection = %+v, %v; want %+v", got, err, baseline)
			}
		})
	}
}

func TestWithRequestTxCleansUpAfterCallbackCancellation(t *testing.T) {
	pool := newRequestTxTestPool(t, 1)
	db := &DB{Pool: pool}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	baseline, err := readRequestTxState(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	first, second := uuid.NewString(), uuid.NewString()
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	err = db.withRequestTx(requestCtx, first, func(tx pgx.Tx, accountID string) error {
		got, err := readRequestTxState(requestCtx, tx)
		if err != nil {
			return err
		}
		if got.role != role || got.account != first || accountID != first {
			t.Fatalf("state before cancellation = %+v, callback account = %q; want %q/%q", got, accountID, role, first)
		}
		cancel()
		_, err = tx.Exec(requestCtx, "SELECT 1")
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transaction error = %v", err)
	}
	// Rollback with a canceled context may cause pgx to replace the connection.
	got, err := readRequestTxState(ctx, pool)
	if err != nil || got.role != baseline.role || got.account != baseline.account {
		t.Fatalf("connection after cancellation = %+v, %v; want login state %+v", got, err, baseline)
	}
	err = db.withRequestTx(ctx, second, func(tx pgx.Tx, accountID string) error {
		state, err := readRequestTxState(ctx, tx)
		if err != nil {
			return err
		}
		if state.role != role || state.account != second || accountID != second {
			t.Fatalf("next transaction = %+v, callback account = %q; want %q/%q", state, accountID, role, second)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWithRequestTxKeepsOverlappingAccountBindingsSeparate(t *testing.T) {
	pool := newRequestTxTestPool(t, 2)
	db := &DB{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	observed := make(chan requestTxState, 2)
	completed := make(chan error, 2)
	release := make(chan struct{})
	for _, userID := range []string{uuid.NewString(), uuid.NewString()} {
		workers.Go(func() {
			completed <- db.withRequestTx(ctx, userID, func(tx pgx.Tx, accountID string) error {
				state, err := readRequestTxState(ctx, tx)
				if err != nil {
					return err
				}
				if state.role != role || state.account != userID || accountID != userID {
					t.Errorf("overlapping transaction = %+v, callback account = %q; want %q/%q", state, accountID, role, userID)
				}
				observed <- state
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		})
	}
	var states [2]requestTxState
	for i := range states {
		select {
		case states[i] = <-observed:
		case err := <-completed:
			t.Fatalf("transaction ended before both bindings were observed: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if states[0].pid == states[1].pid || states[0].account == states[1].account {
		t.Fatalf("overlapping transactions not separated: %+v", states)
	}
	close(release)
	for range states {
		select {
		case err := <-completed:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestWithRequestTxRejectsLoginWithoutRequestRole(t *testing.T) {
	pool := testdb.OpenReadonly(t)
	db := &DB{Pool: pool}
	err := db.withRequestTx(t.Context(), uuid.NewString(), func(pgx.Tx, string) error {
		t.Fatal("callback ran after a denied role switch")
		return nil
	})
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "42501" {
		t.Fatalf("role switch error = %v, want insufficient_privilege", err)
	}
}

// A read snapshot keeps one view of the database for all its statements. The
// plain request transaction is the control: its second statement sees the
// transaction another session committed in between.
func TestWithRequestReadSnapshotKeepsOneReadOnlyAccountSnapshot(t *testing.T) {
	pool := newRequestTxTestPool(t, 2)
	db := &DB{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	role := dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)
	account := uuid.NewString()

	type txState struct {
		requestTxState
		isolation, readOnly string
	}
	sameAfterForeignCommit := func(tx pgx.Tx, accountID string) (txState, bool, error) {
		var state txState
		var before, after string
		err := tx.QueryRow(ctx, `
			SELECT current_user, COALESCE(current_setting('app.current_user_id', true), ''),
			       current_setting('transaction_isolation'), current_setting('transaction_read_only'),
			       pg_current_snapshot()::text`).Scan(&state.role, &state.account, &state.isolation, &state.readOnly, &before)
		if err != nil {
			return state, false, err
		}
		if accountID != state.account {
			t.Errorf("callback account = %q, bound account = %q", accountID, state.account)
		}
		// Another session assigns and commits a transaction id.
		if _, err := pool.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
			return state, false, err
		}
		err = tx.QueryRow(ctx, `SELECT pg_current_snapshot()::text`).Scan(&after)
		return state, before == after, err
	}

	var got txState
	var same bool
	err := db.withRequestReadSnapshot(ctx, account, func(tx pgx.Tx, accountID string) (err error) {
		got, same, err = sameAfterForeignCommit(tx, accountID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := txState{requestTxState{role: role, account: account}, "repeatable read", "on"}
	if got != want || !same {
		t.Fatalf("read snapshot = %+v, same snapshot after a foreign commit = %v; want %+v, true", got, same, want)
	}

	err = db.withRequestTx(ctx, account, func(tx pgx.Tx, accountID string) (err error) {
		got, same, err = sameAfterForeignCommit(tx, accountID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.isolation != "read committed" || got.readOnly != "off" || same {
		t.Fatalf("control transaction = %+v, same snapshot = %v; want read committed, writable, a new snapshot", got, same)
	}

	// The connection is reusable and unbound afterwards.
	after, err := readRequestTxState(ctx, pool)
	if err != nil || after.role == role || after.account != "" {
		t.Fatalf("connection after the snapshot = %+v, %v; want the login role without an account", after, err)
	}
}

func TestWithRequestReadSnapshotRejectsInvalidAccountBeforeOpeningTransaction(t *testing.T) {
	// No pool: validation must precede any database access.
	db := &DB{}
	err := db.withRequestReadSnapshot(t.Context(), uuid.Nil.String(), func(pgx.Tx, string) error {
		t.Fatal("callback ran for an invalid account")
		return nil
	})
	if err == nil {
		t.Fatal("invalid account accepted")
	}
}
