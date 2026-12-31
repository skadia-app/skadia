package shutdown

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Manager owns its own WaitGroup, cancel-map, and closed flag.
// All methods are safe for concurrent use.
//
// Design invariants:
//
//  1. mu (RWMutex) gates every wg.Add call (RLock in Go) and every wg.Wait
//     call (Lock in Reset), so wg.Add and wg.Wait are never concurrent.
//
//  2. Shutdown spawns a goroutine to call wg.Wait. That goroutine captures
//     the *wgHolder at call time. Reset swaps in a fresh *wgHolder, so
//     subsequent Go/Reset calls operate on an independent WaitGroup; the
//     Shutdown goroutine may still be draining the old one without any data
//     race.
//
//  3. The package-level functions delegate to defaultManager, preserving the
//     existing API for production callers. Tests can create isolated Managers
//     with NewManager().
type Manager struct {
	mu      sync.RWMutex
	cancels sync.Map
	wg      atomic.Pointer[sync.WaitGroup]
	closed  atomic.Bool
}

// NewManager returns a ready-to-use Manager.
func NewManager() *Manager {
	m := &Manager{}
	m.wg.Store(&sync.WaitGroup{})
	return m
}

// currentWG returns the active WaitGroup pointer (for callers that need to
// capture it before a potential Reset swap).
func (m *Manager) currentWG() *sync.WaitGroup {
	return m.wg.Load()
}

// work counts what Go started and Track announced until it ends, in every
// Manager of the process.
var work atomic.Int64

// Work is the number of pieces of work that a request, a job or a timer
// began and that have not ended yet. Shutdown does not look at it; the
// number is for tests that have to see the work of a request finished.
func Work() int64 { return work.Load() }

// Track counts one piece of work that runs outside a Manager until done is
// called. done may be called more than once.
func Track() (done func()) {
	work.Add(1)
	var once sync.Once
	return func() { once.Do(func() { work.Add(-1) }) }
}

// Go registers and launches fn as a background goroutine tracked by the
// Manager. The context passed to fn is cancelled when Cancel(id), Shutdown,
// or Reset is called. fn counts as work (Work) until it returns.
//
// If the Manager is shut down, fn still runs but receives an already-cancelled
// context. The goroutine is NOT added to the WaitGroup in this case — Shutdown
// no longer needs to drain it, and adding it after Shutdown's wg.Wait starts
// would cause a race.
//
// Race-safety: RLock is held across the closed-check + cancels.Store + wg.Add
// sequence. Shutdown holds the write lock across closed.Store + cancels.Range,
// so the two sequences are mutually exclusive:
//   - Any Go call holding RLock before Shutdown's Lock will finish its
//     wg.Add before Shutdown releases the lock, and its cancel is in the
//     map before Range runs — guaranteed cancellation.
//   - Any Go call that acquires RLock after Shutdown releases the lock will
//     see closed=true, cancel immediately, and skip wg.Add — no race with
//     the ongoing wg.Wait.
func (m *Manager) Go(id string, fn func(ctx context.Context)) {
	done := Track()
	m.Service(id, func(ctx context.Context) {
		defer done()
		fn(ctx)
	})
}

// Service is Go for what belongs to the process and not to a request: a
// loop that runs until shutdown, or a step of the start. It is cancelled and
// awaited like the work of Go, and it does not count as work.
func (m *Manager) Service(id string, fn func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())

	// RLock covers the entire closed-check + cancels.Store + wg.Add
	// sequence. Shutdown holds the write lock across closed.Store +
	// cancels.Range, so no cancel can slip through the gap.
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.closed.Load() {
		// Already shut down: run fn with a cancelled context but do not
		// track it in the WaitGroup. Shutdown's wg.Wait may already be
		// running; adding to the WaitGroup now would race with it.
		// The cancel is not stored in the map — it is already cancelled
		// and Shutdown will not call Range again.
		cancel()
		go fn(ctx)
		return
	}

	m.cancels.Store(id, cancel)

	wg := m.currentWG()
	wg.Go(func() {
		defer m.cancels.Delete(id)
		defer cancel()
		fn(ctx)
	})
}

// IsClosed reports whether Shutdown has been called on the Manager.
func (m *Manager) IsClosed() bool {
	return m.closed.Load()
}

// Cancel cancels the goroutine registered under id, if any.
func (m *Manager) Cancel(id string) {
	if val, ok := m.cancels.Load(id); ok {
		val.(context.CancelFunc)()
	}
}

// Shutdown cancels all goroutines and waits up to timeout for them to finish.
// Returns true if all goroutines exited within the timeout.
//
// When the timeout fires, a background goroutine may still be draining the
// WaitGroup. That goroutine captures the WaitGroup pointer at call time and
// is therefore not affected by a subsequent Reset.
//
// Race-safety: the write lock is held across closed.Store + cancels.Range so
// that no concurrent Go call can store a new cancel entry between those two
// operations. Any Go call that acquired RLock before Shutdown's Lock will have
// finished storing its cancel before Range runs (and will see closed=true and
// cancel immediately). Any Go call that tries to acquire RLock after Shutdown's
// Lock will see closed=true and cancel before storing, so it is also covered.
func (m *Manager) Shutdown(timeout time.Duration) bool {
	m.mu.Lock()
	m.closed.Store(true)
	m.cancels.Range(func(_, value any) bool {
		value.(context.CancelFunc)()
		return true
	})
	m.mu.Unlock()

	// Capture current WaitGroup; Reset may swap it out before this goroutine
	// finishes, and that is fine — they operate on independent objects.
	wg := m.currentWG()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		slog.Info("shutdown: all background jobs finished")
		return true
	case <-time.After(timeout):
		slog.Warn("shutdown: background jobs did not finish in time", "timeout", timeout)
		return false
	}
}

// Reset cancels all running goroutines, waits for them to finish, clears the
// cancel map, and resets the Manager for reuse (e.g. in tests).
//
// Race-safety: the write lock is held across wg.Wait + WaitGroup swap +
// closed.Store(false), so no concurrent Go call can call wg.Add on the old
// WaitGroup after Wait has returned.
func (m *Manager) Reset() {
	// Cancel all goroutines before acquiring the write lock so they can make
	// progress and finish promptly.
	m.cancels.Range(func(_, value any) bool {
		value.(context.CancelFunc)()
		return true
	})

	// Write-lock: blocks concurrent Go calls from calling wg.Add until we are
	// done swapping the WaitGroup.
	m.mu.Lock()
	defer m.mu.Unlock()

	// Drain the current WaitGroup.
	m.currentWG().Wait()

	// Clear the cancel map.
	m.cancels.Range(func(key, _ any) bool {
		m.cancels.Delete(key)
		return true
	})

	// Swap in a fresh WaitGroup so that any lingering Shutdown goroutine
	// (still blocked on the old WaitGroup after a timeout) operates on an
	// independent object and cannot race with future Go/Reset calls.
	m.wg.Store(&sync.WaitGroup{})

	m.closed.Store(false)
}

// ---------------------------------------------------------------------------
// Package-level default — backward-compatible API
// ---------------------------------------------------------------------------

var defaultManager = NewManager()

// Go launches fn as a background goroutine in the default Manager.
func Go(id string, fn func(ctx context.Context)) {
	defaultManager.Go(id, fn)
}

// Service launches fn in the default Manager without counting it as work.
func Service(id string, fn func(ctx context.Context)) {
	defaultManager.Service(id, fn)
}

// Cancel cancels the goroutine registered under id in the default Manager.
func Cancel(id string) {
	defaultManager.Cancel(id)
}

// Shutdown cancels all goroutines in the default Manager and waits up to
// timeout for them to finish.
func Shutdown(timeout time.Duration) bool {
	return defaultManager.Shutdown(timeout)
}

// IsClosed reports whether Shutdown has been called on the default Manager.
func IsClosed() bool {
	return defaultManager.IsClosed()
}

// Reset cancels all goroutines in the default Manager, waits for them to
// finish, and resets the state for reuse (e.g. in tests).
func Reset() {
	defaultManager.Reset()
}
