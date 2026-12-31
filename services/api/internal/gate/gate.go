// Package gate limits how many requests run at the same time.
package gate

import (
	"context"
	"errors"
	"sync"
)

// ErrFull is returned if no further request may wait.
var ErrFull = errors.New("gate: too many requests are waiting")

// Gate lets a limited number of requests per key through at the same time. The
// others wait for their turn.
type Gate[Key comparable] struct {
	limit, waiting int
	mu             sync.Mutex
	entries        map[Key]*entry
}

type entry struct {
	slots chan struct{}
	users int // requests that hold or wait for a slot, guarded by Gate.mu
}

// Unlimited as the number of waiting requests lets all of them wait.
const Unlimited = -1

// New returns a gate for limit requests per key, while at most waiting others
// wait.
func New[Key comparable](limit, waiting int) *Gate[Key] {
	return &Gate[Key]{limit: limit, waiting: waiting, entries: map[Key]*entry{}}
}

// Enter waits for a slot, or returns the error of ctx, or ErrFull at once. The
// caller must call leave once.
func (g *Gate[Key]) Enter(ctx context.Context, key Key) (leave func(), err error) {
	g.mu.Lock()
	e := g.entries[key]
	if e == nil {
		e = &entry{slots: make(chan struct{}, g.limit)}
		g.entries[key] = e
	}
	if g.waiting != Unlimited && e.users >= g.limit+g.waiting {
		g.mu.Unlock()
		return nil, ErrFull
	}
	e.users++
	g.mu.Unlock()
	forget := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if e.users--; e.users == 0 {
			delete(g.entries, key)
		}
	}
	select {
	case e.slots <- struct{}{}:
		return func() { <-e.slots; forget() }, nil
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}

// Keys returns the number of keys with a request that holds or waits for a slot.
func (g *Gate[Key]) Keys() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.entries)
}
