package dbaccount

import (
	"context"
	"strings"
)

// WorkOrigin names the authoritative source of a background operation.
// For a sweep, Purpose selects the work and each item supplies its own account.
type WorkOrigin struct {
	Source  WorkSource
	Purpose Purpose
}

type WorkSource uint8

const (
	JobRow WorkSource = iota + 1
	WorkRow
	StoredObject
	Instance
)

// Bind starts work from its definition. An initiator or placeholder in a
// system job is never an account. Additional account IDs are assertions,
// never a substitute for a missing owner.
func (o WorkOrigin) Bind(ctx context.Context, s *Switch, owner string, assertions ...string) (context.Context, error) {
	switch o.Source {
	case JobRow, StoredObject:
		return s.WorkAccount(ctx, owner, assertions...)
	case Instance, WorkRow:
		if o.Purpose != "" {
			return s.checkWork(System(ctx, o.Purpose))
		}
	}
	return s.missingWork(ctx)
}

// WorkAccount binds one job, event or sweep item to the stored owner.
func (s *Switch) WorkAccount(ctx context.Context, owner string, assertions ...string) (context.Context, error) {
	next := As(ctx, owner)
	if wanted(next).err == ErrInvalid && wanted(ctx).err == nil {
		return s.missingWork(ctx)
	}
	if s.Enabled() {
		for _, id := range assertions {
			if !strings.EqualFold(id, owner) {
				return ctx, s.WorkConflict()
			}
		}
	}
	return s.checkWork(next)
}

// WorkConflict rejects contradictory evidence before the first side effect.
func (s *Switch) WorkConflict() error {
	if s.off() {
		return nil
	}
	s.report("conflicting work identity")
	return ErrCrossed
}

func (s *Switch) checkWork(ctx context.Context) (context.Context, error) {
	if err := wanted(ctx).err; err != nil && s.Enabled() {
		s.report("invalid identity")
		return ctx, err
	}
	return ctx, nil
}

func (s *Switch) missingWork(ctx context.Context) (context.Context, error) {
	if s.off() {
		return ctx, nil
	}
	s.report("missing identity")
	if s.mode != Report {
		return ctx, ErrMissing
	}
	// A purpose used to claim work must not leak into its callback. Never
	// strip the restrictions of a caller to obtain an unbound connection.
	if i := wanted(ctx); i.system() && i.origin == "" && !i.agent && !i.readOnly {
		ctx = identity{}.replace(ctx)
	}
	return s.checkWork(ctx)
}

// InheritWork copies only the caller's identity onto a fresh worker
// context. Deadlines and cancellation causes belong to the worker.
func InheritWork(worker, parent context.Context) context.Context {
	if wanted(worker) != (identity{}) {
		return identity{err: ErrInvalid}.replace(worker)
	}
	return wanted(parent).replace(worker)
}
