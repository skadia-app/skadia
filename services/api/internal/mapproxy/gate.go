package mapproxy

import (
	"context"
	"sync"
)

// gate lets a limited number of requests per key through at the same time. The
// others wait for their turn.
type gate[Key comparable] struct {
	limit   int
	mu      sync.Mutex
	entries map[Key]*gateEntry
}

type gateEntry struct {
	slots chan struct{}
	users int // requests that hold or wait for a slot, guarded by gate.mu
}

func newGate[Key comparable](limit int) *gate[Key] {
	return &gate[Key]{limit: limit, entries: map[Key]*gateEntry{}}
}

// enter waits for a slot, or returns the error of ctx. The caller must call
// leave once.
func (g *gate[Key]) enter(ctx context.Context, key Key) (leave func(), err error) {
	g.mu.Lock()
	entry := g.entries[key]
	if entry == nil {
		entry = &gateEntry{slots: make(chan struct{}, g.limit)}
		g.entries[key] = entry
	}
	entry.users++
	g.mu.Unlock()
	forget := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if entry.users--; entry.users == 0 {
			delete(g.entries, key)
		}
	}
	select {
	case entry.slots <- struct{}{}:
		return func() { <-entry.slots; forget() }, nil
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}
