package importer

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

func TestPhotoProcessingWaitDoesNotConsumeBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		secondUser string
		slots      int
	}{
		{"same user", "user-a", 2},
		{"global capacity", "user-b", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gate := photoDedupGate{local: newKeyedActivityLocker(), slots: make(chan struct{}, tc.slots)}
				acquire := func(ctx context.Context, userID string) (func(), error) {
					return gate.lock(ctx, userID, func(context.Context, string) (func(), error) {
						return func() {}, nil
					})
				}
				// Each ordinary job fits the ten-minute processing budget. The
				// second must also survive the first job's remaining eight minutes.
				started := time.Now()
				finished := make(chan error, 2)
				run := func(userID string, admittedAt time.Time) {
					ctx, finish, err := startPhotoProcessing(context.Background(), userID, acquire)
					if err != nil {
						finished <- err
						return
					}
					defer finish()
					if !time.Now().Equal(admittedAt) {
						finished <- fmt.Errorf("admitted at %v, want %v", time.Now(), admittedAt)
						return
					}
					deadline, ok := ctx.Deadline()
					if !ok || !deadline.Equal(admittedAt.Add(photoProcessingTimeout)) {
						finished <- fmt.Errorf("processing deadline = %v, want full budget after %v", deadline, admittedAt)
						return
					}
					time.Sleep(9 * time.Minute)
					finished <- ctx.Err()
				}
				go run("user-a", started)
				synctest.Wait()
				time.Sleep(time.Minute)
				go run(tc.secondUser, started.Add(9*time.Minute))
				for range 2 {
					if err := <-finished; err != nil {
						t.Error(err)
					}
				}
				synctest.Wait()
				if len(gate.slots) != 0 || len(gate.local.entries) != 0 {
					t.Fatal("finished jobs retained admission capacity")
				}
			})
		})
	}
}

func TestPhotoProcessingWaitingHonorsCallerCancellation(t *testing.T) {
	for _, secondUser := range []string{"user-a", "user-b"} {
		t.Run(secondUser, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gate := photoDedupGate{local: newKeyedActivityLocker(), slots: make(chan struct{}, 1)}
				sessions := 0
				acquire := func(ctx context.Context, userID string) (func(), error) {
					return gate.lock(ctx, userID, func(context.Context, string) (func(), error) {
						sessions++
						return func() { sessions-- }, nil
					})
				}
				_, finish, err := startPhotoProcessing(context.Background(), "user-a", acquire)
				if err != nil {
					t.Fatal(err)
				}
				defer finish()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				finished := make(chan error, 1)
				go func() {
					_, release, err := startPhotoProcessing(ctx, secondUser, acquire)
					if release != nil {
						release()
					}
					finished <- err
				}()
				synctest.Wait()
				cancel()
				if err := <-finished; !errors.Is(err, context.Canceled) {
					t.Fatalf("waiting error = %v, want caller cancellation", err)
				}
				if sessions != 1 {
					t.Fatalf("canceled waiter changed active sessions: %d", sessions)
				}
				finish()
				if len(gate.slots) != 0 || len(gate.local.entries) != 0 {
					t.Fatal("canceled waiter retained admission capacity")
				}
			})
		})
	}
}

func TestPhotoProcessingPreservesEarlierCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		ctx, finish, err := startPhotoProcessing(caller, "user-a", func(ctx context.Context, _ string) (func(), error) {
			time.Sleep(time.Minute)
			return func() {}, ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		defer finish()
		want, _ := caller.Deadline()
		if got, ok := ctx.Deadline(); !ok || !got.Equal(want) {
			t.Fatalf("deadline = %v, want caller deadline %v", got, want)
		}
		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("processing error = %v", ctx.Err())
		}
	})
}

func TestPhotoProcessingCancellationAtAdmissionReleasesLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	released := 0
	processing, finish, err := startPhotoProcessing(ctx, "user-a", func(context.Context, string) (func(), error) {
		cancel()
		return func() { released++ }, nil
	})
	if finish != nil {
		defer finish()
	}
	if !errors.Is(err, context.Canceled) || processing != nil || released != 1 {
		t.Fatalf("canceled admission: context=%v, error=%v, releases=%d", processing, err, released)
	}
}
