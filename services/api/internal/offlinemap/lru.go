package offlinemap

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
)

// byteLRU is a least-recently-used cache bounded by the sum of the sizes its
// entries were added with. It is safe for concurrent use.
//
// getOrLoad runs at most one load per key at a time: concurrent callers of a
// key that is being loaded wait for that load instead of starting their own.
//
// After close the cache holds nothing: getOrLoad fails with errCacheClosed,
// and an entry added later (by a load that was running) goes to onEvict at
// once.
type byteLRU[K comparable, V any] struct {
	maxBytes int64
	onEvict  func(K, V) // called outside the lock for every entry that leaves the cache

	// Optional reference ownership for getOrLoad. retain runs under mu and must
	// not block; release runs outside mu. The cache's reference is independent
	// of the load's handoff reference and each successful caller's reference.
	retain  func(V)
	release func(V)

	mu       sync.Mutex
	bytes    int64
	order    *list.List // front = most recently used; elements hold *lruEntry[K, V]
	items    map[K]*list.Element
	inflight map[K]*lruCall[V]
	closed   bool
}

// errCacheClosed is returned by getOrLoad after close.
var errCacheClosed = errors.New("offlinemap: cache closed")

type lruEntry[K comparable, V any] struct {
	key   K
	value V
	size  int64
}

type lruCall[V any] struct {
	done      chan struct{}
	value     V
	err       error
	receivers int // leader and waiters that have not accepted or abandoned the result
	complete  bool
	held      bool // a reference protects value until the last receiver leaves
}

func newByteLRU[K comparable, V any](maxBytes int64, onEvict func(K, V)) *byteLRU[K, V] {
	return &byteLRU[K, V]{
		maxBytes: maxBytes,
		onEvict:  onEvict,
		order:    list.New(),
		items:    make(map[K]*list.Element),
		inflight: make(map[K]*lruCall[V]),
	}
}

// get returns the cached value for k and marks it as recently used.
func (c *byteLRU[K, V]) get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getLocked(k)
}

func (c *byteLRU[K, V]) getLocked(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruEntry[K, V]).value, true
}

// add stores v under k with the given size. An entry larger than the whole
// cache, or any entry after close, is not stored (and handed to onEvict at
// once). An existing entry of k is replaced.
func (c *byteLRU[K, V]) add(k K, v V, size int64) {
	c.mu.Lock()
	evicted := c.addLocked(k, v, size)
	c.mu.Unlock()
	c.evict(evicted)
}

func (c *byteLRU[K, V]) addLocked(k K, v V, size int64) []*lruEntry[K, V] {
	if size < 0 {
		size = 0
	}
	var evicted []*lruEntry[K, V]
	if el, ok := c.items[k]; ok {
		evicted = append(evicted, c.removeElementLocked(el))
	}
	if size > c.maxBytes || c.closed {
		return append(evicted, &lruEntry[K, V]{key: k, value: v, size: size})
	}
	c.items[k] = c.order.PushFront(&lruEntry[K, V]{key: k, value: v, size: size})
	c.bytes += size
	for c.bytes > c.maxBytes {
		evicted = append(evicted, c.removeElementLocked(c.order.Back()))
	}
	return evicted
}

// remove drops k from the cache.
func (c *byteLRU[K, V]) remove(k K) {
	c.mu.Lock()
	var evicted []*lruEntry[K, V]
	if el, ok := c.items[k]; ok {
		evicted = append(evicted, c.removeElementLocked(el))
	}
	c.mu.Unlock()
	c.evict(evicted)
}

// close drops every entry from the cache and keeps it empty from then on.
func (c *byteLRU[K, V]) close() {
	c.mu.Lock()
	c.closed = true
	evicted := make([]*lruEntry[K, V], 0, len(c.items))
	for c.order.Len() > 0 {
		evicted = append(evicted, c.removeElementLocked(c.order.Back()))
	}
	c.mu.Unlock()
	c.evict(evicted)
}

func (c *byteLRU[K, V]) removeElementLocked(el *list.Element) *lruEntry[K, V] {
	e := c.order.Remove(el).(*lruEntry[K, V])
	delete(c.items, e.key)
	c.bytes -= e.size
	return e
}

func (c *byteLRU[K, V]) evict(entries []*lruEntry[K, V]) {
	if c.onEvict == nil {
		return
	}
	for _, e := range entries {
		c.onEvict(e.key, e.value)
	}
}

// stats returns the number of entries and their summed size.
func (c *byteLRU[K, V]) stats() (entries int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items), c.bytes
}

// getOrLoad returns the cached value of k or loads it. Only one load per key
// runs at a time; other callers wait for it with their own context. When the
// running load fails because its caller's context ended, a waiter whose
// context is still alive starts a new load instead of inheriting that error.
// A successful load is cached with the size it reports; errors are not
// cached. After close it fails with errCacheClosed.
func (c *byteLRU[K, V]) getOrLoad(ctx context.Context, k K, load func(context.Context) (V, int64, error)) (V, error) {
	var zero V
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return zero, errCacheClosed
		}
		if v, ok := c.getLocked(k); ok {
			if c.retain != nil {
				c.retain(v)
			}
			c.mu.Unlock()
			return v, nil
		}
		if call, ok := c.inflight[k]; ok {
			call.receivers++
			c.mu.Unlock()
			select {
			case <-call.done:
				// Do not admit a cancelled archive waiter merely because publication
				// and cancellation became ready together.
				if c.retain != nil && ctx.Err() != nil {
					_, _ = c.finishCall(call, false)
					return zero, ctx.Err()
				}
			case <-ctx.Done():
				_, _ = c.finishCall(call, false)
				return zero, ctx.Err()
			}
			v, err := c.finishCall(call, true)
			if err == nil {
				return v, nil
			}
			if isContextError(err) && ctx.Err() == nil {
				continue
			}
			return zero, err
		}
		call := &lruCall[V]{done: make(chan struct{}), receivers: 1}
		c.inflight[k] = call
		c.mu.Unlock()
		return c.runLoad(ctx, k, call, load)
	}
}

func (c *byteLRU[K, V]) runLoad(ctx context.Context, k K, call *lruCall[V], load func(context.Context) (V, int64, error)) (v V, err error) {
	var size int64
	defer func() {
		if r := recover(); r != nil {
			var zero V
			v, err = zero, fmt.Errorf("offlinemap: cache load panicked: %v", r)
		}
		var evicted []*lruEntry[K, V]
		c.mu.Lock()
		delete(c.inflight, k)
		if err == nil {
			if c.retain != nil {
				if c.closed {
					// A load finishing after close must not admit new archive users.
					err = errCacheClosed
				} else {
					c.retain(v)
					call.held = true
				}
			}
			// Also releases the load's cache reference when close rejected it.
			evicted = c.addLocked(k, v, size)
		}
		call.value, call.err, call.complete = v, err, true
		c.mu.Unlock()
		close(call.done)
		c.evict(evicted)
		v, err = c.finishCall(call, true)
	}()
	v, size, err = load(ctx)
	return v, err
}

// finishCall transfers a receiver's result reference or abandons its place in
// the load. A cancelled waiter may leave before publication; only a completed
// load can own a handoff reference. Closing objects must never hold mu.
func (c *byteLRU[K, V]) finishCall(call *lruCall[V], receive bool) (V, error) {
	c.mu.Lock()
	var v V
	err := call.err
	if receive && err == nil {
		if c.retain != nil && c.closed {
			err = errCacheClosed
		} else {
			v = call.value
			if c.retain != nil {
				c.retain(v)
			}
		}
	}
	call.receivers--
	release := call.complete && call.held && call.receivers == 0
	if release {
		call.held = false
	}
	c.mu.Unlock()
	if release {
		c.release(call.value)
	}
	return v, err
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
