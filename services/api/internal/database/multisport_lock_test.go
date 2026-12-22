package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

func TestMultisportImportSmallPoolReleaseConfirmsUnlock(t *testing.T) {
	pool := testdb.Open(t)
	for _, tc := range []struct {
		name   string
		cancel bool
	}{
		{name: "active import context"},
		{name: "canceled import context", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := pool.Config()
			config.MinConns = 0
			config.MaxConns = 1
			p, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			db := &DB{Pool: p}
			owner := uuid.NewString()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			release, err := db.AcquireMultisportImportLock(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			defer release()

			// Use another backend, as a session can acquire its own lock again.
			probe, err := pgx.ConnectConfig(t.Context(), config.ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := probe.Close(ctx); err != nil {
					t.Error(err)
				}
			}()
			check := func(want bool) {
				t.Helper()
				var acquired bool
				// The transaction-scoped probe releases automatically after the query.
				err := probe.QueryRow(t.Context(),
					`SELECT pg_try_advisory_xact_lock_shared(hashtextextended('activity_postprocess:!multisport:' || $1, 0))`,
					owner).Scan(&acquired)
				if err != nil || acquired != want {
					t.Fatalf("shared lock acquired=%v, want %v: %v", acquired, want, err)
				}
			}
			check(false)
			if tc.cancel {
				cancel()
			}
			release()
			check(true)
			release() // Repeated release must not query or close the connection again.
			check(true)
		})
	}
}
