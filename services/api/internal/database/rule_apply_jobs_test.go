package database

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestRuleApplyJobConcurrentTransactions(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for _, tc := range []struct {
		first, second string
		commit        bool
	}{
		{"apply_rules", "rule_apply", true},
		{"rule_apply", "apply_rules", true},
		{"rule_apply", "apply_rules", false},
	} {
		name := tc.first + "/commit"
		if !tc.commit {
			name = tc.first + "/rollback"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			userID := uuid.NewString()
			t.Cleanup(func() {
				if _, err := db.Pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id = $1", userID); err != nil {
					t.Error(err)
				}
			})
			first, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(ctx)
			firstID, created, err := db.InsertRuleApplyJobGuardedTx(ctx, first, uuid.NewString(), userID, tc.first, nil, nil, 12)
			if err != nil || !created || firstID == "" {
				t.Fatalf("first reservation = %q, %v, %v", firstID, created, err)
			}
			if id, err := GetRunningRuleApplyJobID(ctx, db.Pool, userID); err != nil || id != "" {
				t.Fatalf("uncommitted job visible: %q, %v", id, err)
			}

			second, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			pid := second.Conn().PgConn().PID()
			type result struct {
				id      string
				created bool
				err     error
			}
			done := make(chan result, 1)
			go func() {
				defer second.Rollback(ctx)
				id, created, err := db.InsertRuleApplyJobGuardedTx(ctx, second, uuid.NewString(), userID, tc.second, nil, nil, 1)
				if err == nil {
					err = second.Commit(ctx)
				}
				done <- result{id, created, err}
			}()
			// The second transaction must already be waiting on the unique
			// index before the first reservation is committed or withdrawn.
			waitForLockWait(t, db, pid, "rule reservation")
			if tc.commit {
				err = first.Commit(ctx)
			} else {
				err = first.Rollback(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.err != nil || got.id == "" || got.created == tc.commit || (got.id == firstID) != tc.commit {
				t.Fatalf("second reservation = %+v after first %s (commit=%v)", got, firstID, tc.commit)
			}
			id, created, err := db.InsertRuleApplyJobGuarded(ctx, userID, tc.first, nil, nil, 1)
			if err != nil || created || id != got.id {
				t.Fatalf("pool conflict = %q, %v, %v, want existing %s", id, created, err, got.id)
			}
		})
	}
}

func TestRuleApplyJobScopeAndPayload(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	userID, otherUser, ruleID, name := uuid.NewString(), uuid.NewString(), uuid.NewString(), "Example"
	id, created, err := db.InsertRuleApplyJobGuardedTx(ctx, tx, uuid.NewString(), userID, "rule_apply", &ruleID, &name, 52)
	if err != nil || !created || id == "" {
		t.Fatalf("first reservation = %q, %v, %v", id, created, err)
	}
	for _, jobType := range []string{"apply_rules", "rule_apply"} {
		if got, created, err := db.InsertRuleApplyJobGuardedTx(ctx, tx, uuid.NewString(), userID, jobType, nil, nil, 0); err != nil || created || got != id {
			t.Fatalf("conflict inside transaction = %q, %v, %v, want %s", got, created, err, id)
		}
	}
	var matches bool
	if err := tx.QueryRow(ctx, `SELECT user_id = $2 AND job_type = 'rule_apply' AND status = 'running'
		AND entity_id = $3 AND entity_name = $4 AND progress_total = 52
		FROM background_jobs WHERE id = $1`, id, userID, ruleID, name).Scan(&matches); err != nil || !matches {
		t.Fatalf("stored job changed: %v, %v", matches, err)
	}
	if got, created, err := db.InsertRuleApplyJobGuardedTx(ctx, tx, uuid.NewString(), otherUser, "apply_rules", nil, nil, 0); err != nil || !created || got == id {
		t.Fatalf("unrelated user = %q, %v, %v", got, created, err)
	}
	if _, _, err := db.InsertRuleApplyJobGuardedTx(ctx, tx, uuid.NewString(), userID, "activity_recompute", nil, nil, 0); err == nil {
		t.Fatal("accepted unrelated job type")
	}
}

// Finish a competing job between the conflict and its lookup. A second
// competing reservation can win the retry and finish just as quickly.
type disappearingRuleJobTx struct {
	pgx.Tx
	t                  *testing.T
	userID             string
	conflicts, inserts int
}

func (tx *disappearingRuleJobTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.t.Helper()
	if strings.HasPrefix(strings.TrimSpace(sql), "INSERT") {
		tx.inserts++
		if tx.inserts <= tx.conflicts {
			if _, err := tx.Exec(ctx, `INSERT INTO background_jobs (user_id, job_type) VALUES ($1, 'rule_apply')`, tx.userID); err != nil {
				tx.t.Fatal(err)
			}
		}
	} else {
		if _, err := tx.Exec(ctx, `UPDATE background_jobs SET status = 'completed' WHERE user_id = $1`, tx.userID); err != nil {
			tx.t.Fatal(err)
		}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestRuleApplyJobRetriesDisappearingConflictOnce(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	for _, conflicts := range []int{1, 2} {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		wrapped := &disappearingRuleJobTx{Tx: tx, t: t, userID: uuid.NewString(), conflicts: conflicts}
		reserved := uuid.NewString()
		id, created, err := db.InsertRuleApplyJobGuardedTx(ctx, wrapped, reserved, wrapped.userID, "apply_rules", nil, nil, 5)
		if wrapped.inserts != 2 || (conflicts == 1 && (err != nil || !created || id != reserved)) ||
			(conflicts == 2 && (err == nil || created || id != "")) {
			t.Fatalf("conflicts=%d attempts=%d: %q, %v, %v", conflicts, wrapped.inserts, id, created, err)
		}
	}
}
