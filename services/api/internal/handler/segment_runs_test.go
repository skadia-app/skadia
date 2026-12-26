package handler

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// setVersionBoundsAndQueueRun updates the validity window of versionID and
// seeds a recalculation run covering all viewers for tests that exercise
// period-bounded recalculation runs.
func (e *importedLiftEnv) setVersionBoundsAndQueueRun(t *testing.T, versionID string, from, until *time.Time) string {
	t.Helper()
	// Cover the old and new periods so existing efforts outside the new one can be removed.
	var lower, upper *time.Time
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		UPDATE segment_versions SET valid_from_at = $2, valid_until_at = $3 WHERE id = $1
		RETURNING CASE WHEN old.valid_from_at IS NOT NULL AND new.valid_from_at IS NOT NULL
		               THEN LEAST(old.valid_from_at, new.valid_from_at) END,
		          CASE WHEN old.valid_until_at IS NOT NULL AND new.valid_until_at IS NOT NULL
		               THEN GREATEST(old.valid_until_at, new.valid_until_at) END`, versionID, from, until).Scan(&lower, &upper); err != nil {
		t.Fatal(err)
	}
	runID, _, err := e.h.DB.SeedSegmentRecalculationRun(t.Context(), e.userID, database.SegmentRecalculationScope{
		SegmentID:      e.drawn,
		Audience:       database.SegmentViewers,
		OperationID:    uuid.NewString(),
		IdempotencyKey: uuid.NewString(),
		FromAt:         lower,
		UntilAt:        upper,
	}, "test validity change", nil)
	if err != nil {
		t.Fatalf("seed recalculation run: %v", err)
	}
	return runID
}

// addRide adds an activity of the user along the lifts at the same time as the
// first one.
func (e *importedLiftEnv) addRide(t *testing.T, userID string) (activityID string) {
	t.Helper()
	activityID = insertMinimalActivity(t, e.h.DB, userID)
	e.exec(t, `UPDATE activities SET started_at = $2, ended_at = $2::timestamptz + INTERVAL '30 minutes' WHERE id = $1`, activityID, e.startedAt)
	insertStreams(t, e.h.DB, activityID, e.points(3*time.Second))
	if err := e.h.DB.EnsureActivityTrack(t.Context(), activityID); err != nil {
		t.Fatalf("EnsureActivityTrack: %v", err)
	}
	return activityID
}

// recompute requests a recalculation of the drawn segment as its button does.
func (e *importedLiftEnv) recompute(t *testing.T, userID string) (runID string) {
	t.Helper()
	runID, _, err := e.h.DB.SeedSegmentRecalculationRun(t.Context(), userID, database.SegmentRecalculationScope{
		SegmentID: e.drawn, Audience: database.SegmentUser(userID), OperationID: uuid.NewString(),
	}, "manual segment recompute", nil)
	if err != nil {
		t.Fatalf("request a recalculation: %v", err)
	}
	return runID
}

// changePeriod makes the course of the drawn segment valid from the given time
// and returns the run of this change.
func (e *importedLiftEnv) changePeriod(t *testing.T, from time.Time) (runID string) {
	t.Helper()
	return e.setVersionBoundsAndQueueRun(t, segmentCurrentVersionID(t, e.h.DB.Pool, e.drawn), &from, nil)
}

// runCovers checks that the run is finished and has processed exactly the given
// activities.
func (e *importedLiftEnv) runCovers(t *testing.T, name, runID string, activityIDs ...string) {
	t.Helper()
	var status string
	var total, processed, failed, open, covered int
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		SELECT r.status, r.total_activities, r.processed_activities, r.failed_activities,
		       count(*) FILTER (WHERE ra.status <> 'completed'), count(*) FILTER (WHERE ra.activity_id = ANY($2::uuid[]))
		FROM segment_recalculation_runs r JOIN segment_recalculation_run_activities ra ON ra.run_id = r.id
		WHERE r.id = $1 GROUP BY r.id`, runID, activityIDs).Scan(&status, &total, &processed, &failed, &open, &covered); err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	if want := len(activityIDs); status != "completed" || total != want || processed != want || failed != 0 || open != 0 || covered != want {
		t.Errorf("%s: %s, %d of %d processed, %d failed, %d open, %d of the expected activities; want %d completed",
			name, status, processed, total, failed, open, covered, want)
	}
}

// Recalculations of a segment do not end each other, whoever asks for them and
// whenever, and the efforts match the last state of the segment.
func TestSegmentRunsFinishSideBySide(t *testing.T) {
	setup := func(t *testing.T) (e *importedLiftEnv, guestID, guestRide string) {
		e = newImportedLiftEnv(t)
		guestID = insertTestUser(t, e.h.DB.Pool)
		// Other fixtures ride this same line. Only these two users should see it.
		scope, err := e.h.DB.CreateObjectAccessScope(t.Context(), routeObjectAccessScopeInput(e.userID, guestID))
		if err != nil {
			t.Fatal(err)
		}
		e.exec(t, `UPDATE segments SET visibility = 'shared', access_scope_id = $2 WHERE id = $1`, e.drawn, scope.ID)
		t.Cleanup(func() {
			_, _ = e.h.DB.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, e.drawn)
			_, _ = e.h.DB.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
		})
		return e, guestID, e.addRide(t, guestID)
	}
	riders := func(t *testing.T, e *importedLiftEnv) (current int) {
		t.Helper()
		if err := e.h.DB.Pool.QueryRow(t.Context(), `
			SELECT count(DISTINCT user_id) FROM segment_efforts
			WHERE segment_id = $1 AND superseded_at IS NULL AND created_by_recalculation_run_id IS NOT NULL`, e.drawn).Scan(&current); err != nil {
			t.Fatal(err)
		}
		return current
	}

	t.Run("two users ask at the same time", func(t *testing.T) {
		e, guestID, guestRide := setup(t)
		own, others := e.recompute(t, e.userID), e.recompute(t, guestID)
		e.h.processSegmentRecalculationRuns(t.Context())
		e.runCovers(t, "own run", own, e.activityID)
		e.runCovers(t, "run of the guest", others, guestRide)
		if got := riders(t, e); got != 2 {
			t.Errorf("new efforts of %d users, want 2", got)
		}
	})

	t.Run("a user asks while a change is calculated", func(t *testing.T) {
		e, guestID, guestRide := setup(t)
		change := e.changePeriod(t, e.startedAt.Add(-24*time.Hour))
		var request string
		h, _ := beforeStoring(t, func(attempt int) {
			if attempt == 1 {
				request = e.recompute(t, guestID)
			}
		})
		h.processSegmentRecalculationRuns(t.Context())
		e.runCovers(t, "run of the change", change, e.activityID, guestRide)
		e.runCovers(t, "run of the guest", request, guestRide)
		if got := riders(t, e); got != 2 {
			t.Errorf("new efforts of %d users, want 2", got)
		}
	})

	t.Run("a second change while the first is calculated", func(t *testing.T) {
		e, _, guestRide := setup(t)
		first := e.changePeriod(t, e.startedAt.Add(-24*time.Hour))
		var second string
		h, _ := beforeStoring(t, func(attempt int) {
			if attempt == 1 {
				second = e.changePeriod(t, e.startedAt.Add(24*time.Hour))
			}
		})
		h.processSegmentRecalculationRuns(t.Context())
		e.runCovers(t, "first run", first, e.activityID, guestRide)
		// The ride of the guest had no effort yet and lies outside the new period.
		// The first run stores none for it either.
		e.runCovers(t, "second run", second, e.activityID)
		if got := riders(t, e); got != 0 {
			t.Errorf("efforts of %d users outside the period of the course, want none", got)
		}
	})
}

// A server process of an earlier version gives up unfinished runs of a segment
// when it creates one. Their activities are dropped and are no failures.
func TestSegmentRunGivenUpByAnEarlierVersion(t *testing.T) {
	e := newImportedLiftEnv(t)
	runID := e.queueRun(t, e.drawn)
	h, _ := beforeStoring(t, func(int) {
		e.exec(t, `UPDATE segment_recalculation_runs SET status = 'obsolete', completed_at = NOW() WHERE id = $1`, runID)
	})
	h.processSegmentRecalculationRuns(t.Context())
	var runStatus, status string
	var failed int
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		SELECT r.status, r.failed_activities, ra.status
		FROM segment_recalculation_runs r JOIN segment_recalculation_run_activities ra ON ra.run_id = r.id
		WHERE r.id = $1`, runID).Scan(&runStatus, &failed, &status); err != nil {
		t.Fatal(err)
	}
	if runStatus != "obsolete" || failed != 0 || status != "skipped" {
		t.Errorf("run %s with %d failures, activity %s; want obsolete, 0, skipped", runStatus, failed, status)
	}
	if id, _ := e.current(t, e.drawn); id != e.drawnEffort {
		t.Errorf("effort %s, want the old one", id)
	}
}
