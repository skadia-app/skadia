package dbaccount

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestTransactionIdentity(t *testing.T) {
	pool, s := switchPool(t, Strict, 1, 1)
	db := pool.Config().ConnConfig.Database
	own := WithLink(Authenticated(t.Context(), a, true, true), digest)
	tx, err := pool.Begin(own)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	base := accountStamp(a)
	base.link, base.admin = digest, true
	purpose := stamp{role: roleSystem + "compare", path: "skadia_task, public, pg_temp"}
	check := func(ctx context.Context, want stamp) {
		t.Helper()
		if err := checkSession(ctx, tx, db, want); err != nil {
			t.Fatal(err)
		}
	}
	check(own, base)
	err = s.InSystem(own, tx, Compare, func(c context.Context) error {
		check(c, purpose)
		if _, err := tx.Exec(own, "SELECT 1"); !errors.Is(err, ErrIdentity) {
			t.Fatalf("outer context in nested scope: %v", err)
		}
		if err := s.InAccount(c, tx, a, func(inner context.Context) error {
			check(inner, accountStamp(a))
			return nil
		}); err != nil {
			return err
		}
		if err := s.InSystem(c, tx, Jobs, func(inner context.Context) error {
			check(inner, stamp{role: roleSystem + "jobs", path: "skadia_task, public, pg_temp"})
			return nil
		}); err != nil {
			return err
		}
		check(c, purpose)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check(own, base)
	early := errors.New("stop")
	interrupted, cancel := context.WithCancel(own)
	defer cancel()
	if err = s.InSystem(interrupted, tx, Compare, func(c context.Context) error {
		check(c, purpose)
		cancel()
		return early
	}); !errors.Is(err, early) {
		t.Fatal(err)
	}
	check(own, base)
	err = s.InSystem(own, tx, Compare, func(c context.Context) error {
		_, err := tx.Exec(c, "SELECT 1/0")
		return err
	})
	if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "22012" {
		t.Fatal(err)
	}
	check(own, base)
	err = s.InSystem(own, tx, Compare, func(c context.Context) error {
		_, _ = tx.Exec(c, "SELECT 1/0")
		return nil
	})
	if !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatalf("discarded statement error: %v", err)
	}
	check(own, base)
	func() {
		defer func() {
			if recover() != early {
				t.Error("panic did not propagate")
			}
		}()
		_ = s.InSystem(own, tx, Compare, func(c context.Context) error { check(c, purpose); panic(early) })
	}()
	check(own, base)
	if err = tx.Commit(own); err != nil {
		t.Fatal(err)
	}
	if err = checkSession(own, pool, db, base); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyTransaction(t *testing.T) {
	pool, s := switchPool(t, Strict, 1, 2)
	read := AsReadOnly(As(t.Context(), a))
	common := System(read, Common)
	writable, err := pool.Begin(common)
	if err != nil {
		t.Fatal(err)
	}
	defer writable.Rollback(t.Context())
	if err = s.InAccount(common, writable, a, func(context.Context) error { return nil }); !errors.Is(err, ErrInvalid) {
		t.Fatalf("read-only target in writable transaction: %v", err)
	}
	if err = writable.Rollback(common); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(read)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err = s.InSystem(t.Context(), tx, Upkeep, func(context.Context) error {
		t.Fatal("read restriction lost in an unmarked context")
		return nil
	}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestTransactionSettings(t *testing.T) {
	ctx := As(t.Context(), a)
	pool, s := switchPool(t, Strict, 1, 5)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, key := range []string{"role", "app.admin", "app.link_token_hash", "search_path", "app.current_user_id"} {
		t.Run(key, func(t *testing.T) {
			if err := s.SetLocal(ctx, tx, key, b); err == nil {
				t.Errorf("%s allowed", key)
			}
		})
	}
	if err = s.SetLocal(ctx, tx, "app.current_user_id", strings.ToUpper(a)); err != nil {
		t.Fatal(err)
	}
	const value = "value 'with quotes'"
	const key = "skadia.reverted_fusion"
	if err = s.SetLocal(ctx, tx, key, value); err != nil {
		t.Fatal(err)
	}
	var got string
	if err = tx.QueryRow(ctx, "SELECT current_setting($1)", key).Scan(&got); err != nil || got != value {
		t.Fatalf("local value %q: %v", got, err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, "SELECT current_setting($1)", key).Scan(&got); err != nil || got != "" {
		t.Fatalf("after commit %q: %v", got, err)
	}
}

func TestOffTransaction(t *testing.T) {
	pool, s := switchPool(t, Off, 1, 0)
	ctx := As(t.Context(), a)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	err = s.InSystem(ctx, tx, Compare, func(c context.Context) error {
		if _, ok := Viewer(c); ok {
			t.Error("purpose retained viewer")
		}
		return s.InAccount(c, tx, a, func(inner context.Context) error {
			if id, ok := Viewer(inner); !ok || id != a {
				t.Error("missing viewer")
			}
			return s.SetLocal(inner, tx, "app.current_user_id", a)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err = tx.QueryRow(ctx, "SELECT current_setting('app.current_user_id')").Scan(&id); err != nil || id != a {
		t.Fatalf("account %q: %v", id, err)
	}
	if !errors.Is(s.SetLocal(ctx, tx, "role", "none"), ErrInvalid) {
		t.Error("role allowed")
	}
	for key, value := range map[string]string{"work_mem": "4MB", "timescaledb.max_tuples_decompressed_per_dml_transaction": "0", "app.sql_agent_areas": "sample", "skadia.worker_id": "sample"} {
		t.Run(key, func(t *testing.T) {
			if err := s.SetLocal(ctx, tx, key, value); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUntrackedTransaction(t *testing.T) {
	pool, _ := switchPool(t, Off, 1, 0)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	s := NewSwitch(Strict)
	unexpected := func(context.Context) error { t.Fatal("entered untracked transaction"); return nil }
	if err = s.InSystem(ctx, tx, Compare, unexpected); !errors.Is(err, ErrMissing) {
		t.Fatalf("purpose: %v", err)
	}
	if err = s.InAccount(As(ctx, a), tx, b, unexpected); !errors.Is(err, ErrIdentity) {
		t.Fatalf("account: %v", err)
	}
	if err = s.SetLocal(As(ctx, a), tx, "app.current_user_id", b); !errors.Is(err, ErrIdentity) {
		t.Fatalf("setting: %v", err)
	}
	if s.Reports() != 3 {
		t.Fatal(s.ReportCounts())
	}
}

func TestReportUnmarkedTransaction(t *testing.T) {
	pool, s := switchPool(t, Report, 1, 1)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = s.SetLocal(ctx, tx, "app.current_user_id", a); err != nil {
		t.Fatal(err)
	}
	if err = s.InAccount(ctx, tx, a, func(c context.Context) error {
		return checkSession(c, tx, pool.Config().ConnConfig.Database, accountStamp(a))
	}); err != nil {
		t.Fatal(err)
	}
	var restored bool
	if err = tx.QueryRow(ctx, "SELECT current_user=session_user AND current_setting('app.current_user_id')=$1", a).Scan(&restored); err != nil || !restored {
		t.Fatalf("restore: %v, %v", restored, err)
	}
}

func TestReportManualScope(t *testing.T) {
	pool, s := switchPool(t, Report, 1, 1)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	db := pool.Config().ConnConfig.Database
	original := WithLink(Authenticated(ctx, a, true, true), digest)
	if err = s.bind(ctx, tx.Conn(), wanted(original), true); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "SET LOCAL search_path=public, pg_temp"); err != nil {
		t.Fatal(err)
	}
	if err = s.InSystem(ctx, tx, Compare, func(c context.Context) error {
		return checkSession(c, tx, db, stamp{role: roleSystem + "compare", path: "skadia_task, public, pg_temp"})
	}); err != nil {
		t.Fatal(err)
	}
	before := accountStamp(a)
	before.admin, before.link, before.path = true, digest, "public, pg_temp"
	if err = checkSession(ctx, tx, db, before); err != nil {
		t.Fatal(err)
	}
}

func TestReportUntrackedSettings(t *testing.T) {
	pool, _ := switchPool(t, Off, 1, 0)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	s := NewSwitch(Report)
	if err = s.SetLocal(ctx, tx, "lock_timeout", "1s"); err != nil {
		t.Fatal(err)
	}
	if err = s.InSystem(ctx, tx, Compare, func(c context.Context) error {
		return checkSession(c, tx, pool.Config().ConnConfig.Database, stamp{role: roleSystem + "compare", path: "skadia_task, public, pg_temp"})
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.SetLocal(As(ctx, a), tx, "lock_timeout", "1s"); !errors.Is(err, ErrIdentity) {
		t.Fatal(err)
	}
	if s.ReportCounts()["unbound connection"] != 2 || s.Reports() != 3 {
		t.Fatal(s.ReportCounts())
	}
}

func TestSettingErrors(t *testing.T) {
	pool, s := switchPool(t, Strict, 1, 0)
	ctx := AsGuest(t.Context())
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = s.SetLocal(ctx, tx, "unknown", ""); err == nil || Refused(err) {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "SELECT 1/0"); err == nil {
		t.Fatal("expected query error")
	}
	if err = s.SetLocal(ctx, tx, "lock_timeout", "1s"); !errors.Is(err, pgx.ErrTxCommitRollback) {
		t.Fatal(err)
	}
}

func TestOnSystem(t *testing.T) {
	pool, _ := switchPool(t, Strict, 1, 0)
	db := pool.Config().ConnConfig.Database
	own := As(t.Context(), a)
	purpose := stamp{role: roleSystem + "compare", path: "skadia_task, public, pg_temp"}
	if err := OnSystem(own, pool, Compare, func(c context.Context) error {
		return checkSession(c, pool, db, purpose)
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(own)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := OnSystem(own, tx, Compare, func(c context.Context) error {
		return checkSession(c, tx, db, purpose)
	}); err != nil {
		t.Fatal(err)
	}
	// The rest of the transaction is the work of the account again.
	if err := checkSession(own, tx, db, accountStamp(a)); err != nil {
		t.Fatal(err)
	}
}
