package gate

import (
	"context"
	"errors"
	"time"
)

// ErrBusy is returned if no place became free in time, or if too many requests
// are waiting already.
var ErrBusy = errors.New("gate: busy")

// Shared admits requests for costly work that all users share, such as pictures
// of an area. A user does few at a time and holds few places among those that
// wait. It is safe for concurrent use.
type Shared struct {
	users   *Gate[string]
	all     *Gate[struct{}]
	timeout time.Duration
}

// SharedLimits are the limits of a Shared gate.
type SharedLimits struct {
	AtOnce         int // for all users together
	PerUser        int // at once; 0 means one
	Waiting        int // for all users together
	WaitingPerUser int
	Timeout        time.Duration // the longest wait
}

// NewShared returns a gate with the limits.
func NewShared(l SharedLimits) *Shared {
	return &Shared{
		users:   New[string](max(1, l.PerUser), l.WaitingPerUser),
		all:     New[struct{}](l.AtOnce, l.Waiting),
		timeout: l.Timeout,
	}
}

// Enter waits for a place. The error is that of ctx, or wraps ErrBusy. The
// caller must call leave once.
func (s *Shared) Enter(ctx context.Context, userID string) (leave func(), err error) {
	waiting, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	busy := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(ErrBusy, err)
	}
	leaveUser, err := s.users.Enter(waiting, userID)
	if err != nil {
		return nil, busy(err)
	}
	leaveAll, err := s.all.Enter(waiting, struct{}{})
	if err != nil {
		leaveUser()
		return nil, busy(err)
	}
	return func() { leaveAll(); leaveUser() }, nil
}

// Idle tells whether no request holds or waits for a place.
func (s *Shared) Idle() bool { return s.users.Keys() == 0 && s.all.Keys() == 0 }
