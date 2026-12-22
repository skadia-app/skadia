package importer

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// Allow slow media decoding without using the much shorter cleanup budget.
const photoProcessingTimeout = 10 * time.Minute

type photoDedupGate struct {
	local *keyedActivityLocker
	slots chan struct{}
}

// Dedicated holders leave the query pool free, with at most four extra
// backend sessions per process, including acquisition attempts.
var photoDedupAdmission = photoDedupGate{
	local: newKeyedActivityLocker(),
	slots: make(chan struct{}, 4),
}

func startPhotoProcessing(ctx context.Context, userID string, acquire func(context.Context, string) (func(), error)) (context.Context, func(), error) {
	// Admission may wait behind other valid imports. Only the caller's own
	// cancellation/deadline limits that wait; processing gets its full budget
	// after the local, process-wide and cross-process locks are held.
	release, err := acquire(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, photoProcessingTimeout)
	return ctx, func() { cancel(); release() }, nil
}

func (s *Service) lockUserPhotoDedup(ctx context.Context, userID string) (func(), error) {
	return photoDedupAdmission.lock(ctx, userID, s.acquirePhotoDedupSession)
}

func (g *photoDedupGate) lock(ctx context.Context, userID string, acquireSession func(context.Context, string) (func(), error)) (func(), error) {
	// Waiting is controlled by the caller, not by the active job budget.
	unlockLocal, err := g.local.lock(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("photo dedup local lock: %w", err)
	}
	select {
	case g.slots <- struct{}{}:
	case <-ctx.Done():
		unlockLocal()
		return nil, fmt.Errorf("photo dedup concurrency gate: %w", ctx.Err())
	}
	unlockDB, err := acquireSession(ctx, "activity_photo_dedup:"+userID)
	if err != nil {
		<-g.slots
		unlockLocal()
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			unlockDB()
			<-g.slots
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
		slog.Warn("photo dedup session close failed", "reason", importdiag.LogReason(err))
	}
}
