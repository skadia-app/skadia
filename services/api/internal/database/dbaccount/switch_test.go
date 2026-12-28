package dbaccount

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func switchPool(t *testing.T, mode Mode, size int32, reports uint64) (*pgxpool.Pool, *Switch) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = size
	s := NewSwitch(mode)
	if err = s.Install(cfg); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if got := s.Reports(); got != reports {
			t.Errorf("got %d reports, want %d", got, reports)
		}
	})
	return pool, s
}

type rower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}
type stamp struct {
	role, account, link string
	admin, read         bool
	path                string
}

func accountStamp(id string) stamp {
	return stamp{role: roleAccount, account: id, path: "skadia_account, public, pg_temp"}
}

func checkSession(ctx context.Context, q rower, db string, want stamp) error {
	const query = `SELECT current_user::text, current_setting('app.current_user_id'),
 current_setting('app.link_token_hash'), current_setting('app.admin')::boolean,
 current_setting('transaction_read_only')::boolean,current_setting('search_path')`
	var got stamp
	if err := q.QueryRow(ctx, query).Scan(&got.role, &got.account, &got.link, &got.admin, &got.read, &got.path); err != nil {
		return err
	}
	want.role = dbrole.ForDatabase(want.role, db)
	if got != want {
		return fmt.Errorf("session %+v, want %+v", got, want)
	}
	return nil
}

func TestSwitchOff(t *testing.T) {
	var off *Switch
	if off.Reports() != 0 || len(off.ReportCounts()) != 0 {
		t.Fatal("nil switch reported activity")
	}
	cfg, err := pgxpool.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if err = NewSwitch(Off).Install(cfg); err != nil || cfg.PrepareConn != nil || cfg.ConnConfig.Tracer != nil {
		t.Fatalf("runtime switch not off: %v", err)
	}
}

func TestMissingIdentity(t *testing.T) {
	for name, mode := range map[string]Mode{"report": Report, "strict": Strict} {
		t.Run(name, func(t *testing.T) {
			pool, s := switchPool(t, mode, 1, 4)
			ctx := t.Context()
			own := WithLink(Authenticated(ctx, a, true, true), digest)
			var before, after uint32
			if err := pool.QueryRow(own, "SELECT pg_backend_pid()").Scan(&before); err != nil {
				t.Fatal(err)
			}
			verify := func(q rower) error {
				var login bool
				err := q.QueryRow(ctx, `SELECT current_user=session_user AND COALESCE(current_setting('app.current_user_id',true),'')=''
     AND COALESCE(current_setting('app.link_token_hash',true),'')='' AND COALESCE(current_setting('app.admin',true),'')=''
     AND current_setting('transaction_read_only')='off' AND current_setting('search_path') NOT LIKE 'skadia_account%'`).Scan(&login)
				if err == nil && !login {
					return errors.New("unmarked work inherited the previous identity")
				}
				return err
			}
			check := func(err error) {
				if mode == Strict && !errors.Is(err, ErrMissing) || mode == Report && err != nil {
					t.Errorf("unmarked work: %v", err)
				}
			}
			check(verify(pool))
			background := make(chan error, 1)
			go func() { _, err := pool.Exec(context.Background(), "SELECT 1"); background <- err }()
			check(<-background)
			conn, err := s.Connect(ctx, pool.Config().ConnConfig)
			check(err)
			if conn != nil {
				defer conn.Close(ctx)
				if err = verify(conn); err != nil {
					t.Error(err)
				}
			}
			if _, err = pool.Exec(As(own, b), "SELECT 1"); !errors.Is(err, ErrCrossed) {
				t.Errorf("crossed: %v", err)
			}
			if err = pool.QueryRow(own, "SELECT pg_backend_pid()").Scan(&after); err != nil || before != after {
				t.Errorf("checkout rejected a healthy session: %v", err)
			}
		})
	}
}

func TestDedicatedConnection(t *testing.T) {
	pool, s := switchPool(t, Strict, 1, 1)
	cfg, err := pgx.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	own := As(t.Context(), a)
	conn, err := s.Connect(own, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if _, err = conn.Exec(As(t.Context(), b), "SELECT 1"); !errors.Is(err, ErrIdentity) {
		t.Fatal(err)
	}
	if err = checkSession(t.Context(), conn, pool.Config().ConnConfig.Database, accountStamp(a)); err != nil {
		t.Fatal(err)
	}
}

func TestBindingFailureDiscardsSession(t *testing.T) {
	for name, mode := range map[string]Mode{"report": Report, "strict": Strict} {
		t.Run(name, func(t *testing.T) {
			pool, s := switchPool(t, mode, 1, 2)
			ctx := t.Context()
			own := As(ctx, a)
			var before, after uint32
			if err := pool.QueryRow(own, "SELECT pg_backend_pid()").Scan(&before); err != nil {
				t.Fatal(err)
			}
			bad := identity{base: "synthetic_absent"}.replace(ctx)
			if _, err := pool.Exec(bad, "SELECT 1"); err == nil {
				t.Error("checkout succeeded")
			}
			if conn, err := s.Connect(bad, pool.Config().ConnConfig); err == nil || conn != nil {
				t.Error("dedicated connection returned")
			}
			if err := pool.QueryRow(own, "SELECT pg_backend_pid()").Scan(&after); err != nil || before == after {
				t.Errorf("failed binding reused: %v", err)
			}
		})
	}
}

func TestForeignStatementRefused(t *testing.T) {
	ctx := t.Context()
	own := As(ctx, a)
	for name, mode := range map[string]Mode{"report": Report, "strict": Strict} {
		t.Run(name, func(t *testing.T) {
			foreign := map[string]context.Context{"account": As(ctx, b), "purpose": System(ctx, Compare), "reader": AsReadOnly(own), "agent": AsAgent(own), "link": WithLink(own, digest), "admin": Authenticated(ctx, a, true, true), "guest": AsGuest(ctx)}
			pool, _ := switchPool(t, mode, 1, uint64(7*len(foreign)))
			tx, err := pool.Begin(own)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			for name, other := range foreign {
				t.Run(name, func(t *testing.T) {
					check := func(way string, err error) {
						t.Helper()
						if !errors.Is(err, ErrIdentity) || errors.Is(err, context.Canceled) {
							t.Errorf("%s: %v, want a refusal", way, err)
						}
					}

					var n int
					check("row", tx.QueryRow(other, "SELECT 1").Scan(&n))
					_, err = tx.Exec(other, "SELECT 1/0")
					check("exec", err)
					rows, err := tx.Query(other, "SELECT 1")
					if err == nil {
						rows.Close()
						err = rows.Err()
					}
					check("rows", err)
					batch := &pgx.Batch{}
					batch.Queue("SELECT 1/0")
					check("batch", tx.SendBatch(other, batch).Close())
					_, err = tx.CopyFrom(other, pgx.Identifier{"synthetic_copy"}, []string{"id"}, pgx.CopyFromRows(nil))
					check("copy", err)
					_, err = tx.Prepare(other, "foreign", "SELECT 1")
					check("prepare", err)
					_, err = tx.Exec(other, "SHOW search_path")
					check("control", err)
					if err = checkSession(ctx, tx, pool.Config().ConnConfig.Database, accountStamp(a)); err != nil {
						t.Fatal(err)
					}
				})
			}
			if err = tx.Commit(own); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPermissionReport(t *testing.T) {
	var buf bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prior)
	pool, s := switchPool(t, Report, 1, 3)
	ctx := WithLink(As(t.Context(), a), digest)
	_, err := pool.Exec(ctx, "SELECT synthetic_private_field FROM synthetic_private_table")
	if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "42P01" || s.Reports() != 0 {
		t.Fatalf("unrelated error: %v", err)
	}
	for range 2 {
		_, err = pool.Exec(ctx, "SELECT 1 FROM pg_catalog.pg_statistic /* synthetic_private_field */")
	}
	if _, e := pool.Exec(t.Context(), "SELECT 1"); e != nil {
		t.Fatal(e)
	}
	if s.ReportCounts()["permission denied"] != 2 || s.ReportCounts()["missing identity"] != 1 || strings.Count(buf.String(), "database identity check") != 2 {
		t.Fatalf("counts or deduplication: %v", s.ReportCounts())
	}
	if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "42501" {
		t.Fatalf("permission error: %v", err)
	}
	log := buf.String()
	if !strings.Contains(log, "TestPermissionReport") || strings.Contains(log, "pg_statistic") || strings.Contains(log, "synthetic_private_field") || strings.Contains(log, a) || strings.Contains(log, digest) {
		t.Fatalf("unexpected report: %q", log)
	}
}

// Simulate the marker left by an interrupted transaction. The database
// has already reverted the local settings when the connection is released.
func TestRepeatedCheckout(t *testing.T) {
	pool, _ := switchPool(t, Strict, 1, 0)
	ctx := As(t.Context(), a)
	lease, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := sessionOf(lease.Conn())
	state.current = wanted(System(ctx, Compare))
	lease.Release()
	if err = checkSession(ctx, pool, pool.Config().ConnConfig.Database, accountStamp(a)); err != nil {
		t.Fatal(err)
	}
}

func TestReportLoginDoesNotAcceptMarkedStatements(t *testing.T) {
	pool, s := switchPool(t, Report, 1, 2)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(As(ctx, a), "SELECT 1"); !errors.Is(err, ErrIdentity) {
		t.Fatalf("marked work on login: %v", err)
	}
	if err = s.InSystem(ctx, tx, Compare, func(c context.Context) error {
		return checkSession(c, tx, pool.Config().ConnConfig.Database, stamp{role: roleSystem + "compare", path: "skadia_task, public, pg_temp"})
	}); err != nil {
		t.Fatal(err)
	}
	var login bool
	if err = tx.QueryRow(ctx, "SELECT current_user=session_user").Scan(&login); err != nil || !login {
		t.Fatalf("login was not restored: %v", err)
	}
}

func TestUnboundConnection(t *testing.T) {
	for name, mode := range map[string]Mode{"strict": Strict, "report": Report} {
		t.Run(name, func(t *testing.T) {
			pool, s := switchPool(t, mode, 1, 2)
			ctx := t.Context()
			conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			if sessionOf(conn) == nil {
				t.Error("missing session")
			}
			if _, err = conn.Exec(As(ctx, a), "SELECT 1"); !errors.Is(err, ErrIdentity) {
				t.Fatal(err)
			}

			_, err = conn.Exec(ctx, "SELECT 1")
			if mode == Strict && !errors.Is(err, ErrMissing) || mode == Report && err != nil || s.ReportCounts()["unbound connection"] != 1 {
				t.Fatalf("unbound query: %v, reports %v", err, s.ReportCounts())
			}
		})
	}
}

func TestCheckoutRepairsReportedSettings(t *testing.T) {
	pool, _ := switchPool(t, Strict, 1, 0)
	ctx := As(t.Context(), a)
	for _, stmt := range []string{"SET search_path=public", "SET default_transaction_read_only=on", "RESET ROLE"} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
		if err := checkSession(ctx, pool, pool.Config().ConnConfig.Database, accountStamp(a)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoleWrites(t *testing.T) {
	ctx := t.Context()
	owner := As(ctx, a)
	for _, tc := range []struct {
		name      string
		ctx       context.Context
		statement string
		allowed   bool
	}{
		{"account", owner, "UPDATE activities SET sport_type=sport_type WHERE false", true},
		{"tool", AsAgent(owner), "UPDATE activities SET sport_type=sport_type WHERE false", true},
		{"reader", AsReadOnly(owner), "UPDATE activities SET sport_type=sport_type WHERE false", false},
		{"settings", System(ctx, Settings), "UPDATE server_settings SET value=value WHERE false", false},
		{"upkeep", System(ctx, Upkeep), "UPDATE activities SET sport_type=sport_type WHERE false", false},
		{"tool authority", AsAgent(owner), "DELETE FROM agent_confirmations WHERE false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var denied uint64
			if !tc.allowed {
				denied = 2
			}
			pool, _ := switchPool(t, Strict, 1, denied)
			for _, mode := range []pgx.TxAccessMode{"", pgx.ReadWrite} {
				tx, err := pool.BeginTx(tc.ctx, pgx.TxOptions{AccessMode: mode})
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(tc.ctx, tc.statement)
				_ = tx.Rollback(ctx)
				if tc.allowed {
					if err != nil {
						t.Fatal(err)
					}
					continue
				}
				if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "42501" && (mode != "" || pg.Code != "25006") {
					t.Fatalf("%q: %v", mode, err)
				}
			}
		})
	}
}

type queryObserver struct{ calls int }

func (o *queryObserver) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	o.calls++
	return ctx
}
func (*queryObserver) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestReplacementObserver(t *testing.T) {
	pool, s := switchPool(t, Strict, 1, 2)
	cfg := pool.Config()
	obs := new(queryObserver)
	cfg.ConnConfig.Tracer = obs
	ctx := AsGuest(t.Context())
	observedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer observedPool.Close()
	if _, err = observedPool.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if _, err = observedPool.Exec(t.Context(), "SELECT 1"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	conn, err := s.Connect(ctx, cfg.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx, "SELECT 1 FROM pg_catalog.pg_statistic"); err == nil || obs.calls != 2 || s.ReportCounts()["permission denied"] != 1 {
		t.Fatalf("%v %d %v", err, obs.calls, s.ReportCounts())
	}
}

func TestMissingSession(t *testing.T) {
	pool, _ := switchPool(t, Strict, 1, 1)
	cfg := pool.Config()
	cfg.BeforeConnect = nil
	cfg.ConnConfig.Tracer = nil
	ctx := AsGuest(t.Context())
	incomplete, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer incomplete.Close()
	if err = incomplete.Ping(ctx); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}
