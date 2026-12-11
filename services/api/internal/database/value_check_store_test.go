package database

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// lockTimeoutProbeCache records the lock timeout in effect during Put and
// can fail on request.
type lockTimeoutProbeCache struct {
	PgValueCheckCache
	during string
	fail   bool
}

func (c *lockTimeoutProbeCache) Put(ctx context.Context, q Querier, activityID, userID, hash string, res valuecheck.Result) error {
	if err := q.QueryRow(ctx, `SHOW lock_timeout`).Scan(&c.during); err != nil {
		return err
	}
	if c.fail {
		_, err := q.Exec(ctx, `SELECT 1/0`)
		return err
	}
	return c.PgValueCheckCache.Put(ctx, q, activityID, userID, hash, res)
}

// The best-effort store must not leak its short lock timeout into the
// caller's transaction, neither after a stored result nor after a skip.
func TestStoreValueCheckBestEffort_RestoresLockTimeout(t *testing.T) {
	for _, fail := range []bool{false, true} {
		e := newVTEnv(t)
		id := e.activity(vtAct{})
		tx, err := e.pool.Begin(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(e.ctx, `SELECT set_config('lock_timeout', '5s', true)`); err != nil {
			t.Fatal(err)
		}
		cache := &lockTimeoutProbeCache{fail: fail}
		storeValueCheckBestEffort(e.ctx, tx, cache, id, e.user, "h", valuecheck.Result{})
		var after string
		if err := tx.QueryRow(e.ctx, `SHOW lock_timeout`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback(e.ctx)
		if cache.during != "200ms" {
			t.Errorf("fail=%v: lock_timeout during put = %q, want 200ms", fail, cache.during)
		}
		if after != "5s" {
			t.Errorf("fail=%v: lock_timeout after store = %q, want 5s", fail, after)
		}
	}
}
