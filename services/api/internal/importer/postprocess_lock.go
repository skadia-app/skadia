package importer

import (
	"context"
	"fmt"
	"sync"
)

// maxConcurrentPostProcess bounds post-processing per API process. Hot folder
// imports share these slots but run at most
// shadowfs.MaxConcurrentHotfolderImports at a time; the rest stays free for
// uploads and platform imports.
const maxConcurrentPostProcess = 8

type keyedLockEntry struct {
	ch   chan struct{}
	refs int
}

type keyedActivityLocker struct {
	mu      sync.Mutex
	entries map[string]*keyedLockEntry
}

func newKeyedActivityLocker() *keyedActivityLocker {
	return &keyedActivityLocker{
		entries: make(map[string]*keyedLockEntry),
	}
}

func (l *keyedActivityLocker) lock(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	entry, ok := l.entries[key]
	if !ok {
		entry = &keyedLockEntry{ch: make(chan struct{}, 1)}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	select {
	case entry.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.ch
				l.mu.Lock()
				entry.refs--
				if entry.refs == 0 {
					delete(l.entries, key)
				}
				l.mu.Unlock()
			})
		}, nil
	case <-ctx.Done():
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
		return nil, ctx.Err()
	}
}

var (
	postProcessActivityLocker = newKeyedActivityLocker()
	postProcessGlobalSem      = make(chan struct{}, maxConcurrentPostProcess)
)

// acquirePostProcessLocks serializes concurrent PostProcess / StrategyReplaceAll
// operations on the same activity in-process first (consuming zero DB
// connections for same-activity waiters), bounds global in-process concurrency
// well below pgxpool MaxConns to prevent pool starvation deadlocks, and then
// acquires the cross-replica PostgreSQL session advisory lock.
func (s *Service) acquirePostProcessLocks(ctx context.Context, activityID string) (func(), error) {
	unlockLocal, err := postProcessActivityLocker.lock(ctx, activityID)
	if err != nil {
		return nil, fmt.Errorf("postprocess local lock: %w", err)
	}

	select {
	case postProcessGlobalSem <- struct{}{}:
	case <-ctx.Done():
		unlockLocal()
		return nil, fmt.Errorf("postprocess concurrency gate: %w", ctx.Err())
	}

	unlockDB, err := s.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		<-postProcessGlobalSem
		unlockLocal()
		return nil, fmt.Errorf("postprocess lock: %w", err)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			unlockDB()
			<-postProcessGlobalSem
			unlockLocal()
		})
	}, nil
}
