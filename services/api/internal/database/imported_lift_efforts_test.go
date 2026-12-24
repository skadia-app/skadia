package database_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// addDrawnLift adds a lift without a map ID and an effort of the activity on it
// to the fixture, whose own segment is an imported lift.
func (fx liftDedupFixture) addDrawnLift(t *testing.T) (segmentID string) {
	t.Helper()
	segmentID = uuid.NewString()
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO segments (id, name, segment_type, distance_m, sport_group, created_by)
		VALUES ($1, 'Drawn lift', 'lift', 600, 'skiing', $2)`, segmentID, fx.userID); err != nil {
		t.Fatalf("segment: %v", err)
	}
	t.Cleanup(func() {
		if _, err := fx.pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segmentID); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	versionID := uuid.NewString()
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		SELECT $1, $2, 1, track, valid_from, created_by FROM segment_versions WHERE id = $3`, versionID, segmentID, fx.versionID); err != nil {
		t.Fatalf("segment_version: %v", err)
	}
	fx.addEffort(t, segmentID, versionID)
	return segmentID
}

func (fx liftDedupFixture) addEffort(t *testing.T, segmentID, versionID string) {
	t.Helper()
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO segment_efforts (activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s,
		                             distance_m, elevation_gain_m, sport_type, sub_type, in_leaderboard)
		SELECT id, $2, $3, user_id, started_at, 300, 600, 100, 'skiing', 'generic', false FROM activities WHERE id = $1`,
		fx.activityID, segmentID, versionID); err != nil {
		t.Fatalf("segment_effort: %v", err)
	}
}

func (fx liftDedupFixture) effortCount(t *testing.T) (count int) {
	t.Helper()
	if err := fx.pool.QueryRow(t.Context(), `SELECT effort_count FROM segments WHERE id = $1`, fx.segmentID).Scan(&count); err != nil {
		t.Fatalf("effort count: %v", err)
	}
	return count
}

func (fx liftDedupFixture) currentEffortSegments(t *testing.T) (ids []string) {
	t.Helper()
	if err := fx.pool.QueryRow(t.Context(), `
		SELECT COALESCE(array_agg(DISTINCT segment_id::text), '{}') FROM segment_efforts
		WHERE activity_id = $1 AND superseded_at IS NULL`, fx.activityID).Scan(&ids); err != nil {
		t.Fatalf("current efforts: %v", err)
	}
	return ids
}

// The ride on a drawn lift is the same ride the detection finds; counting its
// effort as well would count it twice.
func TestRecomputeLiftStatsCountsImportedLiftsOnly(t *testing.T) {
	fx := newLiftDedupFixture(t)
	fx.addEffort(t, fx.segmentID, fx.versionID)
	fx.addDrawnLift(t)
	// An effort that was replaced does not count either.
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO segment_efforts (activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s,
		                             distance_m, sport_type, sub_type, superseded_at, superseded_reason)
		SELECT id, $2, $3, user_id, started_at, 310, 610, 'skiing', 'generic', NOW(), 'admin_correction' FROM activities WHERE id = $1`,
		fx.activityID, fx.segmentID, fx.versionID); err != nil {
		t.Fatalf("replaced effort: %v", err)
	}
	if err := (&database.DB{Pool: fx.pool}).RecomputeLiftStats(t.Context(), fx.userID, fx.activityID); err != nil {
		t.Fatalf("RecomputeLiftStats: %v", err)
	}
	var count int
	var distance float64
	if err := fx.pool.QueryRow(t.Context(), `SELECT lift_count, lift_distance_m FROM activities WHERE id = $1`, fx.activityID).Scan(&count, &distance); err != nil {
		t.Fatalf("load activity: %v", err)
	}
	if count != 1 || distance != 600 {
		t.Fatalf("lifts = %d over %g m, want 1 over 600 m", count, distance)
	}
}

func TestRecalculateActivityLiftsKeepsDrawnLiftEfforts(t *testing.T) {
	fx := newLiftDedupFixture(t)
	fx.addEffort(t, fx.segmentID, fx.versionID)
	drawn := fx.addDrawnLift(t)
	// The counts for everyone leave out private activities.
	if _, err := fx.pool.Exec(t.Context(), `UPDATE activities SET visibility = 'public' WHERE id = $1`, fx.activityID); err != nil {
		t.Fatalf("visibility: %v", err)
	}
	db := &database.DB{Pool: fx.pool}
	if err := db.RefreshSegmentResults(t.Context(), fx.segmentID); err != nil {
		t.Fatalf("RefreshSegmentResults: %v", err)
	}
	if got := fx.effortCount(t); got != 1 {
		t.Fatalf("effort count of the imported lift = %d, want 1", got)
	}
	if err := db.RecalculateActivityLifts(t.Context(), fx.userID, fx.activityID, nil); err != nil {
		t.Fatalf("RecalculateActivityLifts: %v", err)
	}
	if got := fx.effortCount(t); got != 0 {
		t.Errorf("effort count of the imported lift = %d, want 0", got)
	}
	if got := fx.currentEffortSegments(t); !slices.Equal(got, []string{drawn}) {
		t.Fatalf("segments with efforts = %v, want the drawn lift %s", got, drawn)
	}
}

// Matching asks for affected segments without imported lifts. A recording
// without GPS has no lift rides, so it loses those efforts too.
func TestAffectedSegmentsAndImportedLifts(t *testing.T) {
	fx := newLiftDedupFixture(t)
	db := &database.DB{Pool: fx.pool}
	fx.addEffort(t, fx.segmentID, fx.versionID)
	drawn := fx.addDrawnLift(t)
	for withLifts, want := range map[bool][]string{false: {drawn}, true: {drawn, fx.segmentID}} {
		got, err := db.GetAffectedSegmentIDs(t.Context(), fx.activityID, withLifts)
		slices.Sort(got)
		slices.Sort(want)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("affected segments (imported lifts: %t) = %v, %v; want %v", withLifts, got, err, want)
		}
	}
	if err := db.RetireActivitySegments(t.Context(), fx.userID, fx.activityID); err != nil {
		t.Fatalf("RetireActivitySegments: %v", err)
	}
	if got := fx.currentEffortSegments(t); len(got) != 0 {
		t.Fatalf("segments with efforts = %v, want none", got)
	}
}

// Writers of recordings change the activity first and ask for the lock on its
// efforts then. The reset has to do the same, or both block each other.
func TestRecalculateActivityLiftsLocksTheActivityFirst(t *testing.T) {
	fx := newLiftDedupFixture(t)
	tx, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `UPDATE activities SET updated_at = now() WHERE id = $1`, fx.activityID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- (&database.DB{Pool: fx.pool}).RecalculateActivityLifts(t.Context(), fx.userID, fx.activityID, nil)
	}()
	deadline := time.After(30 * time.Second)
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("reset ended while the activity was being changed: %v", err)
		case <-deadline:
			t.Fatal("the reset does not wait for the change of the activity")
		case <-time.After(10 * time.Millisecond):
		}
		if err := tx.QueryRow(t.Context(), `
			SELECT EXISTS (SELECT 1 FROM pg_locks
			               WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `SET LOCAL lock_timeout = '3s'`); err != nil {
		t.Fatal(err)
	}
	if err := database.LockSegmentEffortReplacementTx(t.Context(), tx, fx.activityID, fx.userID); err != nil {
		t.Fatalf("the waiting reset holds the lock on the efforts: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RecalculateActivityLifts: %v", err)
	}
}

// Resetting lifts waits for a writer that replaces efforts of the same activity
// before it locks candidates or efforts that writer still changes.
func TestRecalculateActivityLiftsWaitsForEffortReplacement(t *testing.T) {
	fx := newLiftDedupFixture(t)
	fx.addEffort(t, fx.segmentID, fx.versionID)
	tx, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := database.LockSegmentEffortReplacementTx(t.Context(), tx, fx.activityID, fx.userID); err != nil {
		t.Fatal(err)
	}
	var candidateID string
	if err := fx.pool.QueryRow(t.Context(), `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, distance_m, ascent_m, descent_m, confidence, source, confirmed)
		SELECT id, started_at, started_at + interval '5 minutes', 300, 600, 100, 0, 'high', 'heuristic', true FROM activities WHERE id = $1
		RETURNING id`, fx.activityID).Scan(&candidateID); err != nil {
		t.Fatalf("candidate: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- (&database.DB{Pool: fx.pool}).RecalculateActivityLifts(t.Context(), fx.userID, fx.activityID, nil)
	}()
	deadline := time.After(30 * time.Second)
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("reset ended while efforts were being replaced: %v", err)
		case <-deadline:
			t.Fatal("the reset does not wait for the lock on the efforts")
		case <-time.After(10 * time.Millisecond):
		}
		// The transaction holds the lock of the activity, so a waiting session
		// of this database that asks for the same key is the reset.
		if err := tx.QueryRow(t.Context(), `
			SELECT EXISTS (
				SELECT 1 FROM pg_locks w JOIN pg_locks h USING (locktype, database, classid, objid, objsubid)
				WHERE w.locktype = 'advisory' AND NOT w.granted AND h.granted AND h.pid = pg_backend_pid())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `UPDATE activity_lift_candidates SET confirmed = false WHERE id = $1`, candidateID); err != nil {
		t.Fatalf("change the candidate: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `
		INSERT INTO segment_efforts (activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
		SELECT id, $2, $3, user_id, started_at + interval '1 minute', 200, 'skiing', 'generic' FROM activities WHERE id = $1`,
		fx.activityID, fx.segmentID, fx.versionID); err != nil {
		t.Fatalf("store an effort: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RecalculateActivityLifts: %v", err)
	}
	if got := fx.currentEffortSegments(t); len(got) != 0 {
		t.Fatalf("segments with efforts = %v, want none", got)
	}
}
