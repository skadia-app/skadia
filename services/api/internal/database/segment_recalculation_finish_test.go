package database

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A run without open activities is taken over once nobody has worked on it for a
// while, by one worker at a time.
func TestClaimAbandonedSegmentRecalculation(t *testing.T) {
	if used := SegmentRecalculationFinishTimeout + segmentRefreshGrace; segmentRecalculationFinishLease <= used+30*time.Second {
		t.Errorf("a claim lasts %s, but finishing a run can take more than %s", segmentRecalculationFinishLease, used)
	}
	db, userID := segmentPRTestDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, tc := range []struct {
		name string
		// Minutes since the creation, the last claim and the last processed
		// activity; -1 stands for never.
		created, claimed, processed int
		activity                    string // state of the other activity, or deleted
		want, giveUp                bool
	}{
		{"being finished", 60, 6, 6, "completed", false, false},
		{"finishing has stopped", 60, 8, 8, "completed", true, false},
		{"finishing fails for long", 60, 8, 16, "completed", true, true},
		{"last activity deleted", 60, 40, 3, "deleted", true, false},
		{"all activities deleted", 8, -1, -1, "deleted", true, false},
		{"all activities deleted, just created", 6, -1, -1, "deleted", false, false},
		{"all activities deleted, finishing fails for long", 16, 8, -1, "deleted", true, true},
		{"activity queued", 60, 50, 50, "queued", false, false},
		{"activity of a dead process", 60, 50, 50, "running", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearPendingSegmentRecalculationRuns(t, db)
			segmentID, _ := insertVersioningTestSegment(t, db, userID, "Abandoned "+tc.name)
			runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
			exec(`UPDATE segment_recalculation_runs SET status = 'running', total_activities = 2,
			             created_at = NOW() - make_interval(mins => $2),
			             claimed_at = CASE WHEN $3 >= 0 THEN NOW() - make_interval(mins => $3) END
			      WHERE id = $1`, runID, tc.created, tc.claimed)
			remaining := 0
			if tc.processed >= 0 {
				remaining++
				first := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9, 0, 0, 0, time.UTC))
				insertSegmentRecalculationRunActivity(t, db, runID, first, userID, "completed", nil)
				exec(`UPDATE segment_recalculation_run_activities SET processed_at = NOW() - make_interval(mins => $2) WHERE run_id = $1`, runID, tc.processed)
			}
			other := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 10, 0, 0, 0, time.UTC))
			if tc.activity == "deleted" {
				insertSegmentRecalculationRunActivity(t, db, runID, other, userID, "queued", nil)
				if err := db.DeleteActivity(t.Context(), userID, other); err != nil {
					t.Fatal(err)
				}
			} else {
				remaining++
				insertSegmentRecalculationRunActivity(t, db, runID, other, userID, tc.activity, new(time.Now().Add(-time.Hour)))
			}

			finish, err := db.ClaimAbandonedSegmentRecalculation(t.Context(), "first")
			if err != nil || (finish != nil) != tc.want {
				t.Fatalf("claim = %+v, %v; want one: %t", finish, err, tc.want)
			}
			if !tc.want {
				return
			}
			if want := (SegmentRecalculationFinish{RunID: runID, SegmentID: segmentID, GiveUp: tc.giveUp}); *finish != want {
				t.Errorf("claim = %+v, want %+v", *finish, want)
			}
			if again, err := db.ClaimAbandonedSegmentRecalculation(t.Context(), "second"); err != nil || again != nil {
				t.Errorf("claim of a second worker = %+v, %v; want none", again, err)
			}
			if err := db.FinishSegmentRecalculation(t.Context(), runID, false); err != nil {
				t.Fatal(err)
			}
			var status string
			var total int
			if err := db.Pool.QueryRow(t.Context(), `SELECT status, total_activities FROM segment_recalculation_runs WHERE id = $1`, runID).Scan(&status, &total); err != nil {
				t.Fatal(err)
			}
			if status != "completed" || total != remaining {
				t.Errorf("run is %s with %d activities, want completed with the %d that remain", status, total, remaining)
			}
		})
	}
	clearPendingSegmentRecalculationRuns(t, db)
}

// Of two workers that end the last two activities at the same time, exactly one
// finishes the run.
func TestLastActivitiesEndedAtTheSameTime(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	clearPendingSegmentRecalculationRuns(t, db)
	segmentID, _ := insertVersioningTestSegment(t, db, userID, "Two Workers")
	runID := insertSegmentRecalculationRun(t, db, segmentID, userID)
	workers := []string{"first", "second"}
	claims := make([]*SegmentRecalculationActivityClaim, len(workers))
	for i := range workers {
		activityID := insertVersioningTestActivity(t, db, userID, time.Date(2025, 5, 6, 9+i, 0, 0, 0, time.UTC))
		insertSegmentRecalculationRunActivity(t, db, runID, activityID, userID, "queued", nil)
	}
	for i, worker := range workers {
		claim, err := db.ClaimNextSegmentRecalculationActivity(t.Context(), worker, time.Minute)
		if err != nil || claim == nil {
			t.Fatalf("claim of the %s worker = %v, %v", worker, claim, err)
		}
		claims[i] = claim
	}
	end := func(tx pgx.Tx, claim *SegmentRecalculationActivityClaim) error {
		if _, err := lockSegmentRecalculationActivityTx(t.Context(), tx, *claim); err != nil {
			return err
		}
		return endSegmentRecalculationActivityTx(t.Context(), tx, *claim, segmentRecalculationOutcome{status: "completed"})
	}
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := end(tx, claims[0]); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error { return end(tx, claims[1]) })
	}()
	waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	for i, worker := range workers {
		finish, err := db.ClaimProcessedSegmentRecalculation(t.Context(), runID, worker)
		if err != nil || (finish != nil) != (i == 1) {
			t.Errorf("the %s worker finishes the run: %+v, %v; want only the second", worker, finish, err)
		}
	}
	if err := db.FinishSegmentRecalculation(t.Context(), runID, false); err != nil {
		t.Fatal(err)
	}
}
