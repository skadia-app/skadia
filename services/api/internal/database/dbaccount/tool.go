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
	if state.reader || !state.current.ordinaryAccount() || wanted(ctx) != state.current {
		s.report("invalid transaction identity")
		return ErrInvalid
	}
	return state.runPart(ctx, tx, AsAgent(ctx), fn)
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
