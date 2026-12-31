package dbaccount

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

type Mode uint8

const (
	Off Mode = iota
	Report
	Strict
)

var modeNames = [...]string{Off: "off", Report: "report", Strict: "strict"}

func (m Mode) String() string { return modeNames[m] }

// ParseMode reads the name of a mode. An empty name means Off.
func ParseMode(name string) (Mode, error) {
	if name == "" {
		return Off, nil
	}
	if at := slices.Index(modeNames[:], name); at >= 0 {
		return Mode(at), nil //nolint:gosec // An index of a list with three entries.
	}
	return Off, fmt.Errorf("must be 'off', 'report', or 'strict', got %q", name)
}

var ErrMissing = errors.New("database work requires an identity")

// Switch holds one policy for the lifetime of a pool and its dedicated connections.
type Switch struct {
	mode Mode

	mu     sync.Mutex
	counts map[string]uint64
	logged map[[2]string]bool
}

func NewSwitch(mode Mode) *Switch {
	return &Switch{mode: mode, counts: make(map[string]uint64), logged: make(map[[2]string]bool)}
}

func (s *Switch) off() bool { return s == nil || s.mode == Off }

// Enabled includes reporting mode, where marked work already uses roles.
func (s *Switch) Enabled() bool { return !s.off() }

// Install leaves connection initialization in place. The request identity
// is known only at checkout, after the pool's AfterConnect hook.
func (s *Switch) Install(cfg *pgxpool.Config) error {
	if s.off() {
		return nil
	}
	if cfg.PrepareConn != nil || cfg.BeforeAcquire != nil { //nolint:staticcheck // PrepareConn would silently displace a legacy hook.
		return errors.New("database pool already has a checkout hook")
	}
	if err := s.configure(cfg.ConnConfig); err != nil {
		return err
	}
	before := cfg.BeforeConnect
	cfg.BeforeConnect = func(ctx context.Context, c *pgx.ConnConfig) error {
		if before != nil {
			if err := before(ctx, c); err != nil {
				return err
			}
		}
		// A copy of the pool configuration can carry a new query observer.
		return s.trace(c)
	}
	if setup := cfg.AfterConnect; setup != nil {
		cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
			state, err := s.requireSession(c)
			if err != nil {
				return err
			}
			state.initializing = true
			defer func() { state.initializing = false }()
			return setup(context.WithValue(ctx, identityKey{}, identity{}), c)
		}
	}
	cfg.PrepareConn = s.prepare
	return nil
}

type observed struct {
	*multitracer.Tracer
	policy *Switch
}

func (s *Switch) trace(cfg *pgx.ConnConfig) error {
	switch other := cfg.Tracer.(type) {
	case *Switch:
		if other != s {
			return ErrIdentity
		}
	case *observed:
		if other.policy != s {
			return ErrIdentity
		}
	case nil:
		cfg.Tracer = s
	default:
		cfg.Tracer = &observed{multitracer.New(other, s), s}
	}
	return nil
}

func (s *Switch) configure(cfg *pgx.ConnConfig) error {
	if cfg.Tracer == s {
		return nil
	}
	if t, ok := cfg.Tracer.(*observed); ok && t.policy == s {
		return nil
	}
	if err := s.trace(cfg); err != nil {
		return err
	}
	prior := cfg.OnPgError
	// Count once at receipt, including errors from batches and bulk copies.
	cfg.OnPgError = func(c *pgconn.PgConn, e *pgconn.PgError) bool {
		if denied(e) && c.CustomData()[boundKey+"Reporting"] == nil {
			// A dedicated connection can inherit this hook from its pool
			// even after its query observer has been replaced.
			c.CustomData()[boundKey+"Reporting"] = true
			defer delete(c.CustomData(), boundKey+"Reporting")
			reason := "permission denied"
			if st, ok := c.CustomData()[boundKey].(*session); ok && st.reader {
				// Queries the assistant writes itself run on this login.
				reason = "permission denied on the reader login"
			}
			s.report(reason)
		}
		if prior != nil {
			return prior(c, e)
		}
		return e.Severity != "FATAL"
	}
	return nil
}

func denied(e *pgconn.PgError) bool {
	return e.Code == "42501" || e.Code == "25006" || e.Code == "44000"
}

// Connect binds a dedicated connection before handing it to the caller.
func (s *Switch) Connect(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
	if s.off() {
		return pgx.ConnectConfig(ctx, cfg)
	}
	cfg = cfg.Copy()
	if err := s.configure(cfg); err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err = s.prepare(ctx, conn); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return conn, nil
}

const boundKey = "skadia_account"

type session struct {
	policy              *Switch
	bound, current      identity
	ready, initializing bool
	reader              bool // Dedicated login, with the caller identity retained for statement checks.
	maps                bool // Session of the map pool; see refuseOtherWork.
	lent                *agentPart
}

func sessionOf(conn *pgx.Conn) *session {
	if conn == nil {
		return nil
	}
	state, _ := conn.PgConn().CustomData()[boundKey].(*session)
	return state
}

func (s *Switch) requireSession(conn *pgx.Conn) (*session, error) {
	st := sessionOf(conn)
	if st == nil {
		s.report("unbound connection")
		return nil, ErrMissing
	}
	return st, nil
}

func (s *Switch) prepare(ctx context.Context, conn *pgx.Conn) (bool, error) {
	want := wanted(ctx)
	if want.login() {
		s.report("login on wrong pool")
		return true, ErrIdentity
	}
	if want.err != nil {
		s.report("invalid identity")
		return true, want.err
	}
	if want.base == "" {
		s.report("missing identity")
		if s.mode != Report {
			return true, ErrMissing
		}
	}
	state, err := s.requireSession(conn)
	if err != nil {
		return false, err
	}
	// A transaction-local role ends with its transaction. Never carry its
	// marker into the next checkout, even after an interrupted callback.
	state.current = state.bound
	if state.bound != want || want.base != "" && want.changed(conn.PgConn()) {
		if err := s.bind(ctx, conn, want, false); err != nil {
			return false, err
		}
		state.bound, state.current = want, want
	}
	state.ready = true
	return true, nil
}

func (s *Switch) bind(ctx context.Context, conn *pgx.Conn, i identity, local bool) error {
	sql := i.statements(dbrole.ForDatabase(i.base, conn.Config().Database), local)
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	if err != nil && !errors.Is(err, ctx.Err()) {
		if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || !denied(pg) {
			s.report("binding failed")
		}
	}
	return err
}

// Only canonical UUIDs and link digests reach the two string literals.
func (i identity) statements(role string, local bool) string {
	set, onOff := "SET ", map[bool]string{true: "on", false: "off"}
	if local {
		set = "SET LOCAL "
	}
	if i.base == "" || i.login() {
		if local {
			return "SET LOCAL ROLE NONE; SET LOCAL app.current_user_id TO DEFAULT; SET LOCAL app.link_token_hash TO DEFAULT; SET LOCAL app.admin TO DEFAULT; SET LOCAL search_path TO DEFAULT"
		}
		return "RESET ROLE; RESET app.current_user_id; RESET app.link_token_hash; RESET app.admin; RESET search_path; RESET default_transaction_read_only"
	}
	sql := set + "ROLE " + pgx.Identifier{role}.Sanitize() +
		"; " + set + "app.current_user_id = '" + i.account + "'" +
		"; " + set + "app.link_token_hash = '" + i.link + "'" +
		"; " + set + "app.admin = " + onOff[i.admin] +
		"; " + set + "search_path = " + i.path()
	if !local {
		// Common may fill shared caches even during a read-only tool call.
		sql += "; SET default_transaction_read_only = " + i.readSetting()
	}
	return sql
}

// These parameters arrive with the server response. PostgreSQL does not
// report the role name or the custom app settings through this channel.
func (i identity) changed(conn *pgconn.PgConn) bool {
	return conn.ParameterStatus("is_superuser") == "on" ||
		conn.ParameterStatus("search_path") != i.path() ||
		conn.ParameterStatus("default_transaction_read_only") != i.readSetting()
}

func (i identity) path() string {
	if i.system() {
		return "skadia_task, public, pg_temp"
	}
	return "skadia_account, public, pg_temp"
}

func (i identity) readSetting() string {
	if i.readOnly && i.purpose != Common {
		return "on"
	}
	return "off"
}
