package dbaccount

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func policyOf(tx pgx.Tx) *Switch {
	if st := sessionOf(tx.Conn()); st != nil {
		return st.policy
	}
	return nil
}

// InSystem runs a transaction callback for a component that receives
// only the transaction. Its owning pool supplies the binding policy.
func InSystem(ctx context.Context, tx pgx.Tx, p Purpose, fn func(context.Context) error) error {
	return policyOf(tx).InSystem(ctx, tx, p, fn)
}

// Execer is what a component gets that works on a pool or in the
// transaction of its caller.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// OnSystem runs fn with the rights of p on q: as a part of the transaction
// when q is one (InSystem), otherwise each statement on its own. Use the
// supplied context for every statement of fn.
func OnSystem(ctx context.Context, q Execer, p Purpose, fn func(context.Context) error) error {
	if tx, ok := q.(pgx.Tx); ok {
		return InSystem(ctx, tx, p, fn)
	}
	return fn(System(ctx, p))
}

// InSystem gives one part of an open transaction the rights of p. Use
// the supplied context for every statement in that part.
func (s *Switch) InSystem(ctx context.Context, tx pgx.Tx, p Purpose, fn func(context.Context) error) error {
	return s.part(ctx, tx, func(parent context.Context) context.Context { return System(parent, p) }, fn)
}

// InAccount lets a purpose do the work of one account in its transaction.
func (s *Switch) InAccount(ctx context.Context, tx pgx.Tx, userID string, fn func(context.Context) error) error {
	return s.part(ctx, tx, func(parent context.Context) context.Context { return As(parent, userID) }, fn)
}

func (s *Switch) part(ctx context.Context, tx pgx.Tx, change func(context.Context) context.Context, fn func(context.Context) error) error {
	conn := tx.Conn()
	state, err := s.checkedSession(ctx, conn)
	if err != nil {
		return err
	}
	if s.off() {
		return fn(change(ctx))
	}
	have := state.current
	next := change(have.replace(ctx))
	want := wanted(next)
	if state.reader || have.login() && (have.base != structureLogin || want.purpose != Maps) {
		s.report("login scope change")
		return ErrIdentity
	}
	if want.err != nil {
		s.report("invalid identity")
		return want.err
	}
	if err := s.refuseOtherWork(state, want); err != nil {
		return err
	}
	if want.readOnly && !want.system() {
		var readOnly bool
		if err := tx.QueryRow(ctx, "SELECT current_setting('transaction_read_only')::boolean").Scan(&readOnly); err != nil {
			return err
		}
		if !readOnly {
			s.report("writable transaction")
			return ErrInvalid
		}
	}
	if have == want {
		return fn(next)
	}
	if have.base != "" && !want.system() && !have.system() {
		s.report("invalid transaction identity")
		return ErrInvalid
	}
	return state.runPart(ctx, tx, next, fn, nil)
}

// runPart runs fn with the identity of next and then after, if any, with
// the parent identity restored. Both belong to one savepoint.
func (state *session) runPart(ctx context.Context, tx pgx.Tx, next context.Context, fn, after func(context.Context) error) (err error) {
	conn, s, have, want := tx.Conn(), state.policy, state.current, wanted(next)
	// An unmarked transaction can already carry a local account setting.
	var previous [5]string
	if have.base == "" || have.login() {
		if err := tx.QueryRow(ctx, `SELECT current_setting('role'),current_setting('search_path'),
  COALESCE(current_setting('app.current_user_id',true),''),
  COALESCE(current_setting('app.admin',true),''),
  COALESCE(current_setting('app.link_token_hash',true),'')`).Scan(&previous[0], &previous[1], &previous[2], &previous[3], &previous[4]); err != nil {
			return err
		}
	}
	// A savepoint restores all local settings even if a statement aborts
	// the transaction. Only release it after restoring the parent identity.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	finish := sp.Rollback
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		state.current = have
		if back := finish(cleanup); back != nil {
			_ = conn.Close(cleanup)
			err = errors.Join(err, back)
		}
	}()
	if err = s.bind(ctx, conn, want, true); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return err
	}
	state.current = want
	if err = ran(conn, fn(next)); err != nil {
		return err
	}
	restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err = s.bind(restore, conn, have, true); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return err
	}
	if have.base == "" || have.login() {
		state.current = have
		// Restore as the login, before returning to a possibly restricted role.
		if _, err = tx.Exec(restore, `SELECT pg_catalog.set_config('search_path',$1,true),
   pg_catalog.set_config('app.current_user_id',$2,true),
   pg_catalog.set_config('app.admin',$3,true),
   pg_catalog.set_config('app.link_token_hash',$4,true)`, previous[1], previous[2], previous[3], previous[4]); err != nil {
			return err
		}
		if previous[0] != "none" {
			if _, err = tx.Exec(restore, "SET LOCAL ROLE "+pgx.Identifier{previous[0]}.Sanitize()); err != nil {
				return err
			}
		}
	}
	if err = state.parentWork(ctx, conn, have, after); err != nil {
		return err
	}
	finish = sp.Commit
	return nil
}

// ran is the outcome of work in a part. A failed statement keeps the
// transaction aborted even when the work swallowed its error.
func ran(conn *pgx.Conn, err error) error {
	if err == nil && conn.PgConn().TxStatus() == 'E' {
		return pgx.ErrTxCommitRollback
	}
	return err
}

// parentWork runs after, if any, in the savepoint of a part. Its
// statements are checked against the parent identity again.
func (state *session) parentWork(ctx context.Context, conn *pgx.Conn, have identity, after func(context.Context) error) error {
	if after == nil {
		return nil
	}
	state.current = have
	return ran(conn, after(ctx))
}

// SetLocal uses the transaction's binding policy.
func SetLocal(ctx context.Context, tx pgx.Tx, name, value string) error {
	return policyOf(tx).SetLocal(ctx, tx, name, value)
}

// SetLocal accepts only transaction settings used by database operations.
// With binding enabled, reasserting the session account is a no-op.
func (s *Switch) SetLocal(ctx context.Context, tx pgx.Tx, name, value string) error {
	conn := tx.Conn()
	state, err := s.checkedSession(ctx, conn)
	if err != nil {
		return err
	}
	if conn.PgConn().TxStatus() == 'E' {
		return pgx.ErrTxCommitRollback
	}
	if conn.PgConn().TxStatus() != 'T' {
		return pgx.ErrTxClosed
	}
	switch name {
	case "app.current_user_id":
		if s.off() || state.current.base == "" {
			break
		}
		if err := s.checkAccount(state.current, value); err != nil {
			return err
		}
		if !state.reader {
			return nil
		}
		value = state.current.account
	case "lock_timeout", "statement_timeout", "max_parallel_workers_per_gather", "plan_cache_mode",
		"skadia.reverted_fusion", "skadia.skip_system_modifier_tag_sync", "skadia.tag_rename_user_locked",
		"skadia.tag_rename_in_progress", "skadia.restore_counting", "skadia.workshop_projection_owner",
		"skadia.activity_detail_id", "skadia.activity_measurement_id", "skadia.activity_measurement_mode",
		"skadia.skip_rgm_cleanup", "skadia.worker_id", "work_mem", "timescaledb.max_tuples_decompressed_per_dml_transaction", "app.sql_agent_areas":
	case "role", "app.admin", "app.link_token_hash", "search_path", "session_authorization":
		if !s.off() {
			s.report("invalid transaction setting")
		}
		return ErrInvalid
	default:
		return errors.New("unknown local database setting")
	}
	return setLocal(ctx, tx, name, value)
}

// Bound reports whether a connection uses a managed search path.
func Bound(tx interface{ Conn() *pgx.Conn }) bool {
	st := sessionOf(tx.Conn())
	return st != nil && !st.reader && st.current.base != ""
}

// PrepareMapImport pins the legacy import path. A bound transaction
// already has its fixed path, including the public schema.
func PrepareMapImport(ctx context.Context, tx pgx.Tx) error {
	if st := sessionOf(tx.Conn()); st != nil && st.current.base != structureLogin && Bound(tx) {
		return nil
	}
	return setLocal(ctx, tx, "search_path", "public")
}

func setLocal(ctx context.Context, tx pgx.Tx, name, value string) error {
	conn := tx.Conn()
	if strings.ContainsRune(value, 0) {
		return ErrInvalid
	}
	escaped, err := conn.PgConn().EscapeString(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "SET LOCAL "+name+" = '"+escaped+"'")
	return err
}

// AccountBound verifies a request scope before replacing legacy login setup.
func (s *Switch) AccountBound(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	st, err := s.checkedSession(ctx, tx.Conn())
	if err != nil || s.off() || st.current.base == "" {
		return false, err
	}
	if st.reader || id != st.current.account {
		s.report("request account mismatch")
		return false, ErrIdentity
	}
	return true, nil
}

// CheckAccount validates the caller before a preliminary query on another pool.
func (s *Switch) CheckAccount(ctx context.Context, id string) error {
	i := wanted(ctx)
	if s.off() || i == (identity{}) {
		return nil
	}
	return s.checkAccount(i, id)
}

func (s *Switch) checkAccount(i identity, id string) error {
	if i.account != "" && strings.EqualFold(i.account, id) {
		return nil
	}
	s.report("invalid account setting")
	return ErrCrossed
}

// SetAccount keeps the existing transaction-local setting for login sessions.
// Managed transactions must already belong to this account.
func SetAccount(ctx context.Context, tx pgx.Tx, id string) error {
	if st := sessionOf(tx.Conn()); st != nil && st.current.base != "" {
		return st.policy.SetLocal(ctx, tx, "app.current_user_id", id)
	}
	_, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", id)
	return err
}
