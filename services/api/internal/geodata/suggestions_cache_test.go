package geodata

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// At most the slots of the process compute at once, across keys; the
// others wait for a slot.
func TestSuggestionCache_LimitsConcurrentComputations(t *testing.T) {
	c := NewSuggestionCache(time.Minute)
	c.slots = make(chan struct{}, 2)
	var (
		mu            sync.Mutex
		running, peak int
	)
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	c.compute = func(context.Context, DB, string, []Area) ([]Suggestion, error) {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		started <- struct{}{}
		<-release
		mu.Lock()
		running--
		mu.Unlock()
		return []Suggestion{}, nil
	}
	var wg sync.WaitGroup
	for _, admin := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			if _, err := c.Suggestions(context.Background(), nil, admin, nil); err != nil {
				t.Errorf("%s: %v", admin, err)
			}
		})
	}
	<-started
	<-started
	select {
	case <-started:
		t.Fatal("a third computation started while two ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if peak != 2 {
		t.Fatalf("peak %d computations, want 2", peak)
	}
	if len(c.slots) != 0 {
		t.Fatalf("%d slots still held", len(c.slots))
	}
}

// The deadline bounds the computation and the wait for a slot: both end
// with ErrSuggestionsTimeout, and the failure is not kept.
func TestSuggestionCache_Deadline(t *testing.T) {
	c := NewSuggestionCache(time.Minute)
	c.slots = make(chan struct{}, 1)
	c.deadline = 20 * time.Millisecond
	c.compute = func(ctx context.Context, _ DB, _ string, _ []Area) ([]Suggestion, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := c.Suggestions(context.Background(), nil, "a", nil); !errors.Is(err, ErrSuggestionsTimeout) {
		t.Fatalf("computation past the deadline: %v", err)
	}
	if len(c.entries) != 0 {
		t.Fatalf("failure kept: %v", c.entries)
	}

	c.slots <- struct{}{} // all slots taken
	calls := 0
	c.compute = func(context.Context, DB, string, []Area) ([]Suggestion, error) {
		calls++
		return []Suggestion{}, nil
	}
	if _, err := c.Suggestions(context.Background(), nil, "b", nil); !errors.Is(err, ErrSuggestionsTimeout) || calls != 0 {
		t.Fatalf("wait for a slot past the deadline: %v, %d calls", err, calls)
	}
	<-c.slots
	if _, err := c.Suggestions(context.Background(), nil, "b", nil); err != nil || calls != 1 {
		t.Fatalf("with a free slot: %v, %d calls", err, calls)
	}
}
