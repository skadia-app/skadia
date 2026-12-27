package dbaccount

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"runtime"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Reports includes refusals even when a caller discards the returned error.
func (s *Switch) Reports() uint64 {
	var total uint64
	for _, count := range s.ReportCounts() {
		total += count
	}
	return total
}

// ReportCounts returns a snapshot, including repeated events from the same caller.
func (s *Switch) ReportCounts() map[string]uint64 {
	if s.off() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.counts)
}

func (s *Switch) report(reason string) {
	const module = "github.com/skadia-app/skadia/services/api/"
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:]) //nolint:forbidigo // Only function names are logged.
	frames := runtime.CallersFrames(pcs[:n])
	var names []string
	for {
		f, more := frames.Next()
		name, ok := strings.CutPrefix(f.Function, module)
		if (ok || strings.HasPrefix(name, "main.")) && (!strings.Contains(name, "database/dbaccount.") || strings.HasSuffix(f.File, "_test.go")) {
			names = append(names, name)
			if s.mode != Report {
				break
			}
		}
		if !more {
			break
		}
	}
	caller := strings.Join(names, " < ")
	key := [2]string{reason, caller}
	s.mu.Lock()
	s.counts[reason]++
	repeated := s.logged[key]
	s.logged[key] = true
	s.mu.Unlock()
	if !repeated {
		slog.Warn("database identity check", "reason", reason, "caller", caller)
	}
}

var ErrIdentity = errors.New("the session belongs to another identity than this work")

// Refused distinguishes permanent identity errors from retryable driver errors.
func Refused(err error) bool {
	return errors.Is(err, ErrMissing) || errors.Is(err, ErrIdentity) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrCrossed)
}

func (*Switch) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}
func (s *Switch) TraceConnectEnd(_ context.Context, d pgx.TraceConnectEndData) {
	if d.Err == nil {
		d.Conn.PgConn().CustomData()[boundKey] = &session{policy: s}
	}
}

// The driver checks Done before sending. Keep a refusal distinguishable
// from cancellation, including when a query triggers an implicit prepare.
type refusedContext struct {
	context.Context
	err error
}

var ended = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

func (refusedContext) Done() <-chan struct{} { return ended }
func (r refusedContext) Err() error          { return r.err }

func (s *Switch) check(ctx context.Context, conn *pgx.Conn) context.Context {
	if _, refused := ctx.(refusedContext); refused {
		return ctx
	}
	if _, err := s.checkedSession(ctx, conn); err != nil {
		return refusedContext{ctx, err}
	}
	return ctx
}

func (s *Switch) checkedSession(ctx context.Context, conn *pgx.Conn) (*session, error) {
	st := sessionOf(conn)
	if st != nil && st.policy != s {
		st.policy.report("wrong switch")
		return nil, ErrIdentity
	}
	if s.off() {
		return nil, nil
	}
	if st == nil {
		st = &session{policy: s}
	}
	return st, st.match(ctx)
}

func (st *session) match(ctx context.Context) error {
	want := wanted(ctx)
	if want.err != nil {
		st.policy.report("invalid identity")
		return want.err
	}
	if want.base != "" && want != st.current {
		st.policy.report("identity mismatch")
		return ErrIdentity
	}
	if !st.ready && !st.initializing {
		st.policy.report("unbound connection")
		if st.policy.mode != Report {
			return ErrMissing
		}
	}
	return nil
}

func (s *Switch) TraceQueryStart(ctx context.Context, c *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return s.check(ctx, c)
}
func (*Switch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (s *Switch) TracePrepareStart(ctx context.Context, c *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	return s.check(ctx, c)
}
func (*Switch) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}
func (s *Switch) TraceBatchStart(ctx context.Context, c *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return s.check(ctx, c)
}
func (*Switch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*Switch) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}
func (s *Switch) TraceCopyFromStart(ctx context.Context, c *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return s.check(ctx, c)
}
func (*Switch) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}
