package dbaccount

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Work that outlives its caller keeps the caller's identity, loses its
// cancellation, and counts from its start or its scheduling to its end,
// whichever starter began it.
func TestDetachedWork(t *testing.T) {
	parent, cancel := context.WithCancel(As(t.Context(), uuid.NewString()))
	work := Detach(parent)
	cancel()
	if work.Err() != nil || wanted(work) != wanted(parent) || wanted(work).account == "" {
		t.Fatalf("detached context: %v, identity %+v", work.Err(), wanted(work))
	}

	before := DetachedWork()
	type seen struct {
		who identity
		err error
	}
	release, done := make(chan struct{}), make(chan seen, 4)
	report := func(ctx context.Context) { done <- seen{wanted(ctx), ctx.Err()} }
	// The starters take the context of the caller as it is, here an ended request.
	Go(parent, func(ctx context.Context) {
		<-release
		report(ctx)
	})
	GoManaged(parent, "detached-work-"+uuid.NewString(), func(ctx context.Context) {
		<-release
		report(ctx)
	})
	shutdown.Go("detached-work-"+uuid.NewString(), func(ctx context.Context) {
		<-release
		report(InheritWork(ctx, parent))
	})
	stopped := After(parent, time.Hour, func(context.Context) { t.Error("stopped work ran") })
	After(parent, time.Millisecond, report)
	if got := DetachedWork() - before; got != 5 {
		t.Fatalf("%d pieces of work counted after start, want 5", got)
	}
	if !stopped.Stop() || stopped.Stop() {
		t.Fatal("scheduled work stops once")
	}
	close(release)
	for range 4 {
		if got := <-done; got.who != wanted(parent) || got.err != nil {
			t.Fatalf("work ran as %+v with %v", got.who, got.err)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); DetachedWork() != before; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d pieces of work still counted", DetachedWork()-before)
		}
	}
}
