package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func finishSegmentRecalculationRun(t *testing.T, db *DB, runID string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `UPDATE segment_recalculation_runs SET status = 'completed', completed_at = NOW() WHERE id = $1`, runID); err != nil {
		t.Fatalf("finish run: %v", err)
	}
}

func segmentVisibility(t *testing.T, db *DB, segmentID string) string {
	t.Helper()
	var visibility string
	if err := db.Pool.QueryRow(t.Context(), `SELECT visibility FROM segments WHERE id = $1`, segmentID).Scan(&visibility); err != nil {
		t.Fatalf("query visibility: %v", err)
	}
	return visibility
}

// Withdrawing and publishing again must match the rides recorded in between,
// while a repeated request must not publish what was withdrawn since.
func TestPublishAgainSchedulesNewRun(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	segment, err := db.CreateSegment(ctx, ownerID, objectAccessSegmentCreate("publish twice", "private", nil))
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	publish := func(operationID string) string {
		t.Helper()
		published, runID, err := db.PublishSegmentAndSeedRecalculationRun(ctx, segment.ID, ownerID, false, operationID, false, nil)
		if err != nil || !published {
			t.Fatalf("publish %s = %t, %v", operationID, published, err)
		}
		return runID
	}
	withdraw := func() {
		t.Helper()
		private := "private"
		if _, err := db.UpdateSegment(ctx, segment.ID, ownerID, false, &model.SegmentUpdate{Visibility: &private}); err != nil {
			t.Fatalf("withdraw: %v", err)
		}
	}

	first := publish("publish-first")
	finishSegmentRecalculationRun(t, db, first)
	withdraw()
	if replayed := publish("publish-first"); replayed != first {
		t.Errorf("repeated request returned run %s, want %s", replayed, first)
	}
	if got := segmentVisibility(t, db, segment.ID); got != "private" {
		t.Errorf("repeated request left the segment %s, want private", got)
		withdraw()
	}
	if second := publish("publish-second"); second == first {
		t.Error("publishing again returned the finished run")
	}
	if got := segmentVisibility(t, db, segment.ID); got != "public" {
		t.Errorf("segment is %s after publishing again, want public", got)
	}
}

func TestFinishedRunIsNotReused(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	segmentID, versionID := insertVersioningTestSegment(t, db, ownerID, "Finished Run")
	// A run without activities would be finished at once.
	insertVersioningTestActivity(t, db, ownerID, time.Date(2025, 8, 1, 9, 0, 0, 0, time.UTC))
	if err := db.RebuildSegmentCourseEligibilityProjection(ctx, segmentID); err != nil {
		t.Fatalf("rebuild eligibility projection: %v", err)
	}
	seed := func(userID, operationID string) string {
		t.Helper()
		runID, _, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
			SegmentID: segmentID, Audience: SegmentUser(userID), OperationID: operationID,
		}, "manual segment recompute", map[string]any{"visibility": "user_visible"})
		if err != nil {
			t.Fatalf("SeedSegmentRecalculationRun: %v", err)
		}
		return runID
	}

	t.Run("manual recompute", func(t *testing.T) {
		first := seed(ownerID, "manual-1-"+segmentID)
		finishSegmentRecalculationRun(t, db, first)
		if again := seed(ownerID, "manual-1-"+segmentID); again != first {
			t.Errorf("repeated request returned run %s, want %s", again, first)
		}
		if second := seed(ownerID, "manual-2-"+segmentID); second == first {
			t.Error("a new request returned the finished run")
		}
	})

	t.Run("unfinished run", func(t *testing.T) {
		pending := seed(ownerID, "pending-1-"+segmentID)
		if joined := seed(ownerID, "pending-2-"+segmentID); joined != pending {
			t.Errorf("request beside an unfinished run got run %s, want %s", joined, pending)
		}
		finishSegmentRecalculationRun(t, db, pending)
	})

	t.Run("run whose activities are deleted", func(t *testing.T) {
		rider := insertObjectAccessTestUser(t, db)
		activityID := insertVersioningTestActivity(t, db, rider, time.Date(2025, 8, 2, 9, 0, 0, 0, time.UTC))
		listed := func() int {
			t.Helper()
			jobs, err := db.ListActiveSegmentRecalculationJobs(ctx, rider)
			if err != nil {
				t.Fatalf("ListActiveSegmentRecalculationJobs: %v", err)
			}
			return len(jobs)
		}
		first := seed(rider, "deleted-1-"+segmentID)
		if got := listed(); got != 1 {
			t.Fatalf("%d jobs listed for a pending run, want 1", got)
		}
		if err := db.DeleteActivity(ctx, rider, activityID); err != nil {
			t.Fatalf("DeleteActivity: %v", err)
		}
		// It is shown as running until a worker has finished it.
		if got := listed(); got != 1 {
			t.Errorf("%d jobs listed for a run that is not finished, want 1", got)
		}
		insertVersioningTestActivity(t, db, rider, time.Date(2025, 8, 3, 9, 0, 0, 0, time.UTC))
		if second := seed(rider, "deleted-2-"+segmentID); second == first {
			t.Error("the request returned the run that has nothing left to do")
		}
	})

	t.Run("another rider", func(t *testing.T) {
		own := seed(ownerID, "manual-3-"+segmentID)
		if other := seed(insertObjectAccessTestUser(t, db), "manual-4-"+segmentID); other == own {
			t.Error("the request of another rider returned the unfinished run of the owner")
		}
		finishSegmentRecalculationRun(t, db, own)
	})

	t.Run("rollback", func(t *testing.T) {
		from := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
		change, err := db.UpdateSegmentVersionValidity(ctx, segmentID, versionID, ownerID, false, model.SegmentVersionValidityUpdate{
			OperationID: "validity-" + uuid.NewString(), ValidFromAt: &from, Recalculate: true,
		})
		if err != nil {
			t.Fatalf("UpdateSegmentVersionValidity: %v", err)
		}
		finishSegmentRecalculationRun(t, db, *change.RecalculationRunID)
		rollback, err := db.RollbackSegmentVersionRevision(ctx, segmentID, change.ID, ownerID, false, "undo", false)
		if err != nil {
			t.Fatalf("RollbackSegmentVersionRevision: %v", err)
		}
		if *rollback.RecalculationRunID == *change.RecalculationRunID {
			t.Error("the rollback returned the finished run of the change")
		}
	})
}
