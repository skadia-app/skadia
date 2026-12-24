package database

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Reprocessing a leg, deleting it, giving it a time zone and importing its
// recording again need the leg and its parent. Each
// must lock the lower ID first, whichever of the two it is.
func TestLegAndParentAreLockedInIDOrder(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	low, high := uuid.NewString(), uuid.NewString()
	if high < low {
		low, high = high, low
	}
	start := time.Date(2026, 1, 3, 8, 0, 0, 0, time.UTC)
	reprocess := func(ctx context.Context, tx pgx.Tx, leg string) error {
		_, err := LockReprocessInfoTx(ctx, tx, userID, leg)
		return err
	}
	remove := func(ctx context.Context, tx pgx.Tx, leg string) error {
		targets, err := lockOwnedActivityDeleteTargets(ctx, tx, userID, []string{leg})
		if err == nil && !slices.Equal(targets, []string{leg}) {
			err = fmt.Errorf("delete targets %v, want only the leg", targets)
		}
		return err
	}
	zone := func(ctx context.Context, tx pgx.Tx, leg string) error {
		_, _, err := withParentZones(ctx, tx, userID, []string{leg}, []string{"Europe/Berlin"})
		return err
	}
	reimport := func(ctx context.Context, tx pgx.Tx, leg string) error {
		var parent string
		if err := tx.QueryRow(ctx, `SELECT parent_id::text FROM activities WHERE id = $1`, leg).Scan(&parent); err != nil {
			return err
		}
		return lockRecordingTx(ctx, tx, userID, parent)
	}
	for _, tc := range []struct {
		name, parent, leg string
		lock              func(context.Context, pgx.Tx, string) error
	}{
		{"reprocess, parent lower", low, high, reprocess},
		{"reprocess, leg lower", high, low, reprocess},
		{"delete, parent lower", low, high, remove},
		{"delete, leg lower", high, low, remove},
		{"time zone, parent lower", low, high, zone},
		{"time zone, leg lower", high, low, zone},
		{"import, parent lower", low, high, reimport},
		{"import, leg lower", high, low, reimport},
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

			other, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Rollback(context.WithoutCancel(ctx)) }()
			lock := `SELECT pg_backend_pid() FROM activities WHERE id=$1 FOR UPDATE`
			var pid int
			if err := other.QueryRow(ctx, lock, low).Scan(&pid); err != nil {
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
				done <- tc.lock(ctx, tx, tc.leg)
			}()
			for blocked := false; !blocked; time.Sleep(10 * time.Millisecond) {
				if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
					WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
			}
			// Whoever waits for the lower ID must not hold the higher one.
			if err := other.QueryRow(ctx, lock+` NOWAIT`, high).Scan(&pid); err != nil {
				t.Errorf("the higher row is held while waiting: %v", err)
			}
			if err := other.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
