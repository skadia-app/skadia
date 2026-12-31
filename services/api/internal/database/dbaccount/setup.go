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

// FreeSQL marks the account-free connection probe of the separate reader login.
func FreeSQL(ctx context.Context) context.Context { return markLogin(ctx, sqlLogin) }

func (s *Switch) InstallSetup(cfg *pgxpool.Config) error    { return s.installLogin(cfg, setupLogin) }
func (s *Switch) InstallMaps(cfg *pgxpool.Config) error     { return s.installLogin(cfg, structureLogin) }
func (s *Switch) InstallReadonly(cfg *pgxpool.Config) error { return s.installLogin(cfg, sqlLogin) }

// refuseOtherWork keeps a valid identity other than map work off the sessions
// of the map pool, at checkout and in a part of a transaction; it belongs on
// the main pool. The report mode only notes it.
func (s *Switch) refuseOtherWork(st *session, want identity) error {
	if !st.maps || want.base == "" || want.login() || want.err != nil || want.purpose == Maps {
		return nil
	}
	s.report("other work on the map pool")
	if s.mode == Report {
		return nil
	}
	return ErrIdentity
}

func (s *Switch) installLogin(cfg *pgxpool.Config, login string) error {
	if err := s.Install(cfg); err != nil || s.off() {
		return err
	}
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		st, err := s.requireSession(conn)
		if err != nil {
			return false, err
		}
		st.reader, st.maps = false, login == structureLogin
		want := wanted(ctx)
		// An identified caller uses the reader login as-is. The transaction
		// sets its local account, and the original context stays valid for
		// callbacks and for follow-up reads on the application pool.
		reader := login == sqlLogin && want.account != "" && want.account == want.origin && !want.login() && !want.system() && want.err == nil
		if want.base != login && !reader {
			if login == sqlLogin && want != (identity{}) {
				s.report("expected reader login")
				return true, ErrIdentity
			}
			if err := s.refuseOtherWork(st, want); err != nil {
				return true, err
			}
			return s.prepare(ctx, conn)
		}
		// Dedicated logins bind the account only inside a transaction.
		// Reset a prior role only when this pool actually installed one.
		if st.bound.base != "" {
			if err := s.bind(ctx, conn, identity{}, false); err != nil {
				return false, err
			}
		}
		st.reader = login == sqlLogin
		st.bound, st.current, st.ready = identity{}, want, true
		return true, nil
	}
	return nil
}

// Managed reports whether the connection belongs to a pool with binding enabled.
func Managed(conn *pgx.Conn) bool { return sessionOf(conn) != nil }
