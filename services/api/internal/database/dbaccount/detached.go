package dbaccount

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// DetachedWork is the number of pieces of work that outlive their caller and
// have not ended yet: what Go and GoManaged started, what After scheduled,
// and every other start through the shutdown manager. Shutdown does not
// look at it; the number is for tests that have to see the work of a
// request finished.
func DetachedWork() int64 { return shutdown.Work() }

// Detach returns the context of work that goes on after its caller has
// returned. It keeps the caller's identity and nothing else of its context.
func Detach(parent context.Context) context.Context {
	return InheritWork(context.Background(), parent)
}

// Go starts work that goes on after its caller has returned. The work gets
// the identity of parent and nothing else of it (Detach): a request that
// ends does not end the work. Shutdown does not wait for it.
func Go(parent context.Context, run func(context.Context)) {
	work, done := Detach(parent), shutdown.Track()
	go func() {
		defer done()
		run(work)
	}()
}

// GoManaged is Go through the shutdown manager: shutdown cancels the work
// and waits for it, and shutdown.Cancel(id) ends it early.
func GoManaged(parent context.Context, id string, run func(context.Context)) {
	shutdown.Go(id, func(worker context.Context) { run(InheritWork(worker, parent)) })
}

// Delayed is work scheduled by After.
type Delayed struct {
	timer *time.Timer
	done  func()
}

// After is Go after a delay. The work counts from now on.
func After(parent context.Context, delay time.Duration, run func(context.Context)) *Delayed {
	work, done := Detach(parent), shutdown.Track()
	return &Delayed{done: done, timer: time.AfterFunc(delay, func() {
		defer done()
		run(work)
	})}
}

// Stop cancels the work unless it has started. It reports whether it did.
func (d *Delayed) Stop() bool {
	stopped := d.timer.Stop()
	if stopped {
		d.done()
	}
	return stopped
}
