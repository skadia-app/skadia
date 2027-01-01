package mcpserver

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	maxPlaces         = 4
	maxWait           = 10 * time.Second
	maxWaitingAccount = 8
)

var errBusy = errors.New("no place became free")

// places limits how many requests from outside run at once in this process,
// so that they never take more than half of the connections the assistant
// reads through, and one account never takes more than half of the places.
type places struct {
	total, perAccount int

	mu       sync.Mutex
	running  map[string]int
	used     int
	alone    bool
	waiting  []*waiter
	queuedBy map[string]int
}

// waiter is a request without a place. A call that runs alone waits for its
// turn without holding a place meanwhile.
type waiter struct {
	account string
	alone   bool
	// granted is closed, under the lock, when the request gets its place.
	granted chan struct{}
}

func newPlaces(readerConnections int) *places {
	total := min(maxPlaces, max(1, readerConnections/2))
	return &places{
		total: total, perAccount: max(1, total/2),
		running: map[string]int{}, queuedBy: map[string]int{},
	}
}

// take waits for a place. The caller gives it back with release once its work
// is over, also if nobody waits for the answer any more.
func (p *places) take(ctx context.Context, account string, alone bool) (release func(), err error) {
	w := &waiter{account: account, alone: alone, granted: make(chan struct{})}
	if !p.enqueue(w) {
		return nil, errBusy
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-w.granted:
	case <-timer.C:
		err = errBusy
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil && p.withdraw(w) {
		return nil, err
	}
	// Granted, perhaps in the moment the wait ended.
	return func() { p.release(w) }, nil
}

func (p *places) enqueue(w *waiter) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waiting = append(p.waiting, w)
	p.queuedBy[w.account]++
	p.grant()
	select {
	case <-w.granted:
		return true
	default:
	}
	if p.queuedBy[w.account] > maxWaitingAccount {
		p.remove(w)
		return false
	}
	return true
}

// withdraw ends a wait. It reports false if the place was granted already.
func (p *places) withdraw(w *waiter) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.waiting, w) {
		return false
	}
	p.remove(w)
	return true
}

func (p *places) release(w *waiter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used--
	count(p.running, w.account, -1)
	if w.alone {
		p.alone = false
	}
	p.grant()
}

// grant gives the free places to the requests that wait longest and may run
// now. One that has to wait for its own account or for a call that runs alone
// does not hold up the others.
func (p *places) grant() {
	for _, w := range slices.Clone(p.waiting) {
		if p.used >= p.total {
			return
		}
		if p.running[w.account] >= p.perAccount || w.alone && p.alone {
			continue
		}
		p.remove(w)
		p.used++
		count(p.running, w.account, 1)
		p.alone = p.alone || w.alone
		close(w.granted)
	}
}

func (p *places) remove(w *waiter) {
	p.waiting = slices.DeleteFunc(p.waiting, func(other *waiter) bool { return other == w })
	count(p.queuedBy, w.account, -1)
}

func count(by map[string]int, account string, change int) {
	if by[account] += change; by[account] == 0 {
		delete(by, account)
	}
}
