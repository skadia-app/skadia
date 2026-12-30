package database

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

// ErrActivityLockTimeout reports a deadline that passed while another operation
// held one of the requested activity locks.
var ErrActivityLockTimeout = errors.New("timed out waiting for an activity lock")

// AcquireActivityPostProcessLocks takes the same advisory locks as the singular
// method, using one dedicated connection for the entire sorted set. Holding a
// pooled connection per ID (or even per concurrent batch) can starve the pool
// needed by the protected operations. Contended attempts release the whole set
// and close their connection before retrying; no local gates are held while
// waiting for a replica or the multisport import gate.
func (db *DB) AcquireActivityPostProcessLocks(ctx context.Context, ids []string) (_ func(), err error) {
	keys := slices.Clone(ids)
	slices.Sort(keys)
	keys = slices.Compact(slices.DeleteFunc(keys, func(id string) bool { return id == "" }))
	if len(keys) == 0 {
		return func() {}, nil
	}
	cfg := db.Pool.Config().ConnConfig
	waited := false
	defer func() {
		if err != nil && waited && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("%w: %w", ErrActivityLockTimeout, err)
		}
	}()
	for {
		conn, err := db.Accounts.Connect(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("connect for activity postprocess locks: %w", err)
		}
		closeConn := func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = conn.Close(closeCtx)
		}
		acquired := true
		for _, id := range keys {
			var locked bool
			err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('activity_postprocess:' || $1, 0))`, id).Scan(&locked)
			if err != nil {
				closeConn()
				return nil, fmt.Errorf("lock activity postprocess batch: %w", err)
			}
			if !locked {
				acquired, waited = false, true
				break
			}
		}
		if acquired {
			if err := ctx.Err(); err != nil {
				closeConn()
				return nil, err
			}
			var once sync.Once
			return func() { once.Do(closeConn) }, nil
		}
		closeConn()
		timer := time.NewTimer(50*time.Millisecond + time.Duration(rand.Int64N(int64(50*time.Millisecond))))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
