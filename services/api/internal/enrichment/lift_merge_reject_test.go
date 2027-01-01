package enrichment

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
)

// mergedRide returns an activity and a plan with one ride on one lift,
// interrupted by a stop: two lifts of a minute each within four minutes.
func mergedRide(t *testing.T) (db *database.DB, owner *pgxpool.Pool, user, activity string, plan streamLiftPlan) {
	t.Helper()
	owner = testdb.Open(t)
	pool, accounts := strict.Open(t)
	user, activity, candidates, base := liftBatchFixture(t, owner)
	ride := func(from time.Duration) lifts.RideWithIndices {
		start := base.Add(from)
		return lifts.RideWithIndices{Ride: lifts.LiftRide{
			StartedAt: start, EndedAt: start.Add(time.Minute), DurationS: 60, AscentM: 50, DistanceM: 180, Confidence: "high",
		}}
	}
	return &database.DB{Pool: pool, Accounts: accounts}, owner, user, activity, streamLiftPlan{
		rides:         []lifts.RideWithIndices{ride(0), ride(3 * time.Minute)},
		osmCandidates: candidates,
		stage2: []lifts.SnapResult{
			{RideIdx: 0, Action: lifts.SnapActionSnap, IsCableHoldMerge: true, MergedRideIndices: []int{0, 1}},
			{RideIdx: 1, Action: lifts.SnapActionSnap, IsCableHoldMerge: true, SuppressedByMerge: true, MergedRideIndices: []int{0}},
		},
	}
}

// Several lifts can belong to one ride, interrupted by a stop. The ride is only
// left out if the user rejected all of them. Otherwise it is stored once with
// its own values, and the rejected lifts stay a part of it, with the meters of
// the part between the ends of the lift.
func TestPartlyRejectedMergedRide(t *testing.T) {
	db, owner, user, activity, plan := mergedRide(t)
	ctx := dbaccount.As(t.Context(), user)
	for name, tc := range map[string]struct {
		rejected    []int
		rides, open int
	}{
		"none":   {rides: 1, open: 2},
		"first":  {rejected: []int{0}, rides: 1, open: 1},
		"second": {rejected: []int{1}, rides: 1, open: 1},
		"both":   {rejected: []int{0, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := owner.Exec(t.Context(), `DELETE FROM activity_lift_candidates WHERE activity_id = $1`, activity); err != nil {
				t.Fatal(err)
			}
			for _, i := range tc.rejected {
				r := plan.rides[i].Ride
				if _, err := owner.Exec(t.Context(), `
					INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, source, rejected_by_user, meters_due_at)
					VALUES ($1, $2, $3, $4, 999, 0, $5, 'high', 'osm', true, NULL)`, activity, r.StartedAt, r.EndedAt, r.DurationS, r.DistanceM); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := persistStreamLiftPlan(ctx, db, user, activity, plan, liftRun{derivedFollows: true}); err != nil {
				t.Fatalf("store the lifts: %v", err)
			}
			var rides, seconds, open, rejected, linked int
			if err := owner.QueryRow(t.Context(), `
				SELECT count(DISTINCT se.id), COALESCE(max(se.elapsed_time_s), 0),
				       count(alc.id) FILTER (WHERE NOT alc.rejected_by_user AND alc.segment_effort_id = se.id),
				       (SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1 AND rejected_by_user),
				       count(alc.id) FILTER (WHERE alc.rejected_by_user AND alc.segment_effort_id = se.id)
				FROM segment_efforts se LEFT JOIN activity_lift_candidates alc ON alc.activity_id = se.activity_id
				WHERE se.activity_id = $1`, activity).Scan(&rides, &seconds, &open, &rejected, &linked); err != nil {
				t.Fatal(err)
			}
			if rides != tc.rides || seconds != tc.rides*240 || open != tc.open || rejected != len(tc.rejected) || linked != rejected*rides {
				t.Errorf("%d rides of %d s for %d open lifts, %d rejected, %d of them linked; want %d of %d s for %d, %d rejected",
					rides, seconds, open, rejected, linked, tc.rides, tc.rides*240, tc.open, len(tc.rejected))
			}
			// The recording covers the first lift.
			var ascent float64
			if err := owner.QueryRow(t.Context(), `SELECT ascent_m FROM activity_lift_candidates WHERE activity_id = $1 AND started_at = $2`,
				activity, plan.rides[0].Ride.StartedAt).Scan(&ascent); err != nil || rides == 1 && (ascent < 40 || ascent > 50) {
				t.Errorf("first lift: %.0f m, %v; want the 50 m of the recording", ascent, err)
			}
		})
	}
}

// Such a ride counts whole as long as the user has confirmed one of its lifts
// and not rejected it, and not at all once all are rejected. The next detection
// changes nothing about that.
func TestMergedRideCountsWhole(t *testing.T) {
	db, owner, user, activity, plan := mergedRide(t)
	ctx := dbaccount.As(t.Context(), user)
	process := func() {
		t.Helper()
		if _, _, err := persistStreamLiftPlan(ctx, db, user, activity, plan, liftRun{derivedFollows: true}); err != nil {
			t.Fatal(err)
		}
		if err := db.RecomputeLiftStats(ctx, user, activity, database.WithDerivedFollows()); err != nil {
			t.Fatal(err)
		}
	}
	type totals struct {
		count, seconds   int
		distance, ascent float64
	}
	whole := totals{count: 1, seconds: 240, distance: plan.osmCandidates[0].LengthM}
	check := func(what string, want totals) {
		t.Helper()
		for _, when := range []string{"at once", "after the next detection"} {
			var got totals
			if err := owner.QueryRow(t.Context(), `SELECT lift_count, lift_duration_s, lift_distance_m, lift_ascent_m FROM activities WHERE id = $1`, activity).
				Scan(&got.count, &got.seconds, &got.distance, &got.ascent); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s, %s: %+v, want %+v", what, when, got, want)
			}
			process()
		}
	}
	decide := func(ride int, decision func(ctx context.Context, user, lift, activity string) error) {
		t.Helper()
		var lift string
		if err := owner.QueryRow(t.Context(), `SELECT id FROM activity_lift_candidates WHERE activity_id = $1 AND started_at = $2`,
			activity, plan.rides[ride].Ride.StartedAt).Scan(&lift); err != nil {
			t.Fatal(err)
		}
		if err := decision(ctx, user, lift, activity); err != nil {
			t.Fatal(err)
		}
	}
	process()
	if err := owner.QueryRow(t.Context(), `SELECT elevation_gain_m FROM segment_efforts WHERE activity_id = $1`, activity).Scan(&whole.ascent); err != nil || whole.ascent == 0 {
		t.Fatalf("ascent of the ride = %v, %v", whole.ascent, err)
	}
	check("all open", totals{})
	decide(0, db.ConfirmLiftCandidate)
	check("one confirmed", whole)
	decide(1, db.RejectLiftCandidate)
	check("the other rejected", whole)
	decide(0, db.RejectLiftCandidate)
	check("all rejected", totals{})

	decide(0, func(ctx context.Context, user, lift, activity string) error {
		if _, lost, err := db.RestoreLiftCandidate(ctx, user, lift); err != nil || !lost {
			t.Errorf("restored lift without a ride: %t, %v", lost, err)
		}
		_, err := storeRideOfLift(ctx, db, user, activity, plan, lift)
		return err
	})
	decide(0, db.ConfirmLiftCandidate)
	check("one restored and confirmed", whole)
}
