package mapproxy

import (
	"sync"
	"time"
)

const (
	// After pauseAfter failures in a row there are no requests for pauseTime, so
	// that they do not pile up.
	pauseAfter = 3
	pauseTime  = 30 * time.Second
	// forgetTime is how long a failure counts as the one before the next.
	forgetTime = 5 * time.Minute
)

// pauses remembers what failed several times in a row.
type pauses[Key comparable] struct {
	now func() time.Time

	mu      sync.Mutex
	failing map[Key]failureRow
}

type failureRow struct {
	length      int
	last        time.Time
	pausedUntil time.Time
}

func newPauses[Key comparable]() *pauses[Key] {
	return &pauses[Key]{now: time.Now, failing: map[Key]failureRow{}}
}

// rest returns how long the pause still lasts, 0 without one.
func (p *pauses[Key]) rest(key Key) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return max(0, p.failing[key].pausedUntil.Sub(p.now()))
}

func (p *pauses[Key]) failed(key Key) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for other, row := range p.failing {
		if now.Sub(row.last) >= forgetTime {
			delete(p.failing, other)
		}
	}
	row := p.failing[key]
	row.last = now
	// After a pause, one more failure is enough for the next.
	if row.length++; row.length >= pauseAfter {
		row.pausedUntil = now.Add(pauseTime)
	}
	p.failing[key] = row
}

func (p *pauses[Key]) worked(key Key) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.failing, key)
}
