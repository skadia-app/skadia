package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func gdprResumeFixture(t *testing.T, pool *pgxpool.Pool, deleted bool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, registration_source, deleted_at, is_active)
		VALUES ($1, $2, 'test', CASE WHEN $3::boolean THEN NOW() END, NOT $3::boolean)`,
		id, "gdpr_resume_"+id[:8], deleted); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM health_weight_entries WHERE user_id=$1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
	})
	if _, err := pool.Exec(t.Context(), `INSERT INTO health_weight_entries (user_id, measured_at_utc, weight_g)
		VALUES ($1, NOW(), 70000)`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A canceled explicit purge can leave a claim before the scheduled grace
// period expires. The daily entry point must finish that partial purge rather
// than leave an account that can neither be restored nor retried by the job.
func TestPurgeDeletedUsersResumesCanceledClaimBeforeGraceExpiry(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	id := gdprResumeFixture(t, pool, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	storageCalls := 0
	var claimedAt time.Time
	err := db.DeleteUserData(ctx, id, func(ctx context.Context, userID string) error {
		storageCalls++
		if userID != id {
			t.Fatalf("cleanup user = %q, want %q", userID, id)
		}
		var remaining int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM health_weight_entries WHERE user_id=$1`, id).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Fatalf("phase 1 left %d health rows", remaining)
		}
		if err := pool.QueryRow(ctx, `SELECT purge_started_at FROM users WHERE id=$1`, id).Scan(&claimedAt); err != nil {
			t.Fatal(err)
		}
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || storageCalls != 1 {
		t.Fatalf("partial purge = %v, cleanup calls = %d", err, storageCalls)
	}
	var retainedAt time.Time
	var active bool
	if err := pool.QueryRow(t.Context(), `SELECT purge_started_at, is_active FROM users WHERE id=$1`, id).Scan(&retainedAt, &active); err != nil {
		t.Fatal(err)
	}
	if active || !retainedAt.Equal(claimedAt) {
		t.Fatalf("partial purge lost its inactive claim: active=%v, before=%v, after=%v", active, claimedAt, retainedAt)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at=NULL, is_active=true WHERE id=$1`, id); !IsUserPurgeStarted(err) {
		t.Fatalf("restore after partial purge = %v, want irreversible-purge refusal", err)
	}
	if err := db.PurgeDeletedUsers(t.Context(), func(ctx context.Context, userID string) error {
		if userID == id {
			storageCalls++
			var retryClaim time.Time
			if err := pool.QueryRow(ctx, `SELECT purge_started_at FROM users WHERE id=$1`, id).Scan(&retryClaim); err != nil {
				t.Fatal(err)
			}
			if !retryClaim.Equal(claimedAt) {
				t.Fatal("scheduled retry replaced the original claim")
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if storageCalls != 2 {
		t.Fatalf("scheduled retry did not resume the claimed account: cleanup calls = %d, want 2", storageCalls)
	}
	var remaining, completed int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users WHERE id=$1`, id).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatal("scheduled retry retained the partially purged account")
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM background_jobs
		WHERE user_id=$1 AND job_type='gdpr_purge' AND status='completed'`, id).Scan(&completed); err != nil {
		t.Fatal(err)
	}
	if completed != 1 {
		t.Fatalf("completed purge jobs = %d, want 1", completed)
	}
}

func TestDeleteUserDataSkippedClaimPreservesHealthData(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	for _, deleted := range []bool{false, true} {
		name := "active account"
		if deleted {
			name = "fresh scheduled candidate"
		}
		t.Run(name, func(t *testing.T) {
			id := gdprResumeFixture(t, pool, deleted)
			storageCalled := false
			err := db.deleteUserData(t.Context(), id, func(context.Context, string) error {
				storageCalled = true
				return nil
			}, true)
			if !errors.Is(err, ErrPurgeSkipped) || storageCalled {
				t.Fatalf("ineligible purge = %v, storageCalled=%v", err, storageCalled)
			}
			var unclaimed bool
			var weight int
			if err := pool.QueryRow(t.Context(), `SELECT u.purge_started_at IS NULL, h.weight_g
				FROM users u JOIN health_weight_entries h ON h.user_id=u.id WHERE u.id=$1`, id).Scan(&unclaimed, &weight); err != nil {
				t.Fatalf("skipped purge removed data: %v", err)
			}
			if !unclaimed || weight != 70000 {
				t.Fatalf("skipped purge changed data: unclaimed=%v, weight=%d", unclaimed, weight)
			}
		})
	}
}
