package gate

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := New[string](1, 1)
		leave, err := g.Enter(t.Context(), "a")
		if err != nil {
			t.Fatal(err)
		}
		if other, err := g.Enter(t.Context(), "b"); err != nil {
			t.Fatalf("another key has to wait: %v", err)
		} else {
			other()
		}

		entered := make(chan func(), 1)
		go func() {
			next, err := g.Enter(context.Background(), "a")
			if err != nil {
				t.Error(err)
			}
			entered <- next
		}()
		synctest.Wait()
		if len(entered) != 0 {
			t.Fatal("two requests at the same time")
		}
		if _, err := g.Enter(t.Context(), "a"); !errors.Is(err, ErrFull) {
			t.Fatalf("a second waiting request: %v", err)
		}
		leave()
		next := <-entered

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := g.Enter(ctx, "a"); !errors.Is(err, context.Canceled) {
			t.Fatalf("given up: %v", err)
		}
		next()
		if g.Keys() != 0 {
			t.Fatalf("%d keys remembered", g.Keys())
		}
	})
}

func TestGate_UnlimitedWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := New[string](1, Unlimited)
		leave, _ := g.Enter(t.Context(), "a")
		done := make(chan struct{})
		for range 50 {
			go func() {
				next, err := g.Enter(context.Background(), "a")
				if err != nil {
					t.Error(err)
				} else {
					next()
				}
				done <- struct{}{}
			}()
		}
		synctest.Wait()
		leave()
		for range 50 {
			<-done
		}
	})
}
