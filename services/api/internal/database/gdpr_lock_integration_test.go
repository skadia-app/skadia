package database

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The statements of these tests that take or release the purge lock spell
// its key out in SQL, as earlier versions of the purge did: the key must stay
// the same, or two versions running side by side purge one account at once.

// Observe the actual pinned session and cancel only after the final COMMIT
// succeeds. Canceling before BeginTx would let pgx close the connection itself
// and would not exercise the purge's independent unlock or discard wiring.
type gdprPurgeSessionTrace struct {
	key         int64
	conn        *pgx.Conn
	afterCommit context.CancelFunc
}

func (tr *gdprPurgeSessionTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_try_advisory_lock") && len(data.Args) == 1 && data.Args[0] == tr.key {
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
			key, err := userPurgeLockKey(t.Context(), observer, id)
			if err != nil {
				t.Fatal(err)
			}
			tr := &gdprPurgeSessionTrace{key: key}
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

// Without the lock the purge starts nothing: it leaves the account to the
// session that holds the lock, and a failed attempt is an error, not a
// skipped purge.
func TestDeleteUserDataLockAttempts(t *testing.T) {
	observer := testdb.Open(t)
	ctx := t.Context()
	newAccount := func(t *testing.T) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := observer.Exec(ctx, `INSERT INTO users (id, username, registration_source, deleted_at)
			VALUES ($1, $2, 'test', NOW() - INTERVAL '31 days')`, id, "gdpr_lock_"+id[:8]); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = observer.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
			_, _ = observer.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
		})
		return id
	}
	// purge runs the purge of id on pool and checks that it left no trace:
	// no claim, no job row, no audit event and no file cleanup.
	purge := func(t *testing.T, pool *pgxpool.Pool, id string) error {
		t.Helper()
		err := (&DB{Pool: pool}).DeleteUserData(ctx, id, func(context.Context, string) error {
			t.Error("purge without the lock reached the file cleanup")
			return nil
		})
		var claimed bool
		if err := observer.QueryRow(ctx, `SELECT purge_started_at IS NOT NULL FROM users WHERE id=$1`, id).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		var jobs, events int
		if err := observer.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE user_id=$1`, id).Scan(&jobs); err != nil {
			t.Fatal(err)
		}
		if err := observer.QueryRow(ctx, `SELECT count(*) FROM auth_audit_log WHERE details->>'user_id' = $1`, id).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if claimed || jobs != 0 || events != 0 {
			t.Errorf("purge without the lock: account claimed = %t, job rows = %d, audit events = %d", claimed, jobs, events)
		}
		return err
	}
	t.Run("held by another session", func(t *testing.T) {
		id := newAccount(t)
		holder, err := observer.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Release()
		if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('gdpr_purge:' || $1, 0))`, id); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _ = holder.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended('gdpr_purge:' || $1, 0))`, id)
		}()
		if err := purge(t, observer, id); !errors.Is(err, ErrPurgeSkipped) {
			t.Fatalf("purge = %v, want ErrPurgeSkipped", err)
		}
	})
	t.Run("watcher starts as the account is marked for deletion", func(t *testing.T) {
		id := newAccount(t)
		if _, err := observer.Exec(ctx, `UPDATE users SET deleted_at=NULL, is_active=true, hotfolder_enabled=true WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		db := &DB{Pool: observer}
		started := false
		if err := db.StartHotfolderIfEligible(ctx, id, func() {
			started = true
			if _, err := observer.Exec(ctx, `UPDATE users SET deleted_at=NOW(),is_active=false WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			if err := purge(t, observer, id); !errors.Is(err, ErrPurgeSkipped) {
				t.Fatalf("concurrent purge: %v", err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if !started {
			t.Fatal("eligible watcher did not start")
		}
		if err := db.StartHotfolderIfEligible(ctx, id, func() { t.Error("started after deletion") }); err != nil {
			t.Fatal(err)
		}
	})
	// That the session of a failed lock statement is closed is a test of
	// the lock helper.
	for statement, step := range map[string]string{
		"hashtextextended":     "key of the purge of user",
		"pg_try_advisory_lock": "acquire advisory lock",
	} {
		t.Run("failed "+statement+" statement", func(t *testing.T) {
			err := purge(t, testdb.OpenFailing(t, statement), newAccount(t))
			if errors.Is(err, ErrPurgeSkipped) || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), step) {
				t.Fatalf("purge = %v, want the cause of the failed statement and %q", err, step)
			}
		})
	}
}
