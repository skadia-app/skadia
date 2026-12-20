package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A multisport delete locks the activity and its legs in ID order. The
// reprocess of a leg must follow the same order in both directions.
func TestReprocessLocksLegAndParentInIDOrder(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	low, high := uuid.NewString(), uuid.NewString()
	if high < low {
		low, high = high, low
	}
	start := time.Date(2026, 1, 3, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, parent, leg string }{
		{"parent first", low, high},
		{"leg first", high, low},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := db.InsertMultisportParent(ctx, &model.Activity{ID: tc.parent, UserID: userID, SportType: "multisport", StartedAt: start}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activities (id, user_id, parent_id, sport_type, started_at)
				VALUES ($1, $2, $3, 'running', $4)`, tc.leg, userID, tc.parent, start); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = ANY($1::uuid[])`, []string{tc.parent, tc.leg})
			})

			remover, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = remover.Rollback(context.WithoutCancel(ctx)) }()
			lock := `SELECT pg_backend_pid() FROM activities WHERE id=$1 FOR UPDATE`
			var pid int
			if err := remover.QueryRow(ctx, lock, low).Scan(&pid); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				_, err = LockReprocessInfoTx(ctx, tx, userID, tc.leg)
				done <- err
			}()
			for blocked := false; !blocked; time.Sleep(10 * time.Millisecond) {
				if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
					WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
			}
			// Whoever waits for the lower ID must not hold the higher one.
			if err := remover.QueryRow(ctx, lock+` NOWAIT`, high).Scan(&pid); err != nil {
				t.Errorf("reprocess holds the later row while it waits: %v", err)
			}
			if err := remover.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
