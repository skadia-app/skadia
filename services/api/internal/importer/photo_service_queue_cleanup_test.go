package importer

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestQueuedPhotoCleanupBoundsDetachedWork(t *testing.T) {
	for _, returnError := range []bool{false, true} {
		t.Run(map[bool]string{false: "expired work cannot report success", true: "deadline error retained"}[returnError], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				type contextKey struct{}
				requestCtx, cancel := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "queue-cleanup"))
				cancel()
				started := time.Now()
				err := runQueuedPhotoCleanup(requestCtx, func(ctx context.Context) error {
					if ctx.Err() != nil || ctx.Value(contextKey{}) != "queue-cleanup" {
						t.Fatal("cleanup must retain values without inheriting request cancellation")
					}
					deadline, ok := ctx.Deadline()
					if !ok || !deadline.After(started) || deadline.Sub(started) > time.Minute {
						t.Fatal("cleanup needs a finite deadline of at most one minute")
					}
					// A cooperative DB/storage operation, with virtual time rather
					// than a real stalled backend or a wall-clock timing assertion.
					<-ctx.Done()
					if returnError {
						return ctx.Err()
					}
					return nil
				})
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expired cleanup error = %v, want deadline exceeded", err)
				}
			})
		})
	}
}

func TestQueuedPhotoCleanupReleasesContext(t *testing.T) {
	failure := errors.New("synthetic compensation failure")
	for _, wantErr := range []error{nil, failure} {
		var cleanupCtx context.Context
		err := runQueuedPhotoCleanup(context.Background(), func(ctx context.Context) error {
			cleanupCtx = ctx
			return wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("cleanup error = %v, want %v", err, wantErr)
		}
		if !errors.Is(cleanupCtx.Err(), context.Canceled) {
			t.Fatalf("finished cleanup context remains live: %v", cleanupCtx.Err())
		}
	}
}

func TestCleanupResolvedQueuedPhotoReportsIncompleteCleanup(t *testing.T) {
	failure := errors.New("synthetic storage failure")
	var deleted []string
	svc := &Service{ShadowFS: &queuedPhotoCleanupStorage{delete: func(ctx context.Context, userID, fileID string) error {
		if userID != "synthetic-user" {
			t.Fatalf("cleanup user = %q", userID)
		}
		deleted = append(deleted, fileID)
		if fileID == "original" {
			return failure
		}
		return nil
	}}}
	err := svc.cleanupResolvedQueuedPhoto(context.Background(), "synthetic-user", "original", "thumbnail")
	if !errors.Is(err, failure) {
		t.Fatalf("incomplete cleanup error = %v, want storage failure", err)
	}
	if !slices.Equal(deleted, []string{"original", "thumbnail"}) {
		t.Fatalf("cleanup attempts = %v, want both staging files", deleted)
	}
}

func TestCleanupResolvedQueuedPhotoDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		requestCtx, cancel := context.WithCancel(context.Background())
		cancel()
		var storageCtx context.Context
		svc := &Service{ShadowFS: &queuedPhotoCleanupStorage{delete: func(ctx context.Context, _, _ string) error {
			storageCtx = ctx
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("storage cleanup has no deadline")
			}
			<-ctx.Done()
			return ctx.Err()
		}}}
		err := svc.cleanupResolvedQueuedPhoto(requestCtx, "synthetic-user", "original", "")
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(storageCtx.Err(), context.DeadlineExceeded) {
			t.Fatalf("cleanup error = %v, storage context error = %v", err, storageCtx.Err())
		}
	})
}

type queuedPhotoCleanupStorage struct {
	shadowfs.ShadowFS
	delete func(context.Context, string, string) error
}

func (s *queuedPhotoCleanupStorage) Delete(ctx context.Context, userID, fileID string) error {
	return s.delete(ctx, userID, fileID)
}

func TestQueuedPhotoCleanupDoesNotRenewNestedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := runQueuedPhotoCleanup(context.Background(), func(outer context.Context) error {
			deadline, _ := outer.Deadline()
			time.Sleep(40 * time.Second)
			return runQueuedPhotoCleanup(outer, func(inner context.Context) error {
				got, ok := inner.Deadline()
				if !ok || !got.Equal(deadline) {
					t.Fatalf("nested cleanup renewed deadline: got %v, want %v", got, deadline)
				}
				<-inner.Done()
				return nil
			})
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("nested cleanup error = %v, want deadline exceeded", err)
		}
	})
}

func TestQueuedPhotoCleanupDoesNotReviveExpiredBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := runQueuedPhotoCleanup(context.Background(), func(outer context.Context) error {
			<-outer.Done()
			return runQueuedPhotoCleanup(outer, func(inner context.Context) error {
				if !errors.Is(inner.Err(), context.DeadlineExceeded) {
					t.Fatalf("expired cleanup revived: %v", inner.Err())
				}
				return nil
			})
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cleanup error = %v, want deadline exceeded", err)
		}
	})
}
