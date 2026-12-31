package dbaccount

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func loginPool(t *testing.T, install func(*pgxpool.Config) error) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	if err = install(cfg); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestReaderLogin(t *testing.T) {
	for name, mode := range map[string]Mode{"report": Report, "strict": Strict} {
		t.Run(name, func(t *testing.T) {
			s := NewSwitch(mode)
			pool := loginPool(t, s.InstallReadonly)
			ctx := t.Context()
			if err := pool.Ping(FreeSQL(ctx)); err != nil {
				t.Fatal(err)
			}
			err := pool.Ping(ctx)
			if mode == Strict && !errors.Is(err, ErrMissing) || mode == Report && err != nil || s.ReportCounts()["missing identity"] != 1 {
				t.Fatal(err, s.ReportCounts())
			}
			if mode == Report {
				for _, step := range []struct {
					ctx    context.Context
					reader bool
				}{
					{As(ctx, "00000000-0000-4000-8000-000000000001"), true},
					{As(ctx, "00000000-0000-4000-8000-000000000002"), true},
					{ctx, false},
				} {
					c, err := pool.Acquire(step.ctx)
					if err != nil {
						t.Fatal(err)
					}
					state := sessionOf(c.Conn())
					if state.reader != step.reader || state.bound != (identity{}) {
						t.Error("unexpected session binding")
					}
					c.Release()
				}
			}
			if err = pool.Ping(AsGuest(ctx)); !errors.Is(err, ErrIdentity) {
				t.Fatal(err)
			}
			if err = pool.Ping(FreeSQL(ctx)); err != nil {
				t.Fatal(err)
			}
			// A refused query of this login has its own reason.
			own := As(ctx, "00000000-0000-4000-8000-000000000001")
			tx, err := pool.BeginTx(own, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(own) //nolint:errcheck // The refused statement ends the transaction.
			if _, err = tx.Exec(own, "CREATE TABLE synthetic_refused(id int)"); err == nil ||
				s.ReportCounts()["permission denied on the reader login"] != 1 || s.ReportCounts()["permission denied"] != 0 {
				t.Fatal(err, s.ReportCounts())
			}
		})
	}
}

// The map pool takes map work alone. A report names other work and lets it
// run, like work without an identity.
func TestMapPoolTakesMapWork(t *testing.T) {
	for name, mode := range map[string]Mode{"report": Report, "strict": Strict} {
		t.Run(name, func(t *testing.T) {
			s := NewSwitch(mode)
			pool := loginPool(t, s.InstallMaps)
			for _, ctx := range []context.Context{System(t.Context(), Maps), MapStructure(t.Context()), System(t.Context(), Maps)} {
				if err := pool.Ping(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if s.Reports() != 0 {
				t.Fatal(s.ReportCounts())
			}
			other := []context.Context{System(t.Context(), Jobs), System(t.Context(), Settings), As(t.Context(), a), AsGuest(t.Context())}
			for _, ctx := range other {
				if err := pool.Ping(ctx); mode == Strict && !errors.Is(err, ErrIdentity) || mode == Report && err != nil {
					t.Error(err)
				}
			}
			// The same holds for a part of a transaction that began as map work.
			ctx := System(t.Context(), Maps)
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				ran := func(context.Context) error { return nil }
				if err := InSystem(ctx, tx, Maps, ran); err != nil {
					t.Error(err)
				}
				if err := InSystem(ctx, tx, Jobs, ran); mode == Strict && !errors.Is(err, ErrIdentity) || mode == Report && err != nil {
					t.Error(err)
				}
				return nil
			})
			if n := s.ReportCounts()["other work on the map pool"]; err != nil || n != uint64(len(other)+1) {
				t.Fatal(err, s.ReportCounts())
			}
		})
	}
}

func TestLoginTransaction(t *testing.T) {
	s := NewSwitch(Strict)
	for name, tc := range map[string]struct {
		install func(*pgxpool.Config) error
		mark    func(context.Context) context.Context
	}{
		"setup": {s.InstallSetup, Setup}, "maps": {s.InstallMaps, MapStructure}, "reader": {s.InstallReadonly, FreeSQL},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := tc.mark(t.Context())
			tx, err := loginPool(t, tc.install).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			deny := func(context.Context) error { t.Fatal("unexpected transaction scope"); return nil }
			if err = s.InAccount(ctx, tx, a, deny); !errors.Is(err, ErrIdentity) {
				t.Fatal(err)
			}
			if err = s.InSystem(ctx, tx, Admin, deny); !errors.Is(err, ErrIdentity) {
				t.Fatal(err)
			}
			if name != "maps" {
				if err = s.InSystem(ctx, tx, Maps, deny); !errors.Is(err, ErrIdentity) {
					t.Fatal(err)
				}
			} else if err = s.InSystem(ctx, tx, Maps, func(ctx context.Context) error { _, err := tx.Exec(ctx, "SELECT 1"); return err }); err != nil {
				t.Fatal(err)
			}
		})
	}
}
