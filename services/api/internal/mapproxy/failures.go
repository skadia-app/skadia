package mapproxy

import (
	"sync"
	"time"
)

// repeatTime is how long the same failure of a server counts as repeated.
const repeatTime = time.Minute

// failureLog tells new failures from repeated ones, so that the reason is logged
// once and not for each of the many tiles of a map. The request log still has a
// line for every tile.
type failureLog struct {
	mu    sync.Mutex
	first map[failureKind]time.Time
	now   func() time.Time
}

type failureKind struct {
	server, code, layer string
	status              int
}

func newFailureLog() *failureLog {
	return &failureLog{first: map[failureKind]time.Time{}, now: time.Now}
}

// repeated reports whether the server failed in the same way less than
// repeatTime ago, and remembers the failure otherwise.
func (l *failureLog) repeated(failure *Error) bool {
	kind := failureKind{server: failure.Server, code: failure.Code, layer: failure.layer, status: failure.UpstreamStatus}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if first, ok := l.first[kind]; ok && now.Sub(first) < repeatTime {
		return true
	}
	for other, first := range l.first {
		if now.Sub(first) >= repeatTime {
			delete(l.first, other)
		}
	}
	l.first[kind] = now
	return false
}
