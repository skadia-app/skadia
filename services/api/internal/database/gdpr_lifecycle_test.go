package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type gdprClaimTestQuery struct {
	t   *testing.T
	err error
}

func (q gdprClaimTestQuery) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.t.Helper()
	for _, fragment := range []string{"UPDATE users", "purge_started_at = COALESCE(purge_started_at, NOW())", "is_active = false", "WHERE id = $1 AND deleted_at IS NOT NULL", "NOT $2::boolean OR purge_started_at IS NOT NULL OR deleted_at < NOW() - INTERVAL '30 days'", "RETURNING id"} {
		if !strings.Contains(sql, fragment) {
			q.t.Errorf("claim lacks %q", fragment)
		}
	}
	if len(args) != 2 || args[0] != "synthetic-user" || args[1] != false {
		q.t.Fatalf("claim args = %v", args)
	}
	return gdprClaimTestRow{q.err}
}

type gdprClaimTestRow struct{ err error }

func (r gdprClaimTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = "synthetic-user"
	return nil
}

func TestClaimUserPurge(t *testing.T) {
	failure := errors.New("synthetic claim failure")
	for _, tt := range []struct {
		name      string
		err, want error
	}{
		{"eligible", nil, nil}, {"ineligible", pgx.ErrNoRows, ErrPurgeSkipped}, {"database failure", failure, failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := claimUserPurge(t.Context(), gdprClaimTestQuery{t, tt.err}, "synthetic-user", false); !errors.Is(err, tt.want) {
				t.Fatalf("claim error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestIsUserPurgeStarted(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{nil, false}, {errors.New("ordinary failure"), false},
		{&pgconn.PgError{Code: "23514", ConstraintName: "users_purge_irreversible"}, true},
		{fmt.Errorf("restore: %w", &pgconn.PgError{Code: "23514", ConstraintName: "users_purge_irreversible"}), true},
		{&pgconn.PgError{Code: "23514", ConstraintName: "other"}, false},
		{&pgconn.PgError{Code: "XX000", ConstraintName: "users_purge_irreversible"}, false},
	} {
		if got := IsUserPurgeStarted(tt.err); got != tt.want {
			t.Errorf("IsUserPurgeStarted(%v) = %v", tt.err, got)
		}
	}
}

// Only the lifecycle state is exercised here; no account data is purged.
func TestGDPRPurgeClaimLifecycle(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	id := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, registration_source) VALUES ($1, $2, 'test')`, id, "gdpr_claim_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
	if err := claimUserPurge(ctx, pool, id, false); !errors.Is(err, ErrPurgeSkipped) {
		t.Fatalf("active account claim = %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at = NOW(), is_active = false WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := claimUserPurge(ctx, pool, id, false); err != nil {
		t.Fatal(err)
	}
	var first, retry time.Time
	if err := pool.QueryRow(ctx, `SELECT purge_started_at FROM users WHERE id=$1`, id).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := claimUserPurge(ctx, pool, id, false); err != nil {
		t.Fatalf("retry claim: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT purge_started_at FROM users WHERE id=$1`, id).Scan(&retry); err != nil {
		t.Fatal(err)
	}
	if !first.Equal(retry) {
		t.Fatal("retry changed the irreversible claim")
	}
	for _, sql := range []string{
		`UPDATE users SET deleted_at=NULL, is_active=true WHERE id=$1`,
		`UPDATE users SET is_active=true WHERE id=$1`,
		`UPDATE users SET purge_started_at=NULL WHERE id=$1`,
		`UPDATE users SET deleted_at=NOW() + INTERVAL '1 day' WHERE id=$1`,
	} {
		if _, err := pool.Exec(ctx, sql, id); !IsUserPurgeStarted(err) {
			t.Fatalf("claimed account change = %v, want refusal", err)
		}
	}
}

func TestGDPRPurgeClaimRespectsCommittedRestore(t *testing.T) {
	pool := testdb.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, registration_source, deleted_at, is_active) VALUES ($1, $2, 'test', NOW(), false)`, id, "gdpr_restore_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `UPDATE users SET deleted_at=NULL, is_active=true WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- claimUserPurge(ctx, pool, id, false) }()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrPurgeSkipped) {
		t.Fatalf("claim after restore = %v, want skipped", err)
	}
}

// A scheduled candidate may have been restored and newly marked for deletion
// since selection. Its fresh grace period must win before any data work.
func TestGDPRPurgeClaimHonorsGracePeriod(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	for _, tt := range []struct {
		name                                    string
		expired, onlyExpired, claimed, wantSkip bool
	}{
		{"fresh scheduled candidate", false, true, false, true},
		{"expired scheduled candidate", true, true, false, false},
		{"explicit single-user purge", false, false, false, false},
		{"already-claimed retry", false, true, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := uuid.NewString()
			if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, registration_source, deleted_at, is_active)
    VALUES ($1, $2, 'test', NOW() - INTERVAL '31 days', false)`, id, "gdpr_grace_"+id[:8]); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
			if !tt.expired {
				if _, err := pool.Exec(ctx, `UPDATE users SET deleted_at=NOW() WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			if tt.claimed {
				if err := claimUserPurge(ctx, pool, id, false); err != nil {
					t.Fatal(err)
				}
			}
			err := claimUserPurge(ctx, pool, id, tt.onlyExpired)
			if tt.wantSkip {
				if !errors.Is(err, ErrPurgeSkipped) {
					t.Fatalf("fresh grace claim = %v", err)
				}
				var unclaimed bool
				if err := pool.QueryRow(ctx, `SELECT purge_started_at IS NULL FROM users WHERE id=$1`, id).Scan(&unclaimed); err != nil {
					t.Fatal(err)
				}
				if !unclaimed {
					t.Fatal("fresh grace account was claimed")
				}
			} else if err != nil {
				t.Fatalf("eligible claim = %v", err)
			}
		})
	}
}
