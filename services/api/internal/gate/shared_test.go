package gate

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewShared(SharedLimits{AtOnce: 2, Waiting: 1, WaitingPerUser: 1, Timeout: time.Second})
		enter := func(user string) func() {
			t.Helper()
			leave, err := s.Enter(t.Context(), user)
			if err != nil {
				t.Fatalf("%s: %v", user, err)
			}
			return leave
		}
		a := enter("a")
		// A user does one at a time, although another place is free.
		start := time.Now()
		if _, err := s.Enter(t.Context(), "a"); !errors.Is(err, ErrBusy) || time.Since(start) != time.Second {
			t.Errorf("second of one user: %v after %v", err, time.Since(start))
		}
		b := enter("b")

		// A third user waits for a place, a fourth finds the queue full.
		entered := make(chan func(), 1)
		go func() {
			leave, err := s.Enter(context.Background(), "c")
			if err != nil {
				t.Error(err)
			}
			entered <- leave
		}()
		synctest.Wait()
		if len(entered) != 0 {
			t.Fatal("three at once")
		}
		start = time.Now()
		if _, err := s.Enter(t.Context(), "d"); !errors.Is(err, ErrBusy) || time.Since(start) != 0 {
			t.Errorf("full queue: %v after %v", err, time.Since(start))
		}
		// Who gives up is not told that the server is busy.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := s.Enter(ctx, "e"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrBusy) {
			t.Errorf("given up: %v", err)
		}
		a()
		(<-entered)()
		b()
		if !s.Idle() {
			t.Error("a place is still taken")
		}
	})
}

// A limit above one lets a user do several at a time, but no more.
func TestSharedPerUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewShared(SharedLimits{AtOnce: 3, PerUser: 2, Waiting: 1, WaitingPerUser: 1, Timeout: time.Second})
		var leave []func()
		for range 2 {
			done, err := s.Enter(t.Context(), "a")
			if err != nil {
				t.Fatal(err)
			}
			leave = append(leave, done)
		}
		if _, err := s.Enter(t.Context(), "a"); !errors.Is(err, ErrBusy) {
			t.Errorf("third of one user: %v", err)
		}
		done, err := s.Enter(t.Context(), "b")
		if err != nil {
			t.Fatal(err)
		}
		for _, leave := range append(leave, done) {
			leave()
		}
		if !s.Idle() {
			t.Error("a place is still taken")
		}
	})
}
