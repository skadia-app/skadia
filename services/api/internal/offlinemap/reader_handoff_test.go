package offlinemap

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// handoffObject can delay a normal eviction close after its cache lock is released.
type handoffObject struct {
	*memObject
	closes      atomic.Int32
	closing     chan struct{}
	finishClose <-chan struct{}
}

func (o *handoffObject) Close() error {
	o.closes.Add(1)
	if o.closing != nil {
		close(o.closing)
		<-o.finishClose
	}
	return o.memObject.Close()
}

type archiveHandoffResult struct {
	archive *Archive
	release func()
	err     error
}

func acquireForHandoff(c *ArchiveCache, ctx context.Context, id string, open func(context.Context) (Object, error)) <-chan archiveHandoffResult {
	result := make(chan archiveHandoffResult, 1)
	go func() {
		a, release, err := c.Acquire(ctx, id, open)
		result <- archiveHandoffResult{a, release, err}
	}()
	return result
}

// Done is evaluated only after the caller joins the existing load. Holding it
// delays delivery without relying on scheduler timing or sleeping.
type handoffWaitContext struct {
	context.Context
	joined chan struct{}
	resume <-chan struct{}
	once   sync.Once
}

func (c *handoffWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.joined) })
	<-c.resume
	return c.Context.Done()
}

func assertHandoffReadable(t *testing.T, r archiveHandoffResult) {
	t.Helper()
	if r.err != nil {
		t.Fatal(r.err)
	}
	data, found, err := r.archive.Tile(t.Context(), 0, nil)
	if err != nil || !found || len(data) == 0 {
		t.Fatalf("acquired tile: found=%v err=%v", found, err)
	}
}

func TestArchiveCache_HandoffSurvivesEvictionBeforeReturn(t *testing.T) {
	data := buildTestArchive(t, zoomTiles(0, 0, 0, 0), testArchiveOptions{})
	c := NewArchiveCache(1)
	defer c.Purge()
	previousClose := make(chan struct{})
	allowPreviousClose := sync.OnceFunc(func() { close(previousClose) })
	defer allowPreviousClose()
	previous := &handoffObject{memObject: newMemObject(data), closing: make(chan struct{}), finishClose: previousClose}
	_, release, err := c.Acquire(t.Context(), "previous", func(context.Context) (Object, error) { return previous, nil })
	if err != nil {
		t.Fatal(err)
	}
	release()

	openDone := make(chan struct{})
	allowOpen := sync.OnceFunc(func() { close(openDone) })
	defer allowOpen()
	opened := make(chan struct{})
	var opens atomic.Int32
	current := &handoffObject{memObject: newMemObject(data)}
	open := func(context.Context) (Object, error) {
		if opens.Add(1) != 1 {
			return nil, errors.New("archive reopened during handoff")
		}
		close(opened)
		<-openDone
		return current, nil
	}
	leaderDone := acquireForHandoff(c, t.Context(), "current", open)
	<-opened
	waiterResume := make(chan struct{})
	allowWaiter := sync.OnceFunc(func() { close(waiterResume) })
	defer allowWaiter()
	waiterCtx := &handoffWaitContext{Context: t.Context(), joined: make(chan struct{}), resume: waiterResume}
	waiterDone := acquireForHandoff(c, waiterCtx, "current", open)
	<-waiterCtx.joined
	allowOpen()
	<-previous.closing // current is published; its leader is still inside eviction cleanup.

	_, releaseNext, err := c.Acquire(t.Context(), "next", func(context.Context) (Object, error) { return newMemObject(data), nil })
	if err != nil {
		t.Fatal(err)
	}
	releaseNext() // current is now evicted before either original receiver returned.
	if current.closed.Load() {
		t.Fatal("archive closed before the load receivers acquired it")
	}
	allowPreviousClose()
	leader := <-leaderDone
	assertHandoffReadable(t, leader)
	leader.release()
	if current.closed.Load() {
		t.Fatal("archive closed while its registered waiter was pending")
	}
	allowWaiter()
	waiter := <-waiterDone
	assertHandoffReadable(t, waiter)
	waiter.release()
	waiter.release() // a receiver owns exactly one idempotently released reference.
	if opens.Load() != 1 || current.closes.Load() != 1 {
		t.Fatalf("opens=%d closes=%d, want one each", opens.Load(), current.closes.Load())
	}
	if n, b := c.Stats(); n != 1 || b != 1 {
		t.Fatalf("cache size = %d / %d", n, b)
	}
}

func TestArchiveCache_CacheHitRetainsUntilRelease(t *testing.T) {
	data := buildTestArchive(t, zoomTiles(0, 0, 0, 0), testArchiveOptions{})
	c := NewArchiveCache(1)
	defer c.Purge()
	obj := &handoffObject{memObject: newMemObject(data)}
	var opens int
	open := func(context.Context) (Object, error) { opens++; return obj, nil }
	_, first, err := c.Acquire(t.Context(), "same", open)
	if err != nil {
		t.Fatal(err)
	}
	first()
	a, release, err := c.Acquire(t.Context(), "same", open)
	if err != nil {
		t.Fatal(err)
	}
	c.Forget("same")
	assertHandoffReadable(t, archiveHandoffResult{a, release, nil})
	release()
	if opens != 1 || obj.closes.Load() != 1 {
		t.Fatalf("opens=%d closes=%d", opens, obj.closes.Load())
	}
}

func TestArchiveCache_CancelledWaiterReleasesFlight(t *testing.T) {
	data := buildTestArchive(t, zoomTiles(0, 0, 0, 0), testArchiveOptions{})
	c := NewArchiveCache(1)
	defer c.Purge()
	opened, finish := make(chan struct{}), make(chan struct{})
	allowOpen := sync.OnceFunc(func() { close(finish) })
	defer allowOpen()
	obj := &handoffObject{memObject: newMemObject(data)}
	var opens atomic.Int32
	open := func(context.Context) (Object, error) {
		opens.Add(1)
		close(opened)
		<-finish
		return obj, nil
	}
	leaderDone := acquireForHandoff(c, t.Context(), "same", open)
	<-opened
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resume := make(chan struct{})
	allowWaiter := sync.OnceFunc(func() { close(resume) })
	defer allowWaiter()
	waiterCtx := &handoffWaitContext{Context: ctx, joined: make(chan struct{}), resume: resume}
	waiterDone := acquireForHandoff(c, waiterCtx, "same", open)
	<-waiterCtx.joined
	allowWaiter()
	cancel()
	if r := <-waiterDone; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("waiter: %v", r.err)
	}
	allowOpen()
	leader := <-leaderDone
	assertHandoffReadable(t, leader)
	c.Forget("same")
	leader.release()
	if opens.Load() != 1 || obj.closes.Load() != 1 {
		t.Fatalf("opens=%d closes=%d", opens.Load(), obj.closes.Load())
	}
}

func TestArchiveCache_PurgeDuringOpenRejectsReceivers(t *testing.T) {
	data := buildTestArchive(t, zoomTiles(0, 0, 0, 0), testArchiveOptions{})
	c := NewArchiveCache(1)
	defer c.Purge()
	opened, finish := make(chan struct{}), make(chan struct{})
	allowOpen := sync.OnceFunc(func() { close(finish) })
	defer allowOpen()
	obj := &handoffObject{memObject: newMemObject(data)}
	var opens atomic.Int32
	open := func(context.Context) (Object, error) {
		opens.Add(1)
		close(opened)
		<-finish
		return obj, nil
	}
	leaderDone := acquireForHandoff(c, t.Context(), "same", open)
	<-opened
	resume := make(chan struct{})
	allowWaiter := sync.OnceFunc(func() { close(resume) })
	defer allowWaiter()
	waiterCtx := &handoffWaitContext{Context: t.Context(), joined: make(chan struct{}), resume: resume}
	waiterDone := acquireForHandoff(c, waiterCtx, "same", open)
	<-waiterCtx.joined
	c.Purge()
	allowOpen()
	allowWaiter()
	for _, done := range []<-chan archiveHandoffResult{leaderDone, waiterDone} {
		if r := <-done; !errors.Is(r.err, errCacheClosed) || r.archive != nil || r.release != nil {
			t.Fatalf("receiver after purge: archive=%v release=%v err=%v", r.archive != nil, r.release != nil, r.err)
		}
	}
	if _, _, err := c.Acquire(t.Context(), "later", open); !errors.Is(err, errCacheClosed) {
		t.Fatalf("late acquire: %v", err)
	}
	if n, b := c.Stats(); n != 0 || b != 0 {
		t.Fatalf("purged cache size = %d / %d", n, b)
	}
	if opens.Load() != 1 || obj.closes.Load() != 1 {
		t.Fatalf("opens=%d closes=%d", opens.Load(), obj.closes.Load())
	}
}

func TestArchiveCache_LiveWaiterRetriesCancelledLeader(t *testing.T) {
	data := buildTestArchive(t, zoomTiles(0, 0, 0, 0), testArchiveOptions{})
	c := NewArchiveCache(1)
	defer c.Purge()
	leaderCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opened := make(chan struct{})
	var opens atomic.Int32
	obj := &handoffObject{memObject: newMemObject(data)}
	open := func(ctx context.Context) (Object, error) {
		if opens.Add(1) == 1 {
			close(opened)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return obj, nil
	}
	leaderDone := acquireForHandoff(c, leaderCtx, "same", open)
	<-opened
	resume := make(chan struct{})
	allowWaiter := sync.OnceFunc(func() { close(resume) })
	defer allowWaiter()
	waiterCtx := &handoffWaitContext{Context: t.Context(), joined: make(chan struct{}), resume: resume}
	waiterDone := acquireForHandoff(c, waiterCtx, "same", open)
	<-waiterCtx.joined
	cancel()
	if r := <-leaderDone; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("leader: %v", r.err)
	}
	allowWaiter()
	waiter := <-waiterDone
	assertHandoffReadable(t, waiter)
	c.Purge()
	waiter.release()
	if opens.Load() != 2 || obj.closes.Load() != 1 {
		t.Fatalf("opens=%d closes=%d", opens.Load(), obj.closes.Load())
	}
}

func TestArchiveCache_PendingWaiterAfterPublication(t *testing.T) {
	for _, action := range []string{"cancel", "purge"} {
		t.Run(action, func(t *testing.T) {
			data := buildTestArchive(t, zoomTiles(0, 0, 0, 0), testArchiveOptions{})
			c := NewArchiveCache(1)
			defer c.Purge()
			opened, finish := make(chan struct{}), make(chan struct{})
			allowOpen := sync.OnceFunc(func() { close(finish) })
			defer allowOpen()
			obj := &handoffObject{memObject: newMemObject(data)}
			var opens atomic.Int32
			open := func(context.Context) (Object, error) {
				opens.Add(1)
				close(opened)
				<-finish
				return obj, nil
			}
			leaderDone := acquireForHandoff(c, t.Context(), "same", open)
			<-opened
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			resume := make(chan struct{})
			allowWaiter := sync.OnceFunc(func() { close(resume) })
			defer allowWaiter()
			waiterCtx := &handoffWaitContext{Context: ctx, joined: make(chan struct{}), resume: resume}
			waiterDone := acquireForHandoff(c, waiterCtx, "same", open)
			<-waiterCtx.joined
			allowOpen()
			leader := <-leaderDone
			assertHandoffReadable(t, leader)
			c.Forget("same")
			leader.release()
			if obj.closed.Load() {
				t.Fatal("published result lost its pending receiver's reference")
			}
			want := context.Canceled
			if action == "cancel" {
				cancel()
			} else {
				c.Purge()
				want = errCacheClosed
			}
			allowWaiter()
			if r := <-waiterDone; !errors.Is(r.err, want) || r.archive != nil || r.release != nil {
				t.Fatalf("pending waiter: archive=%v release=%v err=%v", r.archive != nil, r.release != nil, r.err)
			}
			if opens.Load() != 1 || obj.closes.Load() != 1 {
				t.Fatalf("opens=%d closes=%d", opens.Load(), obj.closes.Load())
			}
			if n, b := c.Stats(); n != 0 || b != 0 {
				t.Fatalf("cache size = %d / %d", n, b)
			}
		})
	}
}
