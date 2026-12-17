package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type gdprUnlockTestQuery struct {
	t        *testing.T
	unlocked bool
	err      error
}

func (q gdprUnlockTestQuery) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.t.Helper()
	if ctx.Err() != nil {
		q.t.Fatalf("cleanup context is canceled: %v", ctx.Err())
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
		q.t.Fatal("cleanup must have an independent, bounded deadline")
	}
	if sql != `SELECT pg_advisory_unlock(hashtextextended('gdpr_purge:' || $1, 0))` || len(args) != 1 || args[0] != "synthetic-user" {
		q.t.Fatalf("unexpected unlock statement %q, args %v", sql, args)
	}
	return gdprUnlockTestRow{q.unlocked, q.err}
}

type gdprUnlockTestRow struct {
	unlocked bool
	err      error
}

func (r gdprUnlockTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*bool) = r.unlocked
	return nil
}

func TestUnlockUserPurgeSession(t *testing.T) {
	failure := errors.New("synthetic unlock failure")
	for _, tt := range []struct {
		name      string
		unlocked  bool
		err       error
		wantError bool
	}{
		{"confirmed release", true, nil, false},
		{"unconfirmed release", false, nil, true},
		{"query failure", false, failure, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := unlockUserPurgeSession(gdprUnlockTestQuery{t, tt.unlocked, tt.err}, "synthetic-user")
			if (err != nil) != tt.wantError {
				t.Fatalf("error = %v, wantError %v", err, tt.wantError)
			}
			if tt.err != nil && !errors.Is(err, tt.err) {
				t.Fatalf("lost cause: %v", err)
			}
		})
	}
}
