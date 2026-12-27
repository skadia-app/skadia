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

// DeleteRecordedTimeInZones removes the time in zones a recording brought before
// the rows of its next processing are saved. An activity that shows only a part
// of the recording keeps that of the activity: the recording has it only as a
// whole (model.PartOfRecording).
func (db *DB) DeleteRecordedTimeInZones(ctx context.Context, activityID string, partial bool) error {
	batch := &pgx.Batch{}
	queueDeleteRecordedTimeInZones(batch, activityID, partial)
	return db.Pool.SendBatch(ctx, batch).Close()
}

func queueDeleteRecordedTimeInZones(batch *pgx.Batch, activityID string, partial bool) {
	batch.Queue(`
		DELETE FROM activity_time_in_zone
		WHERE activity_id = $1 AND (NOT $2 OR lap_id IS NOT NULL OR segment_lap_id IS NOT NULL)`, activityID, partial)
}

// SaveTimeInZones replaces time-in-zone data for a given scope (activity + optional lap/segment_lap).
// It DELETEs existing rows for the scope, then batch-INSERTs the new zones.
// If zones is empty, only the DELETE is performed (clearing old data).
func (db *DB) SaveTimeInZones(ctx context.Context, activityID string, lapID *string, segmentLapID *string, zones []model.TimeInZoneData) error {
	batch := &pgx.Batch{}

	// DELETE existing zones for this scope.
	// IS NOT DISTINCT FROM handles NULL correctly: NULL IS NOT DISTINCT FROM NULL → true.
	batch.Queue(
		`DELETE FROM activity_time_in_zone
		 WHERE activity_id = $1
		 AND (lap_id IS NOT DISTINCT FROM $2)
		 AND (segment_lap_id IS NOT DISTINCT FROM $3)`,
		activityID, lapID, segmentLapID,
	)

	queueTimeInZones(batch, activityID, lapID, segmentLapID, zones)
	return db.Pool.SendBatch(ctx, batch).Close()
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
		stream, err := db.getWindowStreamPointsLightweight(ctx, src)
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

// GetSportTypeStats returns the number of activities per sport tuple for a user,
// ordered by count descending. A multisport activity counts once for each sport
// of its legs and once as multisport, but not for the changes between them. A
// change that no longer belongs to one counts like any other activity. The
// filters offer the sports it returns, also the filter of the activity list, so
// activities left out of the statistics are included. When from/to are non-nil,
// restricts to activities whose start falls in [from, to] (inclusive lower,
// inclusive upper); a leg follows its multisport activity.
func (db *DB) GetSportTypeStats(ctx context.Context, userID string, from, to *time.Time) ([]SportTypeStatRow, error) {
	args := []any{userID}
	period := ""
	if from != nil {
		args = append(args, *from)
		period += fmt.Sprintf(" AND whole.started_at >= $%d", len(args))
	}
	if to != nil {
		args = append(args, *to)
		period += fmt.Sprintf(" AND whole.started_at <= $%d", len(args))
	}
	q := `SELECT a.sport_type, a.sub_type, COUNT(DISTINCT counted.outing_id)::int AS count
		FROM skadia_counted_activities counted
		JOIN activities a ON a.id = counted.activity_id
		JOIN activities whole ON whole.id = counted.outing_id
		WHERE counted.user_id = $1
		  AND (counted.is_whole OR a` + hasSportSQL + `)` + period + `
		GROUP BY a.sport_type, a.sub_type
		ORDER BY count DESC`
	rows, err := db.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("get sport type stats: %w", err)
	}
	defer rows.Close()
	var result []SportTypeStatRow
	for rows.Next() {
		var row SportTypeStatRow
		if err := rows.Scan(&row.SportType, &row.SubType, &row.Count); err != nil {
			return nil, fmt.Errorf("scan sport type stat: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get sport type stats: %w", err)
	}
	return result, nil
}
