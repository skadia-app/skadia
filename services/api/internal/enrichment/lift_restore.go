package enrichment

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
)

// foundRide is a ride on a lift from map data as the detection would store it.
type foundRide struct {
	osm                lifts.OSMLiftCandidate
	startedAt          time.Time
	durationS          int
	distanceM, ascentM float64
	isReverse          bool
	mapOnly, merged    bool
}

func (r foundRide) endedAt() time.Time {
	return r.startedAt.Add(time.Duration(r.durationS) * time.Second)
}

// storeRideOfLift stores the ride of one lift from map data that has none,
// because the lift was rejected when the activity was last processed. It removes
// nothing and leaves the decisions about all lifts alone. Without a matching ride
// in plan the lift stays as it is. The caller holds the lift lock.
func storeRideOfLift(ctx context.Context, db *database.DB, userID, activityID string, plan streamLiftPlan, liftID string) (liftResult, error) {
	const withoutRide = `FROM activity_lift_candidates
		WHERE id = $1 AND activity_id = $2 AND source = 'osm' AND segment_effort_id IS NULL AND NOT rejected_by_user`
	var from, to time.Time
	err := db.Pool.QueryRow(ctx, `SELECT started_at, ended_at `+withoutRide, liftID, activityID).Scan(&from, &to)
	if errors.Is(err, pgx.ErrNoRows) {
		return liftResult{}, nil
	}
	if err != nil {
		return liftResult{}, fmt.Errorf("load the restored lift: %w", err)
	}
	ride, found, err := findRide(ctx, db, userID, activityID, plan, from, to)
	if err != nil || !found {
		return liftResult{}, err
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return liftResult{}, fmt.Errorf("store the ride of a lift: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a no-op after the commit
	if err := lockLiftActivityTx(ctx, tx, userID, activityID); err != nil {
		return liftResult{}, err
	}
	if _, err := database.LockImportedLiftEffortsTx(ctx, tx, activityID, userID, ride.osm.SegmentID); err != nil {
		return liftResult{}, fmt.Errorf("store the ride of a lift: %w", err)
	}
	if err := database.LockActivityEffortsTx(ctx, tx, activityID); err != nil {
		return liftResult{}, fmt.Errorf("store the ride of a lift: %w", err)
	}
	if err := tx.QueryRow(ctx, `SELECT 1 `+withoutRide+` FOR NO KEY UPDATE`, liftID, activityID).Scan(new(int)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return liftResult{}, nil
		}
		return liftResult{}, fmt.Errorf("lock the restored lift: %w", err)
	}

	// The ride can be stored already, for another lift it belongs to.
	var effortID string
	err = tx.QueryRow(ctx, `
		SELECT se.id::text FROM segment_efforts se
		JOIN segments s ON s.id = se.segment_id
		WHERE se.activity_id = $1 AND `+database.ImportedLiftSQL("s")+` AND se.superseded_at IS NULL
		  AND LEAST(se.started_at + make_interval(secs => se.elapsed_time_s), $3) - GREATEST(se.started_at, $2)
		      > 0.5 * (GREATEST(se.started_at + make_interval(secs => se.elapsed_time_s), $3) - LEAST(se.started_at, $2))
		ORDER BY se.segment_id <> $4, se.started_at, se.id LIMIT 1`,
		activityID, ride.startedAt, ride.endedAt(), ride.osm.SegmentID).Scan(&effortID)
	if errors.Is(err, pgx.ErrNoRows) {
		eligibility, loadErr := liftCandidateEligibility(ctx, tx, userID, activityID, []lifts.OSMLiftCandidate{ride.osm})
		if loadErr != nil {
			return liftResult{}, loadErr
		}
		effortID, err = insertSegmentEffortTx(ctx, tx, userID, activityID, eligibility, ride.osm,
			ride.startedAt, ride.durationS, ride.distanceM, ride.ascentM, ride.isReverse,
			true /*isLiftSegmentMatch*/, ride.mapOnly, ride.merged)
	}
	if err != nil {
		return liftResult{}, fmt.Errorf("store the ride of a lift: %w", err)
	}
	// The other lifts of the same ride belong to it, too: the rejected ones
	// (insertAuditCandidateTx) and those of a restored archive, where one of them
	// stands for the ride as if only the heuristic had found it. That one would
	// count a second time.
	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates SET segment_effort_id = $3, source = 'osm', meters_due_at = '-infinity'
		WHERE activity_id = $2 AND segment_effort_id IS NULL AND (id = $1
			OR started_at >= $4::timestamptz - interval '5 seconds' AND ended_at <= $5::timestamptz + interval '5 seconds')`,
		liftID, activityID, effortID, ride.startedAt, ride.endedAt()); err != nil {
		return liftResult{}, fmt.Errorf("link the restored lift: %w", err)
	}
	// The ends of the lift are known now, and with them the part that counts.
	if err := database.RecomputeLiftMetersTx(ctx, tx, userID, activityID); err != nil {
		return liftResult{}, fmt.Errorf("store the ride of a lift: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return liftResult{}, fmt.Errorf("store the ride of a lift: commit: %w", err)
	}
	return liftResult{segmentIDs: []string{ride.osm.SegmentID}}, nil
}

// findRide returns the ride in plan that took place from from to to. The times
// can differ, for example because another stage finds it now.
func findRide(ctx context.Context, db *database.DB, userID, activityID string, plan streamLiftPlan, from, to time.Time) (foundRide, bool, error) {
	var best foundRide
	bestShare := 0.5
	byRide := make(map[int]lifts.SnapResult, len(plan.stage2))
	for _, res := range plan.stage2 {
		byRide[res.RideIdx] = res
	}
	for _, res := range plan.stage2 {
		ride := plan.rides[res.RideIdx].Ride
		share := sharedTime(ride.StartedAt, ride.EndedAt, from, to)
		if res.Action != lifts.SnapActionSnap || share <= bestShare {
			continue
		}
		if res.SuppressedByMerge {
			res = byRide[res.MergedRideIndices[0]]
		}
		osm := plan.osmCandidates[res.OSMCandidateIdx]
		startedAt, durationS, ascentM, distanceM := canonicalRideMetrics(plan.rides, res, osm)
		best, bestShare = foundRide{
			osm: osm, startedAt: startedAt, durationS: durationS, distanceM: distanceM, ascentM: ascentM,
			isReverse: res.IsReverse, merged: res.IsCableHoldMerge,
		}, share
	}
	shown, _, err := database.ActivityEditWindow(ctx, db.Pool, activityID, userID)
	if err != nil {
		return foundRide{}, false, fmt.Errorf("find the ride of a lift: %w", err)
	}
	for _, entry := range plan.stage3 {
		osm := plan.osmCandidates[entry.OSMCandidateIdx]
		row, ok, err := readStage3WindowRow(ctx, db, userID, activityID, osm, shown)
		if err != nil {
			return foundRide{}, false, fmt.Errorf("find the ride of a lift: %w", err)
		}
		share := sharedTime(row.startedAt, row.endedAt, from, to)
		if !ok || share <= bestShare {
			continue
		}
		best, bestShare = foundRide{
			osm: osm, startedAt: row.startedAt, durationS: row.durationS, distanceM: osm.LengthM, ascentM: row.ascentM,
			isReverse: row.isReverse, mapOnly: true,
		}, share
	}
	return best, bestShare > 0.5, nil
}

// sharedTime returns how much of the time that two ranges cover together
// belongs to both, from 0 to 1.
func sharedTime(from1, to1, from2, to2 time.Time) float64 {
	first, last, start, end := from1, to1, from2, to2
	if from2.Before(from1) {
		first, start = from2, from1
	}
	if to2.After(to1) {
		last, end = to2, to1
	}
	if !end.After(start) {
		return 0
	}
	return end.Sub(start).Seconds() / last.Sub(first).Seconds()
}
