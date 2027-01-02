package database_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Every change of lifts waits for a change of the activity without holding a
// lift: the transaction that has the activity may need the lifts next.
func TestLiftReviewLocksActivityBeforeLifts(t *testing.T) {
	type call = func(db *database.DB, ctx context.Context, user, activity, lift string) error
	for name, tc := range map[string]struct {
		rejected bool
		review   call
	}{
		"confirm": {false, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			return db.ConfirmLiftCandidate(ctx, user, lift, activity)
		}},
		"reject": {false, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			return db.RejectLiftCandidate(ctx, user, lift, activity)
		}},
		"unconfirm": {false, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			return db.UnconfirmLiftCandidate(ctx, user, lift, activity)
		}},
		"restore": {true, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			_, _, err := db.RestoreLiftCandidate(ctx, user, lift)
			return err
		}},
		"reset all": {true, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			_, _, err := db.ResetSoftRejectedLiftCandidates(ctx, user)
			return err
		}},
		"confirm all": {false, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			return db.ConfirmAllLiftCandidates(ctx, user, activity)
		}},
		"reject all": {false, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			return db.RejectAllLiftCandidates(ctx, user, activity)
		}},
		"calculate meters": {false, func(db *database.DB, ctx context.Context, user, activity, lift string) error {
			return db.RecomputeLiftMeters(ctx, user, activity)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newLiftDedupFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			start := time.Date(2030, 1, 5, 10, 0, 0, 0, time.UTC)
			lift := uuid.NewString()
			if _, err := fx.pool.Exec(ctx, `
				INSERT INTO activity_lift_candidates (id, activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, source, rejected_by_user)
				VALUES ($1, $2, $3, $4, 60, 50, 2, 200, 'high', 'heuristic', $5)`, lift, fx.activityID, start, start.Add(time.Minute), tc.rejected); err != nil {
				t.Fatal(err)
			}
			tx, err := fx.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // a no-op after the commit
			var pid int
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM activities WHERE id = $1 FOR NO KEY UPDATE`, fx.activityID).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.review(&database.DB{Pool: fx.pool}, ctx, fx.userID, fx.activityID, lift) }()
			for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
				if err := fx.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, `SELECT 1 FROM activity_lift_candidates WHERE id = $1 FOR UPDATE NOWAIT`, lift); err != nil {
				t.Fatalf("the lift is locked while the activity is awaited: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
