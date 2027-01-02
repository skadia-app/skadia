package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetTimeInZones returns the pre-computed zone distribution for an activity.
// When both lapID and segmentLapID are nil, only session-level zones are returned
// (rows where lap_id IS NULL AND segment_lap_id IS NULL).
// When lapID is set, zones for that lap are returned.
// When segmentLapID is set, zones for that segment lap are returned.
func (db *DB) GetTimeInZones(ctx context.Context, activityID string, lapID *string, segmentLapID *string) ([]model.TimeInZone, error) {
	return getTimeInZones(ctx, db.Pool, activityID, lapID, segmentLapID)
}

func getTimeInZones(ctx context.Context, q dbQueryer, activityID string, lapID *string, segmentLapID *string) ([]model.TimeInZone, error) {
	var (
		rows pgx.Rows
		err  error
	)
	switch {
	case lapID != nil:
		rows, err = q.Query(ctx,
			`SELECT zone_type, zone_index, zone_high, seconds, lap_id, segment_lap_id
			 FROM public.activity_time_in_zone
			 WHERE activity_id = $1 AND lap_id = $2
			 ORDER BY zone_type, zone_index`,
			activityID, *lapID,
		)
	case segmentLapID != nil:
		rows, err = q.Query(ctx,
			`SELECT zone_type, zone_index, zone_high, seconds, lap_id, segment_lap_id
			 FROM public.activity_time_in_zone
			 WHERE activity_id = $1 AND segment_lap_id = $2
			 ORDER BY zone_type, zone_index`,
			activityID, *segmentLapID,
		)
	default:
		rows, err = q.Query(ctx,
			`SELECT zone_type, zone_index, zone_high, seconds, lap_id, segment_lap_id
			 FROM public.activity_time_in_zone
			 WHERE activity_id = $1 AND lap_id IS NULL AND segment_lap_id IS NULL
			 ORDER BY zone_type, zone_index`,
			activityID,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("get time in zones: %w", err)
	}
	defer rows.Close()
	var zones []model.TimeInZone
	for rows.Next() {
		var z model.TimeInZone
		if err := rows.Scan(&z.ZoneType, &z.ZoneIndex, &z.ZoneHigh, &z.Seconds, &z.LapID, &z.SegmentLapID); err != nil {
			return nil, fmt.Errorf("scan time in zone: %w", err)
		}
		zones = append(zones, z)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get time in zones: %w", err)
	}
	return zones, nil
}

func queueTimeInZones(batch *pgx.Batch, activityID string, lapID, segmentLapID *string, zones []model.TimeInZoneData) {
	for _, z := range zones {
		var zoneHigh *float64
		if z.ZoneHigh > 0 {
			zoneHigh = &z.ZoneHigh
		}
		batch.Queue(
			`INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, zone_high, seconds, lap_id, segment_lap_id)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)
			 ON CONFLICT DO NOTHING`,
			activityID, z.ZoneType, z.ZoneIndex, zoneHigh, z.Seconds, lapID, segmentLapID,
		)
	}
}

// ForEachPowerStream calls fn with the time-ordered samples of every
// activity with power in a date range that counts in records, one activity at a
// time and limited to the window its trims and splits leave. The legs of a
// multisport activity take part instead of the whole. Samples without power are
// included, so gaps keep their place in time. sportType is optional; pass an
// empty string to include all sport types.
func (db *DB) ForEachPowerStream(ctx context.Context, userID string, from, to time.Time, sportType string, fn func(stream []model.StreamPointLight)) error {
	sources, err := db.powerStreamSources(ctx, userID, from, to, sportType)
	if err != nil {
		return err
	}
	for _, src := range sources {
		stream, err := getWindowStreamPointsLightweight(ctx, db.bestEffortExecutor(ctx), src)
		if err != nil {
			return fmt.Errorf("get power stream: %w", err)
		}
		fn(stream)
	}
	return nil
}

// powerStreamSources lists the activities of a date range that count in records
// and hold a power sample above 0 W, legs instead of their multisport activity.
// Only FIT recordings have developer fields. The bound on the sample time only
// spares the query the older chunks: an activity's window never starts before
// from. If no sample lies in the window, the loader falls back to all samples;
// such an activity is listed only when one of them is not older than from.
// The statement is planned for its values (see queryEffectiveWindow).
func (db *DB) powerStreamSources(ctx context.Context, userID string, from, to time.Time, sportType string) ([]model.EffectiveStreamSources, error) {
	rows, err := db.Pool.Query(ctx, effectiveStreamSourcesSelectSQL+effectiveStreamSourcesJoinSQL+`
		WHERE a.user_id = $1
		  AND a.started_at >= $2 AND a.started_at <= $3
		  AND ($4 = '' OR a.sport_type = $4)
		  AND `+CountedUnitSQL(CountingRecords)+`
		  AND (EXISTS (
			SELECT 1 FROM activity_streams p
			WHERE p.activity_id = a.id AND p.time >= $2 AND p.power_w > 0
		  ) OR COALESCE(a.original_file_format, 'fit') = 'fit' AND EXISTS (
			SELECT 1 FROM activity_streams p
			WHERE p.activity_id = a.id AND p.time >= $2 AND `+DeveloperPowerSQL+` > 0
		  ))`,
		pgx.QueryExecModeCacheDescribe, userID, from, to, sportType)
	if err != nil {
		return nil, fmt.Errorf("list activities with power: %w", err)
	}
	defer rows.Close()
	var out []model.EffectiveStreamSources
	for rows.Next() {
		var r effectiveStreamSourceRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, fmt.Errorf("scan activity with power: %w", err)
		}
		out = append(out, r.sources())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activities with power: %w", err)
	}
	return out, nil
}

// GetActivityStreams loads all stream points for an activity as StreamPoint slices.
// This is an alias for GetStreamPoints.
func (db *DB) GetActivityStreams(ctx context.Context, activityID string) ([]model.StreamPoint, error) {
	return db.GetStreamPoints(ctx, activityID)
}

// SportTypeStatRow holds a sport_type and its activity count for a user.
type SportTypeStatRow struct {
	SportType string  `json:"sport_type"`
	SubType   *string `json:"sub_type,omitempty"`
	Count     int     `json:"count"`
}

// SportStatsBound keeps a calendar date distinct from an exact timestamp,
// including a timestamp at midnight.
type SportStatsBound struct {
	time.Time
	DateOnly bool
}

// GetSportTypeStats returns the number of activities per sport tuple for a user,
// ordered by count descending. A multisport activity counts once for each sport
// of its legs and once as multisport, but not for the changes between them. A
// change that no longer belongs to one counts like any other activity. The
// filters offer the sports it returns, also the filter of the activity list, so
// activities left out of the statistics are included. When from/to are non-nil,
// restricts to activities whose start falls in [from, to] (inclusive lower,
// inclusive upper); a leg follows its multisport activity.
func (db *DB) GetSportTypeStats(ctx context.Context, userID string, from, to *SportStatsBound) ([]SportTypeStatRow, error) {
	var result []SportTypeStatRow
	err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		period, args, err := sportStatsPeriod(ctx, tx, accountID, from, to)
		if err != nil {
			return err
		}
		q := `SELECT a.sport_type, a.sub_type, COUNT(DISTINCT counted.outing_id)::int AS count
		FROM skadia_counted_activities counted
		JOIN activities a ON a.id = counted.activity_id
		JOIN activities whole ON whole.id = counted.outing_id
		WHERE counted.user_id = $1
		  AND (counted.is_whole OR a` + hasSportSQL + `)` + period + `
		GROUP BY a.sport_type, a.sub_type
		ORDER BY count DESC`
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		result, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SportTypeStatRow])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get sport type stats: %w", err)
	}
	return result, nil
}

// sportStatsPeriod compares timestamps directly and dates in the zone of the whole.
func sportStatsPeriod(ctx context.Context, tx pgx.Tx, accountID string, from, to *SportStatsBound) (string, []any, error) {
	var args OutingFilter
	period := ""
	var first, last *time.Time
	if from != nil {
		if from.DateOnly {
			first = &from.Time
		} else {
			period += " AND whole.started_at >= " + args.Arg(from.Time)
		}
	}
	if to != nil {
		if to.DateOnly {
			last = &to.Time
		} else {
			period += " AND whole.started_at <= " + args.Arg(to.Time)
		}
	}
	if first != nil || last != nil {
		cal, err := ReadOutingCalendar(ctx, tx, accountID)
		if err != nil {
			return "", nil, err
		}
		day := localDateSQL("whole.started_at", cal.zoneSQL(args.Arg)("whole.timezone"))
		// Evaluate the local date once even with two bounds.
		period += " AND " + day + " <@ daterange(" + args.Arg(first) + "::date, " + args.Arg(last) + "::date, '[]')"
	}
	return period, args.QueryArgs(accountID), nil
}
