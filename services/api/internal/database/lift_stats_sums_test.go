package database_test

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// liftTotals are the five lift columns of an activity.
type liftTotals struct {
	count, durationS             int64
	ascentM, descentM, distanceM float64
}

// independentLiftTotalsSQL computes every total of activity $1 with its own
// pair of subqueries, one per source. It states the counting rules a second
// time, column by column, so that a mistake in the combined statement of
// RecomputeLiftStats shows up as a difference.
func independentLiftTotalsSQL(countUnconfirmed bool) string {
	confirmed := "AND confirmed = true"
	if countUnconfirmed {
		confirmed = ""
	}
	total := func(effortValue, candidateValue string) string {
		return fmt.Sprintf(`(
			SELECT %s FROM segment_efforts se
			JOIN segments s ON s.id = se.segment_id
			WHERE se.activity_id = $1 AND %s
			  AND se.superseded_at IS NULL
			  AND (EXISTS (
					SELECT 1 FROM activity_lift_candidates alc
					WHERE alc.segment_effort_id = se.id AND alc.activity_id = se.activity_id AND alc.confirmed = true AND NOT alc.rejected_by_user)
				OR NOT EXISTS (
					SELECT 1 FROM activity_lift_candidates alc WHERE alc.segment_effort_id = se.id AND alc.activity_id = se.activity_id))
		) + (
			SELECT %s FROM activity_lift_candidates
			WHERE activity_id = $1 %s AND segment_effort_id IS NULL
			  AND source = 'heuristic'
			  AND NOT rejected_by_user
		)`, effortValue, database.ImportedLiftSQL("s"), candidateValue, confirmed)
	}
	recorded := func(column string) string {
		return "(SELECT SUM(alc." + column + ") FROM activity_lift_candidates alc WHERE alc.segment_effort_id = se.id AND alc.activity_id = se.activity_id)"
	}
	return "SELECT " +
		total("COUNT(*)", "COUNT(*)") + ", " +
		total("COALESCE(SUM(se.elapsed_time_s), 0)", "COALESCE(SUM(duration_s), 0)") + ", " +
		total("COALESCE(SUM(COALESCE("+recorded("ascent_m")+", se.elevation_gain_m)), 0)", "COALESCE(SUM(ascent_m), 0)") + ", " +
		total("COALESCE(SUM("+recorded("descent_m")+"), 0)", "COALESCE(SUM(descent_m), 0)") + ", " +
		total("COALESCE(SUM(se.distance_m), 0)", "COALESCE(SUM(distance_m), 0)")
}

func (fx liftDedupFixture) independentLiftTotals(t *testing.T, activityID string, countUnconfirmed bool) (got liftTotals) {
	t.Helper()
	if err := fx.pool.QueryRow(t.Context(), independentLiftTotalsSQL(countUnconfirmed), activityID).
		Scan(&got.count, &got.durationS, &got.ascentM, &got.descentM, &got.distanceM); err != nil {
		t.Fatalf("independent totals: %v", err)
	}
	return got
}

func (fx liftDedupFixture) storedLiftTotals(t *testing.T, activityID string) (got liftTotals) {
	t.Helper()
	if err := fx.pool.QueryRow(t.Context(), `
		SELECT lift_count, lift_duration_s, lift_ascent_m, lift_descent_m, lift_distance_m
		FROM activities WHERE id = $1`, activityID).
		Scan(&got.count, &got.durationS, &got.ascentM, &got.descentM, &got.distanceM); err != nil {
		t.Fatalf("stored totals: %v", err)
	}
	return got
}

// liftEffort adds an effort of activityID on the given segment, starting the
// given number of minutes into the activity. The tests give every effort and
// every candidate a minute of its own; candidates must differ in their start
// time within an activity.
func (fx liftDedupFixture) liftEffort(t *testing.T, activityID, segmentID, versionID string, minute, elapsedS int,
	distanceM, gainM any, reverse, superseded bool,
) (id string) {
	t.Helper()
	id = uuid.NewString()
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO segment_efforts (id, activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s,
		                             distance_m, elevation_gain_m, is_reverse, sport_type, sub_type, in_leaderboard,
		                             superseded_at, superseded_reason)
		SELECT $1, a.id, $3, $4, a.user_id, a.started_at + make_interval(mins => $5), $6, $7, $8, $9,
		       'skiing', 'generic', false,
		       CASE WHEN $10 THEN NOW() END, CASE WHEN $10 THEN 'admin_correction' END
		FROM activities a WHERE a.id = $2`,
		id, activityID, segmentID, versionID, minute, elapsedS, distanceM, gainM, reverse, superseded); err != nil {
		t.Fatalf("segment_effort at minute %d: %v", minute, err)
	}
	return id
}

// liftCandidate adds a candidate row of activityID; effortID is nil for a ride
// that only the heuristic found.
func (fx liftDedupFixture) liftCandidate(t *testing.T, activityID string, minute int, effortID any, source string,
	confirmed, rejected bool, durationS int, ascentM float64, descentM, distanceM any,
) {
	t.Helper()
	if _, err := fx.pool.Exec(t.Context(), `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
		                                      confidence, confirmed, source, segment_effort_id, rejected_by_user)
		SELECT a.id, a.started_at + make_interval(mins => $10), a.started_at + make_interval(mins => $10, secs => $2),
		       $2, $3, $4, $5, 'high', $6, $7, $8, $9
		FROM activities a WHERE a.id = $1`,
		activityID, durationS, ascentM, descentM, distanceM, confirmed, source, effortID, rejected, minute); err != nil {
		t.Fatalf("lift candidate at minute %d: %v", minute, err)
	}
}

// setStaleLiftTotals stores totals that no fixture produces.
func (fx liftDedupFixture) setStaleLiftTotals(t *testing.T, activityID string) {
	t.Helper()
	if _, err := fx.pool.Exec(t.Context(), `
		UPDATE activities SET lift_count = 3, lift_duration_s = 3, lift_ascent_m = 3, lift_descent_m = 3, lift_distance_m = 3
		WHERE id = $1`, activityID); err != nil {
		t.Fatalf("stale totals: %v", err)
	}
}

// The statement of RecomputeLiftStats reads each source once for all five
// totals. For the rows listed here it must write what one independent sum per
// column yields.
func TestRecomputeLiftStatsMatchesIndependentSums(t *testing.T) {
	fx := newLiftDedupFixture(t)
	ctx := t.Context()
	lift, version := fx.segmentID, fx.versionID

	// Efforts on the imported lift that count.
	fx.liftEffort(t, fx.activityID, lift, version, 1, 300, 600.0, 100.0, false, false) // no candidate row
	fx.liftEffort(t, fx.activityID, lift, version, 2, 120, nil, 40.5, true, false)     // against the map, no distance
	fx.liftEffort(t, fx.activityID, lift, version, 3, 60, 100.0, nil, false, false)    // no elevation
	confirmedEffort := fx.liftEffort(t, fx.activityID, lift, version, 4, 200, 500.0, 80.0, false, false)
	fx.liftCandidate(t, fx.activityID, 21, confirmedEffort, "osm", true, false, 200, 80, 0.0, 500.0)
	mergedEffort := fx.liftEffort(t, fx.activityID, lift, version, 5, 400, 900.0, 150.0, false, false)
	fx.liftCandidate(t, fx.activityID, 22, mergedEffort, "osm", true, false, 180, 70, 0.0, 400.0)
	fx.liftCandidate(t, fx.activityID, 40, mergedEffort, "osm", true, false, 220, 80, 0.0, 500.0) // does not overlap the first
	// A confirmed heuristic ride that was matched to the lift counts through
	// its effort, not a second time as a heuristic ride.
	matchedEffort := fx.liftEffort(t, fx.activityID, lift, version, 10, 50, 25.0, 5.0, false, false)
	fx.liftCandidate(t, fx.activityID, 34, matchedEffort, "heuristic", true, false, 256000, 5, 0.0, 256000.0)
	// One confirmed candidate is enough; a second one that nobody confirmed
	// or rejected does not take the effort out.
	halfConfirmedEffort := fx.liftEffort(t, fx.activityID, lift, version, 11, 70, 35.0, 7.0, false, false)
	fx.liftCandidate(t, fx.activityID, 35, halfConfirmedEffort, "osm", true, false, 40, 4, 0.0, 20.0)
	fx.liftCandidate(t, fx.activityID, 36, halfConfirmedEffort, "osm", false, false, 30, 3, 0.0, 15.0)
	// Nor does one that the user rejected.
	partlyRejectedEffort := fx.liftEffort(t, fx.activityID, lift, version, 8, 80, 45.0, 9.0, true, false)
	fx.liftCandidate(t, fx.activityID, 26, partlyRejectedEffort, "osm", true, false, 40, 4, 0.0, 20.0)
	fx.liftCandidate(t, fx.activityID, 27, partlyRejectedEffort, "osm", true, true, 40, 5, 0.0, 25.0)

	// Efforts that do not count.
	rejectedEffort := fx.liftEffort(t, fx.activityID, lift, version, 6, 1000, 1000.0, 1000.0, false, false)
	fx.liftCandidate(t, fx.activityID, 24, rejectedEffort, "osm", true, true, 1000, 1000, 0.0, 1000.0)
	unconfirmedEffort := fx.liftEffort(t, fx.activityID, lift, version, 7, 2000, 2000.0, 2000.0, false, false)
	fx.liftCandidate(t, fx.activityID, 25, unconfirmedEffort, "osm", false, false, 2000, 2000, 0.0, 2000.0)
	fx.liftEffort(t, fx.activityID, lift, version, 9, 8000, 8000.0, 8000.0, false, true) // replaced
	fx.addDrawnLift(t)                                                                   // lift without a map ID

	// Rides that only the heuristic found.
	fx.liftCandidate(t, fx.activityID, 28, nil, "heuristic", true, false, 90, 25, nil, nil)
	fx.liftCandidate(t, fx.activityID, 29, nil, "heuristic", true, false, 30, 10, 2.5, 75.0)
	fx.liftCandidate(t, fx.activityID, 30, nil, "heuristic", false, false, 45, 12, 1.0, 50.0)        // not confirmed
	fx.liftCandidate(t, fx.activityID, 31, nil, "heuristic", true, true, 16000, 16000, 0.0, 16000.0) // rejected
	fx.liftCandidate(t, fx.activityID, 32, nil, "osm", true, false, 32000, 32000, 0.0, 32000.0)      // effort is gone

	// Another activity of the same user; its rides belong to it alone.
	other := uuid.NewString()
	if _, err := fx.pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash)
		VALUES ($1, $2, 'skiing', $3, $4, $5)`,
		other, fx.userID, time.Now().UTC().Add(-48*time.Hour).Truncate(time.Second),
		time.Now().UTC().Add(-46*time.Hour).Truncate(time.Second), uuid.NewString()); err != nil {
		t.Fatalf("other activity: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, statement := range []string{
			`DELETE FROM activity_lift_candidates WHERE activity_id = $1`,
			`DELETE FROM segment_efforts WHERE activity_id = $1`,
			`DELETE FROM activities WHERE id = $1`,
		} {
			if _, err := fx.pool.Exec(bg, statement, other); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	fx.liftEffort(t, other, lift, version, 1, 64000, 64000.0, 64000.0, false, false)
	fx.liftCandidate(t, other, 33, nil, "heuristic", true, false, 128000, 128000, 0.0, 128000.0)

	db := &database.DB{Pool: fx.pool}
	for _, tc := range []struct {
		name             string
		countUnconfirmed bool
		recompute        func(activityID string) error
		want             liftTotals
	}{
		{
			name: "confirmed rides",
			recompute: func(activityID string) error {
				return db.RecomputeLiftStats(ctx, fx.userID, activityID)
			},
			want: liftTotals{count: 10, durationS: 1400, ascentM: 426.5, descentM: 2.5, distanceM: 2280},
		},
		{
			name:             "unconfirmed heuristic rides too",
			countUnconfirmed: true,
			recompute: func(activityID string) error {
				_, err := fx.pool.Exec(ctx, database.LiftStatsUpdateSQL(true), activityID, fx.userID)
				return err
			},
			want: liftTotals{count: 11, durationS: 1445, ascentM: 438.5, descentM: 3.5, distanceM: 2330},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, activityID := range []string{fx.activityID, other} {
				if err := tc.recompute(activityID); err != nil {
					t.Fatalf("recompute: %v", err)
				}
				stored, independent := fx.storedLiftTotals(t, activityID), fx.independentLiftTotals(t, activityID, tc.countUnconfirmed)
				if stored != independent {
					t.Errorf("activity %s: stored %+v, independent sums %+v", activityID, stored, independent)
				}
			}
			if got := fx.storedLiftTotals(t, fx.activityID); got != tc.want {
				t.Errorf("totals = %+v, want %+v", got, tc.want)
			}
			wantOther := liftTotals{count: 2, durationS: 192000, ascentM: 192000, descentM: 0, distanceM: 192000}
			if got := fx.storedLiftTotals(t, other); got != wantOther {
				t.Errorf("totals of the other activity = %+v, want %+v", got, wantOther)
			}
		})
	}

	// The best efforts leave out the same rides that the totals count.
	info, err := db.GetBestEffortActivityInfo(ctx, fx.activityID)
	if err != nil || info == nil {
		t.Fatalf("GetBestEffortActivityInfo: %v, %v", info, err)
	}
	var seconds float64
	for _, ride := range info.Lifts {
		seconds += ride.End.Sub(ride.Start).Seconds()
	}
	if len(info.Lifts) != 10 || seconds != 1400 {
		t.Errorf("best efforts leave out %d rides of %.0f s, want 10 rides of 1400 s", len(info.Lifts), seconds)
	}
}

// Stale totals become zeros when no ride counts: without any rides, and with
// rides that are all excluded.
func TestRecomputeLiftStatsWritesZerosWithoutCountedRides(t *testing.T) {
	for name, addRides := range map[string]func(*testing.T, liftDedupFixture){
		"no rides": func(*testing.T, liftDedupFixture) {},
		"only excluded rides": func(t *testing.T, fx liftDedupFixture) {
			rejected := fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 1, 100, 100.0, 100.0, false, false)
			fx.liftCandidate(t, fx.activityID, 21, rejected, "osm", true, true, 100, 100, 0.0, 100.0)
			unconfirmed := fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 2, 200, 200.0, 200.0, true, false)
			fx.liftCandidate(t, fx.activityID, 22, unconfirmed, "osm", false, false, 200, 200, 0.0, 200.0)
			fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 3, 400, 400.0, 400.0, false, true) // replaced
			fx.liftCandidate(t, fx.activityID, 23, nil, "heuristic", false, false, 800, 800, 800.0, 800.0)
			fx.liftCandidate(t, fx.activityID, 24, nil, "heuristic", true, true, 1600, 1600, 1600.0, 1600.0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newLiftDedupFixture(t)
			addRides(t, fx)
			fx.setStaleLiftTotals(t, fx.activityID)
			if err := (&database.DB{Pool: fx.pool}).RecomputeLiftStats(t.Context(), fx.userID, fx.activityID); err != nil {
				t.Fatalf("RecomputeLiftStats: %v", err)
			}
			if got := fx.storedLiftTotals(t, fx.activityID); got != (liftTotals{}) {
				t.Errorf("totals = %+v, want zeros", got)
			}
			if got := fx.independentLiftTotals(t, fx.activityID, false); got != (liftTotals{}) {
				t.Errorf("independent sums = %+v, want zeros", got)
			}
		})
	}
}

// On a session bound to an account the statement writes the same totals for
// an activity of that account, and it does not touch an activity of another
// account.
func TestRecomputeLiftStatsOnAnAccountSession(t *testing.T) {
	mine, theirs := newLiftDedupFixture(t), newLiftDedupFixture(t)
	for i, fx := range []liftDedupFixture{mine, theirs} {
		scale := 1 + i // different totals per account
		fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 1, 300*scale, 600.0, 100.0, false, false)
		confirmed := fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 2, 120*scale, 250.0, 40.5, true, false)
		fx.liftCandidate(t, fx.activityID, 21, confirmed, "osm", true, false, 120, 0, 40.5, 250.0)
		rejected := fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 3, 1000, 1000.0, 1000.0, false, false)
		fx.liftCandidate(t, fx.activityID, 22, rejected, "osm", true, true, 1000, 1000, 0.0, 1000.0)
		fx.liftCandidate(t, fx.activityID, 23, nil, "heuristic", true, false, 90*scale, 25, 2.5, 75.0)
		fx.setStaleLiftTotals(t, fx.activityID)
	}
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	ctx := dbaccount.As(t.Context(), mine.userID)

	if err := db.RecomputeLiftStats(ctx, mine.userID, theirs.activityID); err != nil {
		t.Fatalf("RecomputeLiftStats for the activity of another account: %v", err)
	}
	stale := liftTotals{count: 3, durationS: 3, ascentM: 3, descentM: 3, distanceM: 3}
	if got := theirs.storedLiftTotals(t, theirs.activityID); got != stale {
		t.Errorf("totals of the other account = %+v, want them untouched (%+v)", got, stale)
	}

	if err := db.RecomputeLiftStats(ctx, mine.userID, mine.activityID); err != nil {
		t.Fatalf("RecomputeLiftStats: %v", err)
	}
	want := liftTotals{count: 3, durationS: 510, ascentM: 125, descentM: 43, distanceM: 925}
	if got := mine.storedLiftTotals(t, mine.activityID); got != want {
		t.Errorf("totals = %+v, want %+v", got, want)
	}
	if got := mine.independentLiftTotals(t, mine.activityID, false); got != want {
		t.Errorf("independent sums = %+v, want %+v", got, want)
	}
	if got := theirs.storedLiftTotals(t, theirs.activityID); got != stale {
		t.Errorf("totals of the other account = %+v, want them untouched (%+v)", got, stale)
	}
}

// Lifts of one ride can overlap. The time they share counts once, in the totals
// and in the ascent of the ride.
func TestOverlappingLiftsOfARideCountOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		second          [2]int // seconds after the start of the first, which takes 100 s
		ascent, descent float64
	}{
		"same time":    {[2]int{1, 100}, 100, 20},
		"inside":       {[2]int{20, 60}, 100, 20},
		"half outside": {[2]int{50, 150}, 130, 25},
		"apart":        {[2]int{100, 200}, 160, 30},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newLiftDedupFixture(t)
			pool, accounts := strict.Open(t)
			db := &database.DB{Pool: pool, Accounts: accounts}
			ctx := dbaccount.As(t.Context(), fx.userID)
			effort := fx.liftEffort(t, fx.activityID, fx.segmentID, fx.versionID, 1, 200, 600.0, 7.0, false, false)
			fx.liftCandidate(t, fx.activityID, 1, effort, "osm", true, false, 100, 100, 20.0, 300.0)
			fx.liftCandidate(t, fx.activityID, 2, effort, "osm", false, false, 100, 60, 10.0, 300.0)
			if _, err := fx.pool.Exec(t.Context(), `
				UPDATE activity_lift_candidates c
				SET started_at = a.started_at + make_interval(mins => 1, secs => $2),
				    ended_at = a.started_at + make_interval(mins => 1, secs => $3)
				FROM activities a WHERE a.id = c.activity_id AND a.id = $1 AND c.ascent_m = 60`,
				fx.activityID, tc.second[0], tc.second[1]); err != nil {
				t.Fatal(err)
			}
			if err := db.RecomputeLiftMeters(ctx, fx.userID, fx.activityID); err != nil {
				t.Fatal(err)
			}
			if err := db.RecomputeLiftStats(ctx, fx.userID, fx.activityID); err != nil {
				t.Fatal(err)
			}
			got := fx.storedLiftTotals(t, fx.activityID)
			if got.count != 1 || math.Abs(got.ascentM-tc.ascent) > 0.01 || math.Abs(got.descentM-tc.descent) > 0.01 {
				t.Errorf("totals = %+v, want one ride with %.0f m up and %.0f m down", got, tc.ascent, tc.descent)
			}
			var gain float64
			if err := fx.pool.QueryRow(t.Context(), `SELECT elevation_gain_m FROM segment_efforts WHERE id = $1`, effort).Scan(&gain); err != nil || math.Abs(gain-tc.ascent) > 0.01 {
				t.Errorf("ascent of the ride = %v, %v; want %.0f m", gain, err, tc.ascent)
			}
		})
	}
}
