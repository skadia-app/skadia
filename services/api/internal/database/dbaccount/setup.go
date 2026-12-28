package dbaccount

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// These are pool-specific login markers, never database role names.
const (
	setupLogin     = "@setup"
	structureLogin = "@map-structure"
	sqlLogin       = "@sql"
)

func (i identity) login() bool {
	return i.base == setupLogin || i.base == structureLogin || i.base == sqlLogin
}

func markLogin(ctx context.Context, login string) context.Context {
	i := wanted(ctx)
	if i != (identity{}) && i != (identity{base: login}) {
		return identity{err: ErrInvalid}.replace(ctx)
	}
	return identity{base: login}.replace(ctx)
}

// Setup marks installation work before the runtime pools open.
func Setup(ctx context.Context) context.Context { return markLogin(ctx, setupLogin) }

// MapStructure is restricted to the map builder and index maintenance.
func MapStructure(ctx context.Context) context.Context {
	if i := wanted(ctx); i.purpose == Maps && i.origin == "" && !i.agent && !i.readOnly {
		return identity{base: structureLogin}.replace(ctx)
	}
	return markLogin(ctx, structureLogin)
}

// FreeSQL retains the separate reader login for transaction-local SQL scopes.
func FreeSQL(ctx context.Context) context.Context { return markLogin(ctx, sqlLogin) }

func (s *Switch) InstallSetup(cfg *pgxpool.Config) error    { return s.installLogin(cfg, setupLogin) }
func (s *Switch) InstallMaps(cfg *pgxpool.Config) error     { return s.installLogin(cfg, structureLogin) }
func (s *Switch) InstallReadonly(cfg *pgxpool.Config) error { return s.installLogin(cfg, sqlLogin) }

func (s *Switch) installLogin(cfg *pgxpool.Config, login string) error {
	if err := s.Install(cfg); err != nil || s.off() {
		return err
	}
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		want := wanted(ctx)
		if want.base != login {
			if login == sqlLogin && want != (identity{}) {
				s.report("expected reader login")
				return true, ErrIdentity
			}
			return s.prepare(ctx, conn)
		}
		st, err := s.requireSession(conn)
		if err != nil {
			return false, err
		}
		if st.bound.base != "" && st.bound != want {
			if err := s.bind(ctx, conn, identity{}, false); err != nil {
				return false, err
			}
		}
		st.bound, st.current, st.ready = want, want, true
		return true, nil
	}
	return nil
}

// Managed reports whether the connection belongs to a pool with binding enabled.
func Managed(conn *pgx.Conn) bool { return sessionOf(conn) != nil }
