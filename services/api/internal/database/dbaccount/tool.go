package dbaccount

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (i identity) ordinaryAccount() bool {
	return i.base == roleAccount && i.err == nil && i.account != "" && i.origin == i.account &&
		!i.system() && !i.agent && !i.readOnly
}

// ToolAccount binds an unmarked call or verifies the existing caller before
// any decision, lookup or audit. A purpose or guest cannot start an account call.
func (s *Switch) ToolAccount(ctx context.Context, userID string) (context.Context, error) {
	before := wanted(ctx)
	next := As(ctx, userID)
	if s.off() {
		return next, nil
	}
	if (before != (identity{}) && !before.ordinaryAccount()) || !wanted(next).ordinaryAccount() {
		s.report("invalid identity")
		if err := wanted(next).err; err != nil {
			return ctx, err
		}
		return ctx, ErrInvalid
	}
	return next, nil
}

// InAgent lends just the execution of a confirmed write to the agent.
// The account keeps its transaction and audit lock across the savepoint.
func (s *Switch) InAgent(ctx context.Context, tx pgx.Tx, fn func(context.Context) error) error {
	state, err := s.checkedSession(ctx, tx.Conn())
	if err != nil {
		return err
	}
	if s.off() {
		return fn(AsAgent(ctx))
	}
	if state.reader || !state.current.ordinaryAccount() || wanted(ctx) != state.current || state.lent != nil {
		s.report("invalid transaction identity")
		return ErrInvalid
	}
	part := &agentPart{tx: tx}
	state.lent = part
	defer func() { state.lent = nil }()
	return state.runPart(ctx, tx, AsAgent(ctx), fn, part.finish)
}

// agentPart is the part of a transaction that InAgent lends to the agent,
// with the work that waits for the account to get its rights back.
type agentPart struct {
	tx    pgx.Tx
	later []func(context.Context) error
}

func (p *agentPart) finish(ctx context.Context) error {
	for len(p.later) > 0 {
		fn := p.later[0]
		p.later = p.later[1:]
		if err := fn(ctx); err != nil {
			return err
		}
	}
	return nil
}

// boundSession is the session of tx while binding is switched on.
func boundSession(tx interface{ Conn() *pgx.Conn }) *session {
	if st := sessionOf(tx.Conn()); st != nil && !st.policy.off() {
		return st
	}
	return nil
}

// asAgent reports whether the statements of the session run for the agent.
func (st *session) asAgent() bool { return st != nil && st.current.base == roleAgent }

// AgentBound reports whether the statements of tx run for the agent: in a
// part lent by InAgent, or in a transaction that the agent began itself.
func AgentBound(tx interface{ Conn() *pgx.Conn }) bool {
	return boundSession(tx).asAgent()
}

// FollowUp runs work that belongs to a change and is done for the account,
// such as queueing a recomputation. In a part lent by InAgent it waits
// until that part has ended, then runs in the same transaction in the
// order of the calls; an error undoes the whole part. Without binding and
// in a transaction of the account it runs at once. fn must use the context
// it gets.
//
// The result reports whether fn waits. A transaction that the agent began
// itself has no later part of the account, and a transaction nested in the
// lent part could be rolled back alone: both are refused.
func FollowUp(ctx context.Context, tx pgx.Tx, fn func(context.Context) error) (bool, error) {
	st := boundSession(tx)
	if st == nil {
		return false, fn(ctx)
	}
	if part := st.lent; part != nil {
		if part.tx != tx {
			st.policy.report("nested follow-up work")
			return false, ErrInvalid
		}
		part.later = append(part.later, fn)
		return true, nil
	}
	if st.asAgent() {
		st.policy.report("follow-up work without account")
		return false, ErrInvalid
	}
	return false, fn(ctx)
}

// SavedWork starts independent account work after a confirmed write commits.
// Only the account travels across the boundary, never the request's values,
// cancellation, link or administrator rights.
func (s *Switch) SavedWork(call context.Context) (context.Context, error) {
	i := wanted(call)
	if s.Enabled() && (i.base != roleAgent || !i.agent || i.readOnly || i.system() || i.admin ||
		i.err != nil || i.account == "" || i.account != i.origin) {
		s.report("invalid work origin")
		return nil, ErrInvalid
	}
	return As(context.Background(), i.account), nil
}
