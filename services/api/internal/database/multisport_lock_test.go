package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMultisportImportLockCancellation(t *testing.T) {
	pool := testdb.Open(t)
	owner := uuid.NewString()
	for _, size := range []int32{2, 40} {
		config := pool.Config()
		config.MinConns = 0
		config.MaxConns = size
		p, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		db := &DB{Pool: p}
		release, err := db.AcquireMultisportImportLock(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		unlock, err := db.AcquireMultisportImportLock(ctx, owner)
		if err == nil {
			unlock()
		}
		expired := ctx.Err()
		cancel()
		release()
		if err == nil || expired != context.DeadlineExceeded {
			t.Fatalf("pool %d: second lock did not wait for cancellation: %v", size, err)
		}
		ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
		unlock, err = db.AcquireMultisportImportLock(ctx, owner)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		unlock()
		p.Close()
	}
}
