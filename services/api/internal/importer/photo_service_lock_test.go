package importer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func photoLockTestPool(t *testing.T, acquired chan<- struct{}) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
		select {
		case acquired <- struct{}{}:
		default:
		}
		return true, nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestPhotoDedupLockLeavesPoolAvailable(t *testing.T) {
	pool := photoLockTestPool(t, nil)
	svc := &Service{DB: &database.DB{Pool: pool}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	userID := uuid.NewString()
	unlock, err := svc.lockUserPhotoDedup(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	queryCtx, queryCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer queryCancel()
	if err := pool.Ping(queryCtx); err != nil {
		t.Fatalf("lock owner must retain query capacity with a one-slot pool: %v", err)
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer waitCancel()
	if release, err := svc.lockUserPhotoDedup(waitCtx, userID); !errors.Is(err, context.DeadlineExceeded) {
		if release != nil {
			release()
		}
		t.Fatalf("same-user waiter must honor cancellation: %v", err)
	}
	unlock()
	unlock() // Release must be idempotent even after the caller was canceled.
	release, err := svc.lockUserPhotoDedup(ctx, userID)
	if err != nil {
		t.Fatalf("reacquire after canceled waiter: %v", err)
	}
	release()
}

func TestPhotoDedupLockReplicaWaitLeavesPoolAvailable(t *testing.T) {
	acquired := make(chan struct{}, 1)
	pool := photoLockTestPool(t, acquired)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	owner, err := pgx.Connect(ctx, testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	userID := uuid.NewString()
	if _, err := owner.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, "activity_photo_dedup:"+userID); err != nil {
		t.Fatal(err)
	}

	svc := &Service{DB: &database.DB{Pool: pool}}
	waitCtx, waitCancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	go func() {
		release, err := svc.lockUserPhotoDedup(waitCtx, userID)
		if release != nil {
			release()
		}
		finished <- err
	}()
	defer func() {
		waitCancel()
		if err := <-finished; !errors.Is(err, context.Canceled) {
			t.Errorf("replica waiter must honor cancellation: %v", err)
		}
	}()
	select {
	case <-acquired:
	case <-ctx.Done():
		t.Fatal("waiter did not start")
	}
	queryCtx, queryCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer queryCancel()
	if err := pool.Ping(queryCtx); err != nil {
		t.Fatalf("waiting on another session must leave query capacity: %v", err)
	}
}
