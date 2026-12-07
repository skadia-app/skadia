package tools

import (
	"container/list"
	"sync"
	"time"
)

// expiringTokenStoreLimits bounds an expiringTokenStore. Zero values disable
// the byte and per-owner limits; MaxEntries is always enforced (minimum 1).
type expiringTokenStoreLimits[V any] struct {
	// TTL is how long an entry is kept after it was stored.
	TTL time.Duration
	// MaxEntries caps the number of entries across all owners.
	MaxEntries int
	// MaxPerOwner caps the entries of one owner; the owner's oldest entry is
	// evicted first, so one owner cannot displace other owners' entries
	// until the global limits are reached.
	MaxPerOwner int
	// MaxBytes caps the approximate total size reported by SizeOf.
	MaxBytes int64
	// SizeOf returns the approximate memory held by a value.
	SizeOf func(V) int64
}

// expiringTokenStore is a process-local map from opaque random tokens to
// values with a bounded lifetime. Entries are kept in insertion order; every
// write first drops entries stored longer than TTL ago, then evicts the
// writing owner's oldest entries while that owner is at MaxPerOwner, then the
// oldest entries overall while the store is over MaxEntries or MaxBytes.
// Memory therefore stays bounded even when tokens are never read back.
//
// Reads do not check the lifetime: callers keep validating the timestamp
// carried in the value itself, which is never later than the insertion time.
type expiringTokenStore[V any] struct {
	limits expiringTokenStoreLimits[V]
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List // *expiringTokenEntry[V], oldest first
	owners  map[string]*list.List
	bytes   int64
}

type expiringTokenEntry[V any] struct {
	key        string
	owner      string
	value      V
	size       int64
	insertedAt time.Time
	ownerElem  *list.Element // in owners[owner], holds the *list.Element of order
}

func newExpiringTokenStore[V any](limits expiringTokenStoreLimits[V]) *expiringTokenStore[V] {
	if limits.MaxEntries < 1 {
		limits.MaxEntries = 1
	}
	return &expiringTokenStore[V]{
		limits:  limits,
		now:     time.Now,
		entries: make(map[string]*list.Element),
		order:   list.New(),
		owners:  make(map[string]*list.List),
	}
}

// Store adds or replaces the value for key on behalf of owner.
func (s *expiringTokenStore[V]) Store(key, owner string, value V) {
	var size int64
	if s.limits.SizeOf != nil {
		size = s.limits.SizeOf(value)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if el, ok := s.entries[key]; ok {
		s.removeLocked(el)
	}
	s.pruneExpiredLocked(now)
	if s.limits.MaxPerOwner > 0 {
		if ownerList := s.owners[owner]; ownerList != nil {
			for ownerList.Len() >= s.limits.MaxPerOwner {
				s.removeLocked(ownerList.Front().Value.(*list.Element))
			}
		}
	}
	for s.order.Len() > 0 && (s.order.Len() >= s.limits.MaxEntries ||
		(s.limits.MaxBytes > 0 && s.bytes+size > s.limits.MaxBytes)) {
		s.removeLocked(s.order.Front())
	}
	entry := &expiringTokenEntry[V]{key: key, owner: owner, value: value, size: size, insertedAt: now}
	el := s.order.PushBack(entry)
	ownerList := s.owners[owner]
	if ownerList == nil {
		ownerList = list.New()
		s.owners[owner] = ownerList
	}
	entry.ownerElem = ownerList.PushBack(el)
	s.entries[key] = el
	s.bytes += size
}

// Load returns the value stored for key.
func (s *expiringTokenStore[V]) Load(key string) (V, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	return el.Value.(*expiringTokenEntry[V]).value, true
}

// LoadAndDeleteIf returns the value stored for key and removes it, but only
// when allowed reports true for it. The check and the removal happen under one
// lock, so a caller that is not allowed to consume an entry cannot delete it.
func (s *expiringTokenStore[V]) LoadAndDeleteIf(key string, allowed func(V) bool) (V, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	value := el.Value.(*expiringTokenEntry[V]).value
	if !allowed(value) {
		var zero V
		return zero, false
	}
	s.removeLocked(el)
	return value, true
}

// Delete removes the value for key.
func (s *expiringTokenStore[V]) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.entries[key]; ok {
		s.removeLocked(el)
	}
}

// Len returns the number of stored entries, including expired entries that
// have not been pruned by a write yet.
func (s *expiringTokenStore[V]) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.order.Len()
}

// OwnerLen returns the number of entries stored for owner.
func (s *expiringTokenStore[V]) OwnerLen(owner string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.owners[owner]; l != nil {
		return l.Len()
	}
	return 0
}

// Bytes returns the approximate total size of the stored values.
func (s *expiringTokenStore[V]) Bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytes
}

func (s *expiringTokenStore[V]) pruneExpiredLocked(now time.Time) {
	for el := s.order.Front(); el != nil; el = s.order.Front() {
		if now.Sub(el.Value.(*expiringTokenEntry[V]).insertedAt) <= s.limits.TTL {
			return
		}
		s.removeLocked(el)
	}
}

func (s *expiringTokenStore[V]) removeLocked(el *list.Element) {
	entry := el.Value.(*expiringTokenEntry[V])
	delete(s.entries, entry.key)
	s.order.Remove(el)
	if ownerList := s.owners[entry.owner]; ownerList != nil {
		ownerList.Remove(entry.ownerElem)
		if ownerList.Len() == 0 {
			delete(s.owners, entry.owner)
		}
	}
	s.bytes -= entry.size
}
