package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Observe the actual pinned session and cancel only after the final COMMIT
// succeeds. Canceling before BeginTx would let pgx close the connection itself
// and would not exercise the purge's independent unlock or discard wiring.
type gdprPurgeSessionTrace struct {
	userID      string
	conn        *pgx.Conn
	afterCommit context.CancelFunc
}

func (tr *gdprPurgeSessionTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == `SELECT pg_try_advisory_lock(hashtextextended('gdpr_purge:' || $1, 0))` && len(data.Args) == 1 && data.Args[0] == tr.userID {
		tr.conn = conn
	}
	return ctx
}

func (tr *gdprPurgeSessionTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if tr.afterCommit != nil && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		cancel := tr.afterCommit
		tr.afterCommit = nil
		cancel()
	}
}

func TestDeleteUserDataCanceledCleanupSession(t *testing.T) {
	for _, releaseEarly := range []bool{false, true} {
		name := "confirmed unlock keeps session reusable"
		if releaseEarly {
			name = "unconfirmed unlock discards session"
		}
		t.Run(name, func(t *testing.T) {
			observer := testdb.Open(t)
			id := uuid.NewString()
			tr := &gdprPurgeSessionTrace{userID: id}
			cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
			if err != nil {
				t.Fatal(err)
			}
			cfg.ConnConfig.Tracer = tr
			cfg.MaxConns = 3
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			if _, err := observer.Exec(t.Context(), `INSERT INTO users (id, username, registration_source, deleted_at)
				VALUES ($1, $2, 'test', NOW() - INTERVAL '31 days')`, id, "gdpr_session_"+id[:8]); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = observer.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
				_, _ = observer.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			db := &DB{Pool: pool}
			err = db.DeleteUserData(ctx, id, func(ctx context.Context, _ string) error {
				if tr.conn == nil {
					t.Fatal("purge did not acquire its dedicated session lock")
				}
				if releaseEarly {
					// Simulate lost lock ownership on this isolated test session.
					// The later unlock returns false while the connection stays open.
					var released bool
					if err := tr.conn.QueryRow(ctx, `SELECT pg_advisory_unlock(hashtextextended('gdpr_purge:' || $1, 0))`, id).Scan(&released); err != nil || !released {
						t.Fatalf("release test lock: released=%v, error=%v", released, err)
					}
				}
				tr.afterCommit = cancel
				return nil
			})
			if err != nil || ctx.Err() != context.Canceled {
				t.Fatalf("purge = %v, request context = %v", err, ctx.Err())
			}
			if tr.conn == nil || tr.conn.IsClosed() != releaseEarly {
				t.Fatalf("purge session was not retained/discarded correctly (discard=%v)", releaseEarly)
			}
			probe, err := observer.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Release()
			var locked bool
			if err := probe.QueryRow(t.Context(), `SELECT pg_try_advisory_lock(hashtextextended('gdpr_purge:' || $1, 0))`, id).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if !locked {
				t.Fatal("a canceled purge retained its advisory lock")
			}
			if _, err := probe.Exec(t.Context(), `SELECT pg_advisory_unlock(hashtextextended('gdpr_purge:' || $1, 0))`, id); err != nil {
				t.Fatal(err)
			}
		})
	}
}
