package offlinemap

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestByteLRU_StaysWithinBound(t *testing.T) {
	var evicted []int
	c := newByteLRU[int, string](100, func(k int, _ string) { evicted = append(evicted, k) })
	for i := range 10 {
		c.add(i, "v", 30)
		if _, b := c.stats(); b > 100 {
			t.Fatalf("after add %d: %d bytes > 100", i, b)
		}
	}
	n, b := c.stats()
	if n != 3 || b != 90 {
		t.Fatalf("stats = %d entries, %d bytes; want 3, 90", n, b)
	}
	if len(evicted) != 7 || evicted[0] != 0 || evicted[6] != 6 {
		t.Fatalf("evicted = %v; want 0..6 in order", evicted)
	}
}

func TestByteLRU_EvictsLeastRecentlyUsed(t *testing.T) {
	c := newByteLRU[string, int](3, nil)
	c.add("a", 1, 1)
	c.add("b", 2, 1)
	c.add("c", 3, 1)
	if _, ok := c.get("a"); !ok { // a becomes most recent
		t.Fatal("a missing")
	}
	c.add("d", 4, 1) // evicts b
	if _, ok := c.get("b"); ok {
		t.Fatal("b should be evicted")
	}
	for _, k := range []string{"a", "c", "d"} {
		if _, ok := c.get(k); !ok {
			t.Fatalf("%s missing", k)
		}
	}
}

func TestByteLRU_OversizeAndReplace(t *testing.T) {
	var evicted []string
	c := newByteLRU[string, int](10, func(k string, _ int) { evicted = append(evicted, k) })
	c.add("big", 1, 11)
	if _, ok := c.get("big"); ok {
		t.Fatal("oversize entry must not be cached")
	}
	if len(evicted) != 1 || evicted[0] != "big" {
		t.Fatalf("oversize entry not handed to onEvict: %v", evicted)
	}
	c.add("k", 1, 4)
	c.add("k", 2, 6)
	if v, _ := c.get("k"); v != 2 {
		t.Fatalf("replace: got %d", v)
	}
	if _, b := c.stats(); b != 6 {
		t.Fatalf("bytes after replace = %d, want 6", b)
	}
	c.remove("k")
	if n, b := c.stats(); n != 0 || b != 0 {
		t.Fatalf("after remove: %d, %d", n, b)
	}
}

func TestByteLRU_GetOrLoadDedupesConcurrentLoads(t *testing.T) {
	c := newByteLRU[int, int](1<<20, nil)
	var loads atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			v, err := c.getOrLoad(context.Background(), 7, func(context.Context) (int, int64, error) {
				loads.Add(1)
				<-release
				return 49, 8, nil
			})
			if err != nil || v != 49 {
				t.Errorf("getOrLoad = %d, %v", v, err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("loads = %d, want 1", n)
	}
}

func TestByteLRU_GetOrLoadErrorsAreNotCached(t *testing.T) {
	c := newByteLRU[int, int](100, nil)
	boom := errors.New("boom")
	if _, err := c.getOrLoad(context.Background(), 1, func(context.Context) (int, int64, error) { return 0, 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	v, err := c.getOrLoad(context.Background(), 1, func(context.Context) (int, int64, error) { return 5, 1, nil })
	if err != nil || v != 5 {
		t.Fatalf("second load = %d, %v", v, err)
	}
}

func TestByteLRU_GetOrLoadPanicBecomesError(t *testing.T) {
	c := newByteLRU[int, int](100, nil)
	_, err := c.getOrLoad(context.Background(), 1, func(context.Context) (int, int64, error) { panic("bad tile") })
	if err == nil {
		t.Fatal("want an error from a panicking load")
	}
	// The key is not stuck in flight.
	v, err := c.getOrLoad(context.Background(), 1, func(context.Context) (int, int64, error) { return 3, 1, nil })
	if err != nil || v != 3 {
		t.Fatalf("after panic: %d, %v", v, err)
	}
}

// A waiter must not inherit the cancellation of the caller that started the
// load: it loads itself.
func TestByteLRU_WaiterRetriesAfterLeaderCancelled(t *testing.T) {
	c := newByteLRU[int, int](100, nil)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	started := make(chan struct{})
	leaderDone := make(chan error, 1)
	go func() {
		_, err := c.getOrLoad(leaderCtx, 1, func(ctx context.Context) (int, int64, error) {
			close(started)
			<-ctx.Done()
			return 0, 0, ctx.Err()
		})
		leaderDone <- err
	}()
	<-started
	waiterDone := make(chan int, 1)
	go func() {
		v, err := c.getOrLoad(context.Background(), 1, func(context.Context) (int, int64, error) { return 11, 1, nil })
		if err != nil {
			t.Errorf("waiter: %v", err)
		}
		waiterDone <- v
	}()
	time.Sleep(10 * time.Millisecond)
	cancelLeader()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v", err)
	}
	if v := <-waiterDone; v != 11 {
		t.Fatalf("waiter value = %d, want 11", v)
	}
}

func TestByteLRU_WaiterStopsWithOwnContext(t *testing.T) {
	c := newByteLRU[int, int](100, nil)
	block := make(chan struct{})
	defer close(block)
	started := make(chan struct{})
	go func() {
		_, _ = c.getOrLoad(context.Background(), 1, func(context.Context) (int, int64, error) {
			close(started)
			<-block
			return 1, 1, nil
		})
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.getOrLoad(ctx, 1, func(context.Context) (int, int64, error) { return 2, 1, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
}

func TestByteLRU_CloseHandsLaterInsertsToOnEvict(t *testing.T) {
	var mu sync.Mutex
	var evicted []string
	c := newByteLRU[string, int](100, func(k string, _ int) {
		mu.Lock()
		defer mu.Unlock()
		evicted = append(evicted, k)
	})
	c.add("cached", 1, 1)

	// A load is running while the cache closes.
	started, finish := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := c.getOrLoad(context.Background(), "loading", func(context.Context) (int, int64, error) {
			close(started)
			<-finish
			return 2, 1, nil
		})
		done <- err
	}()
	<-started
	c.close()
	close(finish)
	if err := <-done; err != nil {
		t.Fatalf("running load: %v", err)
	}

	if n, b := c.stats(); n != 0 || b != 0 {
		t.Fatalf("closed cache holds %d entries / %d bytes", n, b)
	}
	mu.Lock()
	got := slices.Clone(evicted)
	mu.Unlock()
	slices.Sort(got)
	if !slices.Equal(got, []string{"cached", "loading"}) {
		t.Fatalf("evicted = %v, want the cached entry and the late insert", got)
	}

	// Later loads and adds are not cached.
	if _, err := c.getOrLoad(context.Background(), "later", func(context.Context) (int, int64, error) {
		t.Error("load ran after close")
		return 0, 0, nil
	}); !errors.Is(err, errCacheClosed) {
		t.Fatalf("getOrLoad after close: %v, want errCacheClosed", err)
	}
	c.add("added", 3, 1)
	if _, ok := c.get("added"); ok {
		t.Fatal("add after close was cached")
	}
	mu.Lock()
	defer mu.Unlock()
	if evicted[len(evicted)-1] != "added" {
		t.Fatalf("add after close not handed to onEvict: %v", evicted)
	}
}
