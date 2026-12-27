package dbaccount

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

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
	if want.err != nil {
		s.report("invalid identity")
		return want.err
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
	return state.runPart(ctx, tx, next, fn)
}

func (state *session) runPart(ctx context.Context, tx pgx.Tx, next context.Context, fn func(context.Context) error) (err error) {
	conn, s, have, want := tx.Conn(), state.policy, state.current, wanted(next)
	// An unmarked transaction can already carry a local account setting.
	var previous string
	if have.base == "" {
		if err := tx.QueryRow(ctx, "SELECT COALESCE(current_setting('app.current_user_id',true),'')").Scan(&previous); err != nil {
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
	if err = fn(next); err != nil {
		return err
	}
	if conn.PgConn().TxStatus() == 'E' {
		return pgx.ErrTxCommitRollback
	}
	restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err = s.bind(restore, conn, have, true); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return err
	}
	if previous != "" {
		state.current = have
		if err = s.SetLocal(restore, tx, "app.current_user_id", previous); err != nil {
			return err
		}
	}
	finish = sp.Commit
	return nil
}

// SetLocal accepts only transaction settings used by database operations.
// With binding enabled, reasserting the session account is a no-op.
func (s *Switch) SetLocal(ctx context.Context, tx pgx.Tx, name, value string) error {
	conn := tx.Conn()
	state, err := s.checkedSession(ctx, conn)
	if err != nil {
		return err
	}
	if conn.PgConn().TxStatus() != 'T' {
		return ErrInvalid
	}
	switch name {
	case "app.current_user_id":
		if s.off() || state.current.base == "" {
			break
		}
		if state.current.account != "" && wanted(As(ctx, value)).account == state.current.account {
			return nil
		}
		s.report("invalid account setting")
		return ErrCrossed
	case "lock_timeout", "statement_timeout", "max_parallel_workers_per_gather", "plan_cache_mode",
		"skadia.reverted_fusion", "skadia.skip_system_modifier_tag_sync", "skadia.tag_rename_user_locked",
		"skadia.tag_rename_in_progress", "skadia.restore_counting", "skadia.workshop_projection_owner",
		"skadia.activity_detail_id", "skadia.activity_measurement_id", "skadia.activity_measurement_mode",
		"skadia.skip_rgm_cleanup", "skadia.worker_id", "work_mem", "timescaledb.max_tuples_decompressed_per_dml_transaction", "app.sql_agent_areas":
	default:
		if !s.off() {
			s.report("invalid transaction setting")
		}
		return ErrInvalid
	}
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
