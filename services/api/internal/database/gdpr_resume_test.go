package database

import (
	"context"
	"errors"
	"slices"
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

// A canceled retry must move behind the other waiting accounts even though
// its original claim time is immutable.
func TestPurgeDeletedUsersRotatesRetries(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := t.Context()
	recent, oldest, untried := gdprResumeFixture(t, pool, true), gdprResumeFixture(t, pool, true), gdprResumeFixture(t, pool, true)
	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at = now() - interval '60 days',
		purge_started_at = now() - interval '10 days' WHERE id IN ($1,$2)`, recent, oldest); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs(user_id, job_type, status, started_at)
		VALUES ($1, 'gdpr_purge', 'failed', now() - interval '8 days'),
		       ($1, 'gdpr_purge', 'failed', now() - interval '1 day'),
		       ($2, 'gdpr_export', 'failed', now())`, recent, oldest); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO auth_audit_log(user_id, event_type, created_at)
		VALUES ($1, 'gdpr_purge_started', now() - interval '8 days'),
		       ($1, 'gdpr_purge_started', now() - interval '1 day'),
		       ($2, 'gdpr_purge_skipped', now())`, recent, oldest); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at = now() - interval '34 days' WHERE id=$1`, untried); err != nil {
		t.Fatal(err)
	}
	// The oldest claim has no surviving purge history. The untried
	// account has been due for four days, ahead of yesterday's retry.
	for _, want := range []string{oldest, untried, recent, oldest} {
		run, cancel := context.WithCancel(ctx)
		var got string
		err := db.PurgeDeletedUsers(run, func(_ context.Context, id string) error {
			if id == recent || id == oldest || id == untried {
				got = id
				cancel()
			}
			return nil
		})
		cancel()
		if !errors.Is(err, context.Canceled) || got != want {
			t.Fatalf("first attempted account %q, want %q, result %v", got, want, err)
		}
		// A short report retention period can remove all finished jobs
		// before the next purge window, including the latest failed one.
		if _, err := pool.Exec(ctx, `DELETE FROM background_jobs
			WHERE job_type='gdpr_purge' AND status='failed' AND user_id IN ($1,$2,$3)`, recent, oldest, untried); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPurgeDeletedUsersOrdersFirstAttempts(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := t.Context()
	later := gdprResumeFixture(t, pool, true)
	ids := []string{gdprResumeFixture(t, pool, true), gdprResumeFixture(t, pool, true)}
	slices.Sort(ids)
	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at = now() -
		CASE WHEN id=$1 THEN interval '31 days' ELSE interval '32 days' END
		WHERE id IN ($1,$2,$3)`, later, ids[1], ids[0]); err != nil {
		t.Fatal(err)
	}
	want := append(ids, later)
	var got []string
	if err := db.PurgeDeletedUsers(ctx, func(_ context.Context, id string) error {
		if slices.Contains(want, id) {
			got = append(got, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("attempt order %v, want %v", got, want)
	}
}
