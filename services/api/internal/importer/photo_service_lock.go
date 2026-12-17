package importer

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	photoDedupLocalLocker = newKeyedActivityLocker()
	// Dedicated holders leave the query pool free, with at most four extra
	// backend sessions per process, including acquisition attempts.
	photoDedupSlots = make(chan struct{}, 4)
)

func (s *Service) lockUserPhotoDedup(ctx context.Context, userID string) (func(), error) {
	// Bound acquisition only; the holder keeps its lock through cleanup.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	unlockLocal, err := photoDedupLocalLocker.lock(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("photo dedup local lock: %w", err)
	}
	select {
	case photoDedupSlots <- struct{}{}:
	case <-ctx.Done():
		unlockLocal()
		return nil, fmt.Errorf("photo dedup concurrency gate: %w", ctx.Err())
	}
	unlockDB, err := s.acquirePhotoDedupSession(ctx, "activity_photo_dedup:"+userID)
	if err != nil {
		<-photoDedupSlots
		unlockLocal()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			unlockDB()
			<-photoDedupSlots
			unlockLocal()
		})
	}, nil
}

func (s *Service) acquirePhotoDedupSession(ctx context.Context, key string) (func(), error) {
	backoff := 10 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("photo dedup advisory lock: %w", err)
		}
		conn, err := s.DB.Pool.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("photo dedup lock acquire connection: %w", err)
		}
		var acquired bool
		err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&acquired)
		if err != nil {
			// The server may have granted the lock before a response was lost.
			// Never put an uncertain session back into the query pool.
			closePhotoDedupSession(conn.Hijack())
			return nil, fmt.Errorf("photo dedup advisory lock: %w", err)
		}
		if acquired {
			// Keep the pool's connection initialization, but relinquish its slot
			// so the owner can still query even with a one-connection pool.
			owned := conn.Hijack()
			if err := ctx.Err(); err != nil {
				closePhotoDedupSession(owned)
				return nil, fmt.Errorf("photo dedup advisory lock: %w", err)
			}
			// Closing this dedicated session releases its lock without ever
			// recycling a possibly locked connection after an unlock error.
			return func() { closePhotoDedupSession(owned) }, nil
		}
		conn.Release()
		timer := time.NewTimer(backoff + time.Duration(rand.Int64N(int64(backoff/2)+1)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("photo dedup advisory lock: %w", ctx.Err())
		case <-timer.C:
		}
		backoff = min(backoff*2, 100*time.Millisecond)
	}
}

func closePhotoDedupSession(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		slog.Warn("photo dedup session close failed", "error", err)
	}
}
