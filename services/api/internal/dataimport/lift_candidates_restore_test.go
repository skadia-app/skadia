package dataimport

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// An archive has the lifts with their reviews, but not the segment efforts of
// the rides. The restored lifts stand for the rides on their own: each ride
// that counted before the export counts once, also after a recount.
func TestRestoredLiftsCountWithoutTheirEfforts(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	userID := createTestUser(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	sourceUser, oldActivity := uuid.NewString(), uuid.NewString()
	confirmedPair, reviewedPair, partlyRejectedPair := uuid.NewString(), uuid.NewString(), uuid.NewString()
	openPair, rejectedPair := uuid.NewString(), uuid.NewString()
	lifts := []struct {
		effort              any
		source              string
		confirmed, rejected bool
		wantSource          string
	}{
		0: {nil, "heuristic", true, false, "heuristic"},
		1: {uuid.NewString(), "osm", true, false, "heuristic"},
		2: {uuid.NewString(), "osm", false, false, "heuristic"},
		3: {uuid.NewString(), "osm", true, true, "heuristic"},
		// A ride with a stop on the cable has several lifts for one effort.
		4: {confirmedPair, "osm", true, false, "heuristic"},
		5: {confirmedPair, "osm", true, false, "osm"},
		6: {reviewedPair, "osm", false, false, "osm"},
		7: {reviewedPair, "osm", true, false, "heuristic"},
		// It counts as long as one lift is confirmed and not rejected, whichever.
		8: {partlyRejectedPair, "osm", true, true, "osm"},
		9: {partlyRejectedPair, "osm", true, false, "heuristic"},
		// Without an effort in the export the lift did not count before.
		10: {nil, "osm", true, false, "osm"},
		// A confirmation of the open one would count the ride.
		11: {openPair, "osm", false, true, "osm"},
		12: {openPair, "osm", false, false, "heuristic"},
		13: {rejectedPair, "osm", true, true, "heuristic"},
		14: {rejectedPair, "osm", false, true, "osm"},
	}
	// The rides 0, 1, 4, 7 and 9. A review of 2 or 12 adds one.
	const wantCount = 5

	start := func(i int) time.Time { return now.Add(time.Duration(i) * 10 * time.Minute) }
	stamp := func(at time.Time) string { return at.Format(time.RFC3339) }
	rows := make([]map[string]any, len(lifts))
	for i, l := range lifts {
		rows[i] = map[string]any{
			"id": uuid.NewString(), "activity_id": oldActivity,
			"started_at": stamp(start(i)), "ended_at": stamp(start(i).Add(5 * time.Minute)),
			"duration_s": 300, "ascent_m": 100.0, "distance_m": 600.0, "descent_m": 0.0, "confidence": "high",
			"confirmed": l.confirmed, "source": l.source, "rejected_by_user": l.rejected,
			"segment_effort_id": l.effort, "created_at": stamp(now),
		}
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    sourceUser,
		schemaMigration: currentSchemaMigration(t, pool),
		columns: map[string][]string{
			"activities": {
				"id", "user_id", "title", "sport_type", "started_at", "ended_at",
				"visibility", "is_manual_entry", "lift_count", "created_at", "updated_at",
			},
			"activity_lift_candidates": {
				"id", "activity_id", "started_at", "ended_at", "duration_s", "ascent_m", "distance_m", "descent_m",
				"confidence", "confirmed", "source", "rejected_by_user", "segment_effort_id", "created_at",
			},
		},
		activities: []map[string]any{{
			"id": oldActivity, "user_id": sourceUser, "title": "Restored", "sport_type": "skiing",
			"started_at": stamp(now), "ended_at": stamp(start(len(lifts))), "visibility": "private",
			"is_manual_entry": false, "lift_count": wantCount, "created_at": stamp(now), "updated_at": stamp(now),
		}},
		extraFiles: map[string][]byte{"data/activity_lift_candidates.json": mustMarshalJSON(t, rows)},
	})
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("RunImport errors: %+v", result.Errors)
	}

	var activityID string
	if err := pool.QueryRow(ctx, `SELECT id FROM activities WHERE user_id = $1`, userID).Scan(&activityID); err != nil {
		t.Fatal(err)
	}
	for i, l := range lifts {
		var effort *string
		var source string
		var confirmed, rejected bool
		if err := pool.QueryRow(ctx, `
			SELECT segment_effort_id::text, source, confirmed, rejected_by_user
			FROM activity_lift_candidates WHERE activity_id = $1 AND started_at = $2`,
			activityID, start(i)).Scan(&effort, &source, &confirmed, &rejected); err != nil {
			t.Fatalf("lift %d: %v", i, err)
		}
		if effort != nil {
			t.Errorf("lift %d keeps the effort %s, which is not part of the archive", i, *effort)
		}
		if source != l.wantSource || confirmed != l.confirmed || rejected != l.rejected {
			t.Errorf("lift %d: source %s, confirmed %v, rejected %v; want %s, %v, %v",
				i, source, confirmed, rejected, l.wantSource, l.confirmed, l.rejected)
		}
	}

	db := &database.DB{Pool: pool}
	expectCount := func(step string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `SELECT lift_count FROM activities WHERE id = $1`, activityID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %d lifts count, want %d", step, got, want)
		}
	}
	expectCount("restored", wantCount)
	if err := db.RecomputeLiftStats(ctx, userID, activityID); err != nil {
		t.Fatal(err)
	}
	expectCount("recounted", wantCount)

	for i, unreviewed := range []int{2, 12} {
		var candidateID string
		if err := pool.QueryRow(ctx, `SELECT id FROM activity_lift_candidates WHERE activity_id = $1 AND started_at = $2`,
			activityID, start(unreviewed)).Scan(&candidateID); err != nil {
			t.Fatal(err)
		}
		if err := db.ConfirmLiftCandidate(ctx, userID, candidateID, activityID); err != nil {
			t.Fatal(err)
		}
		expectCount("confirmed another lift", wantCount+1+i)
	}
}

// A lift whose effort is stored with its activity keeps both, also if the
// activity is added during a restore.
func TestLiftsWithAStoredEffortStayDuringRestore(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	userID := createTestUser(t, pool)
	now := time.Now().UTC().Truncate(time.Second)
	activityID, segmentID, versionID, effortID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO activities (id, user_id, title, sport_type, started_at, ended_at)
		VALUES ($1, $2, 'Example', 'skiing', $3, $4)`, activityID, userID, now, now.Add(time.Hour))
	exec(`INSERT INTO segments (id, name, segment_type, osm_lift_id, distance_m, elevation_gain_m, sport_group, created_by)
		VALUES ($1, 'Example lift', 'lift', $3, 600, 100, 'skiing', $2)`, segmentID, userID, time.Now().UnixNano())
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(1.0 1.0, 1.005 1.0)', 4326), CURRENT_DATE, $3)`, versionID, segmentID, userID)
	exec(`INSERT INTO segment_efforts (id, activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s,
			distance_m, elevation_gain_m, is_reverse, sport_type, sub_type, in_leaderboard, is_lift_segment_match)
		VALUES ($1, $2, $3, $4, $5, $6, 300, 600, 100, false, 'skiing', 'generic', false, true)`,
		effortID, activityID, segmentID, versionID, userID, now)
	exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, distance_m,
			confidence, confirmed, source, segment_effort_id)
		VALUES ($1, $2, $3, 300, 100, 600, 'high', true, 'osm', $4)`, activityID, now, now.Add(5*time.Minute), effortID)

	if err := detachRestoredLiftsTx(ctx, tx, userID); err != nil {
		t.Fatal(err)
	}
	var effort, source string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(segment_effort_id::text, 'none'), source FROM activity_lift_candidates WHERE activity_id = $1`,
		activityID).Scan(&effort, &source); err != nil {
		t.Fatal(err)
	}
	if effort != effortID || source != "osm" {
		t.Errorf("effort %s, source %s; want %s, osm", effort, source, effortID)
	}
}
