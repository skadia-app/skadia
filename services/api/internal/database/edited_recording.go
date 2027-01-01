package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// EditedRecordingTimes returns when the recording of a trimmed or split
// activity began and ended, from its first and last stored point. The activity
// itself shows only a part of it. edited is false for an activity without such
// an edit or without points.
func (db *DB) EditedRecordingTimes(ctx context.Context, activityID string) (from, to time.Time, edited bool, err error) {
	if edited, err = IsWindowEdited(ctx, db.Pool, activityID); err != nil || !edited {
		return from, to, false, err
	}
	return storedRecordingTimes(ctx, db.Pool, activityID)
}

// storedRecordingTimes returns the times of the first and the last stored point
// of an activity. A trim or split keeps all points of the recording. found is
// false without points.
func storedRecordingTimes(ctx context.Context, q Querier, activityID string) (from, to time.Time, found bool, err error) {
	var first, last *time.Time
	if err := loadActivityStreamRows(ctx, q, activityID,
		`SELECT min(time), max(time) FROM activity_streams WHERE activity_id = $1`, "",
		nil, nil, func() { first, last = nil, nil },
		func(rows pgx.Rows) error { return rows.Scan(&first, &last) }); err != nil {
		return from, to, false, fmt.Errorf("load times of the recording: %w", err)
	}
	if first == nil || last == nil {
		return from, to, false, nil
	}
	return *first, *last, true, nil
}

// trimmedRecordingsBeginningIn returns the trimmed or split activities whose
// recording began in the time window, with the time of its first point. They
// themselves can start later. Without a valid stored time range (see
// stream_time_range.go) the points tell; they are looked up for all such
// activities at once and within the window, so only its chunks are planned.
func (db *DB) trimmedRecordingsBeginningIn(ctx context.Context, userID string, from, to time.Time) (ids []string, starts []time.Time, err error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, start FROM (
			SELECT a.id, CASE WHEN a.stream_time_rev = a.streams_rev THEN a.stream_time_min END AS start
			FROM activities a
			WHERE a.user_id = $1 AND a.started_at >= $2 AND `+WindowEditedSQL(`a.id`)+`
				AND a.id IN (SELECT activity_id FROM activity_edits WHERE user_id = $1)
		) edited
		WHERE start IS NULL OR start BETWEEN $2 AND $3`, userID, from, to)
	if err != nil {
		return nil, nil, fmt.Errorf("find trimmed activities: %w", err)
	}
	var unknown []string
	var id string
	var start *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &start}, func() error {
		if start == nil {
			unknown = append(unknown, id)
		} else {
			ids, starts = append(ids, id), append(starts, *start)
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("find trimmed activities: %w", err)
	}
	if len(unknown) == 0 {
		return ids, starts, nil
	}
	rows, err = db.Pool.Query(ctx, `
		SELECT DISTINCT activity_id::text FROM activity_streams
		WHERE activity_id = ANY($1::uuid[]) AND time BETWEEN $2 AND $3`,
		pgx.QueryExecModeCacheDescribe, unknown, from, to)
	if err != nil {
		return nil, nil, fmt.Errorf("find points of trimmed activities: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, fmt.Errorf("find points of trimmed activities: %w", err)
	}
	for _, id := range recorded {
		first, _, edited, err := db.EditedRecordingTimes(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		// A recording that began earlier only has points in the window.
		if edited && !first.Before(from) {
			ids, starts = append(ids, id), append(starts, first)
		}
	}
	return ids, starts, nil
}
