package handler

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type mediaParentSessionStub struct {
	exec                func(context.Context, string, ...any) (pgconn.CommandTag, error)
	onDiscard           func(context.Context) error
	released, discarded int
}

func (s *mediaParentSessionStub) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	return s.exec(ctx, q, args...)
}
func (s *mediaParentSessionStub) Release() { s.released++ }
func (s *mediaParentSessionStub) discard(ctx context.Context) error {
	s.discarded++
	if s.onDiscard != nil {
		return s.onDiscard(ctx)
	}
	return nil
}

func TestMediaParentReleaseHasDetachedDeadline(t *testing.T) {
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "photo"))
	defer cancel()
	calls := 0
	finite := false
	conn := &mediaParentSessionStub{exec: func(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
		calls++
		if calls == 2 {
			deadline, ok := ctx.Deadline()
			finite = ok && time.Until(deadline) <= 5*time.Second && time.Until(deadline) > 0
			if ctx.Err() != nil || ctx.Value(key{}) != "photo" {
				t.Fatal("unlock lost request values or inherited cancellation")
			}
		}
		return pgconn.CommandTag{}, nil
	}}
	release, err := lockMediaParentSession(ctx, conn, "synthetic-photo")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	release()
	if !finite {
		t.Error("unlock has no finite deadline")
	}
	release()
	if calls != 2 || conn.released != 1 || conn.discarded != 0 {
		t.Fatalf("release is not exactly once: calls=%d release=%d discard=%d", calls, conn.released, conn.discarded)
	}
}

func TestMediaParentUncertainSessionIsDiscarded(t *testing.T) {
	for _, failedCall := range []int{1, 2} {
		t.Run(map[int]string{1: "acquire", 2: "release"}[failedCall], func(t *testing.T) {
			calls := 0
			conn := &mediaParentSessionStub{exec: func(context.Context, string, ...any) (pgconn.CommandTag, error) {
				calls++
				if calls == failedCall {
					return pgconn.CommandTag{}, errors.New("synthetic connection failure")
				}
				return pgconn.CommandTag{}, nil
			}, onDiscard: func(ctx context.Context) error {
				if d, ok := ctx.Deadline(); !ok || time.Until(d) > 5*time.Second || ctx.Err() != nil {
					t.Error("discard needs a fresh finite context")
				}
				return nil
			}}
			release, err := lockMediaParentSession(context.Background(), conn, "synthetic-photo")
			if failedCall == 1 {
				if err == nil {
					t.Fatal("acquisition failure lost")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				release()
			}
			if conn.released != 0 || conn.discarded != 1 {
				t.Fatalf("uncertain session returned to pool: release=%d discard=%d", conn.released, conn.discarded)
			}
		})
	}
}

func TestMediaParentReleaseWaitsForBoundedCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		conn := &mediaParentSessionStub{exec: func(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
			calls++
			if calls == 2 {
				if _, ok := ctx.Deadline(); !ok {
					return pgconn.CommandTag{}, errors.New("missing deadline")
				}
				<-ctx.Done()
				return pgconn.CommandTag{}, ctx.Err()
			}
			return pgconn.CommandTag{}, nil
		}, onDiscard: func(ctx context.Context) error {
			if ctx.Err() != nil {
				t.Fatal("discard reused expired unlock context")
			}
			return nil
		}}
		release, err := lockMediaParentSession(context.Background(), conn, "synthetic-photo")
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		release()
		if time.Since(started) != 5*time.Second || conn.discarded != 1 || conn.released != 0 {
			t.Fatalf("cleanup elapsed %v, released=%d discarded=%d", time.Since(started), conn.released, conn.discarded)
		}
	})
}
