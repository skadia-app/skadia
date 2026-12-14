package automation

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// newTestDispatcher creates a dispatcher on an isolated shutdown manager and
// shuts it down at test end, so no goroutine leaks into the package default.
func newTestDispatcher(t *testing.T, workers, queueCap, maxPerUser int, sendFn func(context.Context, string, []byte) error) (*WebhookDispatcher, *shutdown.Manager) {
	t.Helper()
	mgr := shutdown.NewManager()
	d := NewWebhookDispatcher(mgr, workers, queueCap, maxPerUser, sendFn)
	t.Cleanup(func() {
		if !mgr.Shutdown(5 * time.Second) {
			t.Error("dispatcher did not shut down in time")
		}
	})
	return d, mgr
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// blockingSend blocks until release is closed or ctx is cancelled. It counts
// started calls overall and for URL "b".
type blockingSend struct {
	release  chan struct{}
	started  atomic.Int32
	startedB atomic.Int32
}

func newBlockingSend() *blockingSend { return &blockingSend{release: make(chan struct{})} }

func (b *blockingSend) send(ctx context.Context, url string, _ []byte) error {
	b.started.Add(1)
	if url == "b" {
		b.startedB.Add(1)
	}
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func TestWebhookDispatcher_EnqueueDoesNotBlockOnSlowServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)

	send := func(ctx context.Context, url string, payload []byte) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			return err
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	d, _ := newTestDispatcher(t, 8, 256, 2, send)

	start := time.Now()
	if !d.Enqueue("user-a", "rule-1", srv.URL, []byte(`{}`)) {
		t.Fatal("first enqueue must succeed")
	}
	if !d.Enqueue("user-b", "rule-2", srv.URL, []byte(`{}`)) {
		t.Fatal("second enqueue must succeed")
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("Enqueue blocked for %v", elapsed)
	}
}

func TestWebhookDispatcher_PerUserLimit(t *testing.T) {
	b := newBlockingSend()
	defer close(b.release)
	d, _ := newTestDispatcher(t, 4, 16, 2, b.send)

	if !d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("first job of user A must be accepted")
	}
	if !d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("second job of user A must be accepted")
	}
	if d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("third concurrent job of user A must be dropped")
	}
	if !d.Enqueue("user-b", "r", "b", nil) {
		t.Fatal("user B must not be affected by user A's limit")
	}
	waitFor(t, "user B delivery to start", func() bool { return b.startedB.Load() == 1 })
	if got := d.inFlightCount("user-a"); got != 2 {
		t.Fatalf("inFlight(user-a) = %d, want 2", got)
	}
}

func TestWebhookDispatcher_SlotReleasedAfterDelivery(t *testing.T) {
	var done atomic.Int32
	d, _ := newTestDispatcher(t, 2, 16, 1, func(context.Context, string, []byte) error {
		done.Add(1)
		return nil
	})
	for i := range 5 {
		waitFor(t, "slot release", func() bool { return d.inFlightCount("user-a") == 0 })
		if !d.Enqueue("user-a", "r", "a", nil) {
			t.Fatalf("enqueue %d must succeed after the previous job finished", i)
		}
	}
	waitFor(t, "all deliveries", func() bool { return done.Load() == 5 })
	waitFor(t, "final slot release", func() bool { return d.inFlightCount("user-a") == 0 })
}

func TestWebhookDispatcher_QueueFull(t *testing.T) {
	b := newBlockingSend()
	defer close(b.release)
	d, _ := newTestDispatcher(t, 1, 1, 100, b.send)

	if !d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("first job must be accepted")
	}
	waitFor(t, "worker to pick up first job", func() bool { return b.started.Load() == 1 })
	if !d.Enqueue("user-b", "r", "a", nil) {
		t.Fatal("second job must fill the queue")
	}
	if d.Enqueue("user-c", "r", "a", nil) {
		t.Fatal("third job must be dropped: queue full")
	}
	if got := d.inFlightCount("user-c"); got != 0 {
		t.Fatalf("dropped job leaked inFlight = %d", got)
	}
}

func TestWebhookDispatcher_PanicReleasesSlot(t *testing.T) {
	var calls atomic.Int32
	d, _ := newTestDispatcher(t, 1, 4, 1, func(context.Context, string, []byte) error {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return nil
	})
	if !d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("enqueue must succeed")
	}
	waitFor(t, "slot release after panic", func() bool { return calls.Load() == 1 && d.inFlightCount("user-a") == 0 })
	if !d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("enqueue after panic must succeed")
	}
	waitFor(t, "worker survives panic", func() bool { return calls.Load() == 2 })
}

func TestWebhookDispatcher_ShutdownStopsWorkersAndRejects(t *testing.T) {
	b := newBlockingSend()
	defer close(b.release)
	mgr := shutdown.NewManager()
	d := NewWebhookDispatcher(mgr, 2, 8, 10, b.send)

	for range 4 {
		if !d.Enqueue("user-a", "r", "a", nil) {
			t.Fatal("enqueue must succeed")
		}
	}
	waitFor(t, "both workers busy", func() bool { return b.started.Load() == 2 })

	if !mgr.Shutdown(5 * time.Second) {
		t.Fatal("shutdown must cancel and wait for all workers")
	}
	if got := d.inFlightCount("user-a"); got != 0 {
		t.Fatalf("inFlight after shutdown = %d, want 0 (queued jobs released)", got)
	}
	if d.Enqueue("user-a", "r", "a", nil) {
		t.Fatal("Enqueue after shutdown must return false")
	}
	if got := d.inFlightCount("user-a"); got != 0 {
		t.Fatalf("Enqueue after shutdown leaked inFlight = %d", got)
	}
}

func TestWebhookDispatcher_SingleSupervisor(t *testing.T) {
	var starts atomic.Int32
	goFn := func(id string, fn func(ctx context.Context)) {
		if id != webhookDispatcherID {
			t.Errorf("supervisor id = %q", id)
		}
		starts.Add(1)
	}
	d := newWebhookDispatcher(goFn, func() bool { return false }, 4, 8, 8, func(context.Context, string, []byte) error { return nil })
	for range 5 {
		d.Enqueue("user-a", "r", "a", nil)
	}
	if starts.Load() != 1 {
		t.Fatalf("supervisor started %d times, want 1", starts.Load())
	}
}

func TestNewWebhookDispatcher_ClampsSizes(t *testing.T) {
	d := NewWebhookDispatcher(shutdown.NewManager(), 0, -1, 0, nil)
	if d.workers != 1 || d.maxPerUser != 1 || cap(d.queue) != 1 {
		t.Fatalf("workers=%d maxPerUser=%d queueCap=%d", d.workers, d.maxPerUser, cap(d.queue))
	}
}
