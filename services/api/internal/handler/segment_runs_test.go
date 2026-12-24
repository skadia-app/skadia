package handler

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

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
	revision, err := e.h.DB.UpdateSegmentVersionValidity(t.Context(), e.drawn, segmentCurrentVersionID(t, e.h.DB.Pool, e.drawn), e.userID, false,
		model.SegmentVersionValidityUpdate{OperationID: uuid.NewString(), ValidFromAt: &from, Recalculate: true})
	if err != nil {
		t.Fatalf("change the period: %v", err)
	}
	return *revision.RecalculationRunID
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
		e.exec(t, `UPDATE segments SET visibility = 'public' WHERE id = $1`, e.drawn)
		guestID = insertTestUser(t, e.h.DB.Pool)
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
