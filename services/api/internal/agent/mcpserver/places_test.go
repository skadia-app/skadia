package mcpserver

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestPlacesFollowTheConnections(t *testing.T) {
	for connections, want := range map[int][2]int{0: {1, 1}, 1: {1, 1}, 3: {1, 1}, 4: {2, 1}, 7: {3, 1}, 8: {4, 2}, 100: {4, 2}} {
		if p := newPlaces(connections); p.total != want[0] || p.perAccount != want[1] {
			t.Errorf("%d connections: %d places, %d for an account, want %v", connections, p.total, p.perAccount, want)
		}
	}
}

// taking is a request that waits for a place in the background.
type taking struct {
	release func()
	err     error
	over    chan struct{}
}

// done reports whether the wait is over; release and err are set then.
func (t *taking) done() bool {
	select {
	case <-t.over:
		return true
	default:
		return false
	}
}

func take(ctx context.Context, p *places, account string, alone bool) *taking {
	got := &taking{over: make(chan struct{})}
	go func() {
		got.release, got.err = p.take(ctx, account, alone)
		close(got.over)
	}()
	synctest.Wait()
	return got
}

// One account never takes the places of another, and the longest wait gets
// the next place.
func TestPlacesAreShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlaces(8)
		a1, a2, a3 := take(t.Context(), p, "a", false), take(t.Context(), p, "a", false), take(t.Context(), p, "a", false)
		if !a1.done() || !a2.done() || a3.done() {
			t.Fatal("an account gets exactly half of the places")
		}
		b1, b2 := take(t.Context(), p, "b", false), take(t.Context(), p, "b", false)
		if !b1.done() || !b2.done() {
			t.Fatal("another account does not get its half")
		}
		c := take(t.Context(), p, "c", false)
		b1.release()
		synctest.Wait()
		if !c.done() || a3.done() {
			t.Fatal("the free place went to an account that has its half")
		}
		a1.release()
		synctest.Wait()
		if !a3.done() {
			t.Fatal("the account does not get its place back")
		}
		for _, held := range []*taking{a2, a3, b2, c} {
			held.release()
		}
		if p.used != 0 || len(p.running) != 0 || len(p.waiting) != 0 || len(p.queuedBy) != 0 {
			t.Errorf("left behind: %+v", p)
		}
	})
}

// A call that waits until another one that runs alone is over holds no place.
func TestPlacesForCallsThatRunAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlaces(8)
		first, second := take(t.Context(), p, "a", true), take(t.Context(), p, "b", true)
		if !first.done() || second.done() {
			t.Fatal("two calls that run alone run at once")
		}
		for _, account := range []string{"a", "b", "b"} {
			if other := take(t.Context(), p, account, false); !other.done() || other.err != nil {
				t.Fatalf("%s waits behind a call that runs alone", account)
			}
		}
		first.release()
		synctest.Wait()
		if second.done() {
			t.Fatal("b has more than its half")
		}
	})
}

func TestPlacesEndTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlaces(1)
		holder := take(t.Context(), p, "a", false)
		ctx, cancel := context.WithCancel(t.Context())
		gone := take(ctx, p, "a", false)
		cancel()
		synctest.Wait()
		if !errors.Is(gone.err, context.Canceled) {
			t.Errorf("a caller that is gone: %v", gone.err)
		}
		var queue []*taking
		for range maxWaitingAccount {
			queue = append(queue, take(t.Context(), p, "a", false))
		}
		if over := take(t.Context(), p, "a", false); !errors.Is(over.err, errBusy) {
			t.Errorf("one waits too many: %v", over.err)
		}
		if other := take(t.Context(), p, "b", false); other.done() {
			t.Error("the queue of one account closes that of another")
		}
		time.Sleep(maxWait - time.Millisecond)
		synctest.Wait()
		if queue[0].done() {
			t.Error("the wait ended early")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		for i, waiting := range queue {
			if !errors.Is(waiting.err, errBusy) {
				t.Errorf("wait %d ended with %v", i, waiting.err)
			}
		}
		holder.release()
		if next := take(t.Context(), p, "a", false); next.err != nil || !next.done() {
			t.Errorf("after the wait: %v", next.err)
		}
	})
}
