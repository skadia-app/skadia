package database

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// liftEffortFixture is a bike ride of 30 km and 1500 m of ascent. A confirmed
// lift covered 3 km and 700 m of it; an unconfirmed and a rejected one do not
// count.
type liftEffortFixture struct {
	db                 *DB
	userID, activityID string
	lift               bestefforts.TimeRange
}

func newLiftEffortFixture(t *testing.T) liftEffortFixture {
	t.Helper()
	db, userID, activityID := bestEffortsCleanupDB(t)
	start := time.Date(2024, 6, 1, 8, 0, 0, 0, time.UTC)
	f := liftEffortFixture{db: db, userID: userID, activityID: activityID,
		lift: bestefforts.TimeRange{Start: start.Add(time.Hour), End: start.Add(70 * time.Minute)}}
	f.exec(t, `UPDATE activities SET sport_type = 'cycling', started_at = $2, ended_at = $2::timestamptz + interval '4 hours',
		elapsed_time_s = 14400, distance_m = 30000, elevation_gain_m = 1500 WHERE id = $1`, activityID, start)
	f.addLift(t, f.lift.Start, f.lift.End, true, false)
	f.addLift(t, start.Add(2*time.Hour), start.Add(130*time.Minute), false, false)
	f.addLift(t, start.Add(3*time.Hour), start.Add(190*time.Minute), true, true)
	return f
}

func (f liftEffortFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f liftEffortFixture) addLift(t *testing.T, from, to time.Time, confirmed, rejected bool) {
	t.Helper()
	f.exec(t, `INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m,
			distance_m, confidence, confirmed, rejected_by_user)
		VALUES ($1, $2, $3, 600, 700, 0, 3000, 'high', $4, $5)`, f.activityID, from, to, confirmed, rejected)
}

func (f liftEffortFixture) recomputeLifts(t *testing.T, opts ...RecomputeOpt) {
	t.Helper()
	if err := f.db.RecomputeLiftStats(t.Context(), f.userID, f.activityID, opts...); err != nil {
		t.Fatal(err)
	}
}

// takeQueued reports whether a recompute of the activity was queued and
// removes the request.
func (f liftEffortFixture) takeQueued(t *testing.T, activityID string) bool {
	t.Helper()
	tag, err := f.db.Pool.Exec(t.Context(), `DELETE FROM activity_derived_recompute_queue
		WHERE activity_id = $1 AND recompute_derived`, activityID)
	if err != nil {
		t.Fatal(err)
	}
	return tag.RowsAffected() == 1
}

func (f liftEffortFixture) expectInfo(t *testing.T, step, activityID string, distanceM, gainM float64, lifts ...bestefforts.TimeRange) {
	t.Helper()
	info, err := f.db.GetBestEffortActivityInfo(t.Context(), activityID)
	if err != nil || info == nil {
		t.Fatalf("%s: info %v, %v", step, info, err)
	}
	all, err := f.db.GetBestEffortRecalcActivities(t.Context(), f.userID)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	at := slices.IndexFunc(all, func(a bestefforts.ActivityInfo) bool { return a.ID == activityID })
	if at < 0 {
		t.Fatalf("%s: not among the activities to recalculate", step)
	}
	for name, got := range map[string]bestefforts.ActivityInfo{"single": *info, "all": all[at]} {
		same := slices.EqualFunc(got.Lifts, lifts, func(a, b bestefforts.TimeRange) bool {
			return a.Start.Equal(b.Start) && a.End.Equal(b.End)
		})
		if got.DistanceM != distanceM || got.ElevationGainM != gainM || !same {
			t.Errorf("%s (%s): %.0f m, %.0f m of ascent, lifts %v; want %.0f, %.0f, %v",
				step, name, got.DistanceM, got.ElevationGainM, got.Lifts, distanceM, gainM, lifts)
		}
	}
}

func TestBestEffortInputLeavesOutCountedLifts(t *testing.T) {
	f := newLiftEffortFixture(t)
	f.exec(t, `INSERT INTO activity_climbs (activity_id, climb_number, start_distance_m, end_distance_m, length_m, elevation_gain_m, avg_gradient_pct, max_gradient_pct)
		VALUES ($1, 1, 0, 5000, 5000, 400, 8, 12), ($1, 2, 9000, 12000, 3000, 700, 23, 30)`, f.activityID)
	f.recomputeLifts(t)
	f.expectInfo(t, "confirmed lift", f.activityID, 27000, 800, f.lift)
	info, err := f.db.GetBestEffortActivityInfo(t.Context(), f.activityID)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(info.Climbs, func(a, b bestefforts.Climb) int { return int(a.StartDistanceM - b.StartDistanceM) })
	want := []bestefforts.Climb{{EndDistanceM: 5000, GainM: 400}, {StartDistanceM: 9000, EndDistanceM: 12000, GainM: 700}}
	if !slices.Equal(info.Climbs, want) {
		t.Errorf("climbs = %+v, want %+v", info.Climbs, want)
	}
}

func TestChangedLiftsQueueRecompute(t *testing.T) {
	f := newLiftEffortFixture(t)
	f.recomputeLifts(t)
	if !f.takeQueued(t, f.activityID) {
		t.Error("new lift queued no recompute")
	}
	f.recomputeLifts(t)
	if f.takeQueued(t, f.activityID) {
		t.Error("unchanged lifts queued a recompute")
	}
	f.exec(t, `UPDATE activity_lift_candidates SET rejected_by_user = true WHERE activity_id = $1`, f.activityID)
	f.recomputeLifts(t, WithDerivedFollows())
	if f.takeQueued(t, f.activityID) {
		t.Error("recompute queued although the caller does it")
	}
	f.expectInfo(t, "rejected lift", f.activityID, 30000, 1500)

	f.exec(t, `UPDATE activity_lift_candidates SET rejected_by_user = false WHERE activity_id = $1`, f.activityID)
	f.recomputeLifts(t, WithDerivedFollows())
	if err := f.db.RecalculateActivityLifts(t.Context(), f.userID, f.activityID, nil); err != nil {
		t.Fatal(err)
	}
	if !f.takeQueued(t, f.activityID) {
		t.Error("removing all lifts queued no recompute")
	}
}

func TestMovedCountedLiftQueuesRecomputeWithUnchangedTotals(t *testing.T) {
	f := newLiftEffortFixture(t)
	f.recomputeLifts(t)
	if !f.takeQueued(t, f.activityID) {
		t.Fatal("initial lift queued no recompute")
	}
	ctx := t.Context()
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	before, err := CountedLiftRangesTx(ctx, tx, f.activityID)
	if err != nil {
		t.Fatal(err)
	}
	moved := bestefforts.TimeRange{Start: f.lift.Start.Add(time.Minute), End: f.lift.End.Add(time.Minute)}
	if _, err := tx.Exec(ctx, `UPDATE activity_lift_candidates SET started_at = $2, ended_at = $3
		WHERE activity_id = $1 AND confirmed AND NOT rejected_by_user`, f.activityID, moved.Start, moved.End); err != nil {
		t.Fatal(err)
	}
	queued, err := QueueCountedLiftRangeChangeTx(ctx, tx, f.userID, f.activityID, before, false)
	if err != nil || !queued {
		t.Fatalf("moved lift queued = %v, %v", queued, err)
	}
	after, err := CountedLiftRangesTx(ctx, tx, f.activityID)
	if err != nil {
		t.Fatal(err)
	}
	if queued, err := QueueCountedLiftRangeChangeTx(ctx, tx, f.userID, f.activityID, after, false); err != nil || queued {
		t.Fatalf("identical intervals queued = %v, %v", queued, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The request belongs to the committed interval change, independent of
	// the later refresh of the unchanged activity totals.
	var pending bool
	if err := f.db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_derived_recompute_queue
		WHERE activity_id = $1 AND recompute_derived)`, f.activityID).Scan(&pending); err != nil || !pending {
		t.Fatalf("interval change not queued after commit: %v, %v", pending, err)
	}
	f.recomputeLifts(t, WithQueuedLiftRangeChange())
	f.expectInfo(t, "shifted lift", f.activityID, 27000, 800, moved)
	if !f.takeQueued(t, f.activityID) {
		t.Error("shifted lift left no recompute request")
	}
	f.recomputeLifts(t)
	if f.takeQueued(t, f.activityID) {
		t.Error("unchanged aggregates queued again")
	}
}

// Totals that were never written count as no lifts.
func TestActivityWithoutLiftsQueuesNoRecompute(t *testing.T) {
	db, userID, activityID := bestEffortsCleanupDB(t)
	f := liftEffortFixture{db: db, userID: userID, activityID: activityID}
	f.exec(t, `UPDATE activities SET lift_count = NULL, lift_duration_s = NULL WHERE id = $1`, activityID)
	f.recomputeLifts(t)
	if f.takeQueued(t, activityID) {
		t.Error("activity without lifts queued a recompute")
	}
}

func TestLiftSubtractionSwitchAppliesToBestEfforts(t *testing.T) {
	f := newLiftEffortFixture(t)
	f.recomputeLifts(t)
	f.takeQueued(t, f.activityID)
	parent := insertBestEffortEligibilityActivity(t, f.db, f.userID, "lift-switch-whole", ", num_sessions")
	toggle := func(activityID string, keepLifts bool) {
		t.Helper()
		if _, err := f.db.UpdateActivity(t.Context(), activityID, f.userID, &model.ActivityUpdate{ExcludeLiftSubtraction: &keepLifts}); err != nil {
			t.Fatal(err)
		}
	}

	toggle(f.activityID, true)
	if !f.takeQueued(t, f.activityID) {
		t.Error("switch queued no recompute")
	}
	f.expectInfo(t, "own switch", f.activityID, 30000, 1500)
	toggle(f.activityID, true)
	if f.takeQueued(t, f.activityID) {
		t.Error("unchanged switch queued a recompute")
	}
	toggle(f.activityID, false)
	f.takeQueued(t, f.activityID)
	f.expectInfo(t, "own switch off", f.activityID, 27000, 800, f.lift)

	// A leg follows the switch of its multisport activity.
	f.exec(t, `UPDATE activities SET parent_id = $2 WHERE id = $1`, f.activityID, parent)
	toggle(parent, true)
	if !f.takeQueued(t, f.activityID) {
		t.Error("switch of the whole queued no recompute of the leg")
	}
	f.expectInfo(t, "switch of the whole", f.activityID, 30000, 1500)
}

// The switch of a multisport activity ends with it: its legs leave their lifts
// out again.
func TestDeletedWholeQueuesRecomputeOfItsLegs(t *testing.T) {
	f := newLiftEffortFixture(t)
	f.recomputeLifts(t)
	for _, keepsLifts := range []bool{true, false} {
		whole := insertBestEffortEligibilityActivity(t, f.db, f.userID, "deleted-whole-"+strconv.FormatBool(keepsLifts), ", num_sessions")
		f.exec(t, `UPDATE activities SET exclude_lift_subtraction = $2 WHERE id = $1`, whole, keepsLifts)
		f.exec(t, `UPDATE activities SET parent_id = $2 WHERE id = $1`, f.activityID, whole)
		f.takeQueued(t, f.activityID)
		if err := f.db.DeleteActivity(t.Context(), f.userID, whole); err != nil {
			t.Fatal(err)
		}
		if queued := f.takeQueued(t, f.activityID); queued != keepsLifts {
			t.Errorf("whole with lifts counted = %t: recompute queued = %t", keepsLifts, queued)
		}
		f.expectInfo(t, "leg without its whole", f.activityID, 27000, 800, f.lift)
	}
}
