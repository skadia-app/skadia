package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The ascent and descent of a lift ride come from one place,
// RecomputeLiftMetersTx. It serves the detection, which stores new rides, and
// the background job, which works off the rides whose meters are due.
//
// activity_lift_candidates.meters_due_at is NULL once the meters of a ride are
// calculated this way, and otherwise the time of the next attempt. Every row
// starts as due. That covers the rides from before the column, rides restored
// from an export and rides that a process of an older version stores during an
// update. Such a process does not know the column, so it cannot take the work
// away.

// liftMetersRetryDelay is the time until the meters of a claimed activity are
// due again if the run did not finish them, also because its process died.
const liftMetersRetryDelay = time.Hour

// dueLiftMetersSQL is the condition that the job has to calculate meters of
// lift rides of the activity a. A running import detects the lifts itself.
const dueLiftMetersSQL = `a.import_pending_hash IS NULL AND EXISTS (
	SELECT 1 FROM activity_lift_candidates c WHERE c.activity_id = a.id AND c.meters_due_at <= now())`

// dueLiftMetersUsersSQL selects the accounts with such activities. The rides of
// a deleted account wait until it is restored.
const dueLiftMetersUsersSQL = `SELECT a.user_id FROM activity_lift_candidates c
	JOIN activities a ON a.id = c.activity_id JOIN users u ON u.id = a.user_id
	WHERE c.meters_due_at <= now() AND a.import_pending_hash IS NULL AND u.deleted_at IS NULL`

// ClaimLiftMeters returns an activity of the user with due meters, the latest
// first, and "" if there is none. Until liftMetersRetryDelay has passed no
// other run takes it.
func (db *DB) ClaimLiftMeters(ctx context.Context, userID string) (string, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH due AS (
			SELECT a.id FROM activities a
			WHERE a.user_id = $1 AND `+dueLiftMetersSQL+`
			ORDER BY a.started_at DESC, a.id LIMIT 1
			FOR NO KEY UPDATE SKIP LOCKED
		), claimed AS (
			UPDATE activity_lift_candidates c SET meters_due_at = now() + $2::interval
			FROM due WHERE c.activity_id = due.id AND c.meters_due_at IS NOT NULL
		)
		SELECT id::text FROM due`, userID, liftMetersRetryDelay)
	if err != nil {
		return "", fmt.Errorf("claim lift meters: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("claim lift meters: %w", err)
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// RecomputeLiftMeters calculates the ascent and descent of the stored lift
// rides of an activity and then its lift totals. It neither looks for lifts nor
// changes which rides there are, when they took place or what the user decided
// about them, so it works without map data and with the detection switched off.
// A change of the totals queues the recompute of what follows from them.
func (db *DB) RecomputeLiftMeters(ctx context.Context, userID, activityID string) error {
	lock, err := db.TryLiftLock(ctx, activityID, 0)
	if err != nil {
		return fmt.Errorf("recompute lift meters: %w", err)
	}
	if lock == nil {
		// A detection is replacing the rides. Any it leaves are due again later.
		return nil
	}
	defer lock.Unlock()

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("recompute lift meters: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a no-op after the commit

	// The order of every change of lifts: the activity, the efforts, the rides.
	if err := LockSegmentEffortReplacementTx(ctx, tx, activityID, userID); err != nil {
		return fmt.Errorf("recompute lift meters: %w", err)
	}
	if err := LockActivityEffortsTx(ctx, tx, activityID); err != nil {
		return fmt.Errorf("recompute lift meters: %w", err)
	}
	if err := RecomputeLiftMetersTx(ctx, tx, userID, activityID); err != nil {
		return err
	}
	var counted bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT lift_count > 0 FROM activities WHERE id = $1 AND user_id = $2), false)`,
		activityID, userID).Scan(&counted); err != nil {
		return fmt.Errorf("recompute lift meters: %w", err)
	}
	// Without a lift that counts the totals are zero with any meters.
	var gearIDs []string
	if counted {
		if gearIDs, _, err = db.recomputeLiftStatsTx(ctx, tx, userID, activityID, WithBulk()); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recompute lift meters: commit: %w", err)
	}
	if counted {
		db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	}
	return nil
}

// LockActivityEffortsTx locks the current efforts of an activity. The caller
// holds the activity (LockSegmentEffortReplacementTx).
func LockActivityEffortsTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	return lockCurrentEffortsTx(ctx, tx, "se.activity_id = $1", activityID)
}

// liftRideWindow is a stored ride. line holds the ends of its lift, nil without
// a segment effort.
type liftRideWindow struct {
	id         string
	start, end time.Time
	line       *[2]lifts.LatLng
}

// RecomputeLiftMetersTx calculates the ascent and descent of the stored lift
// rides of an activity that are due from its recording and gives the segment
// effort of a ride the ascent of its parts (liftRideMetersSQL). The meters are the share of the ride
// in the ascent and descent of the whole activity, calculated like those
// (valuecheck.RangeTotals), so noise of the altitude does not add up. Only the
// ride itself counts, not the ways around it (lifts.RideBounds).
//
// Without an altitude the rides keep their meters. The caller holds the lift
// lock and, in tx, the activity and its efforts.
func RecomputeLiftMetersTx(ctx context.Context, tx pgx.Tx, userID, activityID string) error {
	rides, err := loadLiftRideWindows(ctx, tx, userID, activityID)
	if err != nil || len(rides) == 0 {
		return err
	}
	in, err := loadLiftMetersInput(ctx, tx, activityID)
	if err != nil {
		return err
	}
	ids := make([]string, len(rides))
	ranges := make([]valuecheck.TimeRange, len(rides))
	for i, ride := range rides {
		ids[i] = ride.id
		ranges[i].Start, ranges[i].End = lifts.RideBounds(in.Points, ride.start, ride.end, ride.line)
	}
	ascents, descents := make([]*float64, len(rides)), make([]*float64, len(rides))
	for i, total := range valuecheck.RangeTotals(in, valuecheck.RangeOptions{Elevation: true}, ranges) {
		ascents[i], descents[i] = total.GainM, total.LossM
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates c
		SET ascent_m = COALESCE(r.ascent_m, c.ascent_m),
		    descent_m = COALESCE(r.descent_m, c.descent_m),
		    meters_due_at = NULL
		FROM unnest($1::uuid[], $2::float8[], $3::float8[]) AS r(id, ascent_m, descent_m)
		WHERE c.id = r.id`, ids, ascents, descents); err != nil {
		return fmt.Errorf("store lift meters: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_efforts e SET elevation_gain_m = r.ascent_m
		FROM (`+liftRideMetersSQL("$1")+`) r
		WHERE e.activity_id = $1 AND e.id = r.id AND e.superseded_at IS NULL
		  AND e.elevation_gain_m IS DISTINCT FROM r.ascent_m`, activityID); err != nil {
		return fmt.Errorf("store the ascent of lift efforts: %w", err)
	}
	return nil
}

func loadLiftRideWindows(ctx context.Context, tx pgx.Tx, userID, activityID string) ([]liftRideWindow, error) {
	rows, err := tx.Query(ctx, `
		SELECT c.id::text, c.started_at, c.ended_at,
		       ST_Y(ST_StartPoint(v.track)), ST_X(ST_StartPoint(v.track)),
		       ST_Y(ST_EndPoint(v.track)), ST_X(ST_EndPoint(v.track))
		FROM activity_lift_candidates c
		JOIN activities a ON a.id = c.activity_id AND a.user_id = $2
		LEFT JOIN segment_efforts e ON e.id = c.segment_effort_id AND e.activity_id = c.activity_id
		LEFT JOIN segment_versions v ON v.id = e.segment_version_id
		WHERE c.activity_id = $1 AND c.meters_due_at IS NOT NULL
		ORDER BY c.id
		FOR NO KEY UPDATE OF c`, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("load lift rides: %w", err)
	}
	rides, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (liftRideWindow, error) {
		var r liftRideWindow
		var lat1, lng1, lat2, lng2 *float64
		if err := row.Scan(&r.id, &r.start, &r.end, &lat1, &lng1, &lat2, &lng2); err != nil {
			return r, err
		}
		if lat1 != nil && lng1 != nil && lat2 != nil && lng2 != nil {
			r.line = &[2]lifts.LatLng{{Lat: *lat1, Lng: *lng1}, {Lat: *lat2, Lng: *lng2}}
		}
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("load lift rides: %w", err)
	}
	return rides, nil
}

// loadLiftMetersInput loads the part of the recording the activity shows, with
// its timer pauses.
func loadLiftMetersInput(ctx context.Context, q Querier, activityID string) (valuecheck.Input, error) {
	src, err := loadEffectiveStreamSource(ctx, q, activityID)
	if err != nil {
		return valuecheck.Input{}, fmt.Errorf("lift meters: %w", err)
	}
	pts := make([]model.StreamPoint, 0, src.PointCountHint)
	unwindowed, err := queryEffectiveRows(ctx, q, effectiveDeriveLoad, src, func() { pts = pts[:0] }, func(rows pgx.Rows) error {
		var p model.StreamPoint
		if err := rows.Scan(derivationInputScanDest(&p)...); err != nil {
			return fmt.Errorf("scan recording: %w", err)
		}
		pts = append(pts, p)
		return nil
	})
	if err != nil {
		return valuecheck.Input{}, fmt.Errorf("lift meters: %w", err)
	}
	in, err := loadEffectiveInput(ctx, q, src, pts)
	if err != nil {
		return valuecheck.Input{}, fmt.Errorf("lift meters: %w", err)
	}
	if unwindowed {
		// The stored window holds none of the rows.
		in.Start, in.End = time.Time{}, time.Time{}
	}
	return in, nil
}
