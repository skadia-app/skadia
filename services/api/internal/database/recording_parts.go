package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// RecordingPart is an activity that was split off a recording. It shares the
// file of the recording but does not own it, so it has no file hash.
type RecordingPart struct {
	ID               string
	StravaActivityID *int64
	SplitAt          time.Time
	Pending          bool // its import was interrupted
}

// recordingPartSQL are the split records of the parts of a recording with the
// content hash $2 of the account $1.
const recordingPartSQL = `
	FROM activity_edits e JOIN activities a ON a.id = e.activity_id AND a.user_id = e.user_id
	WHERE e.user_id = $1 AND e.edit_type = '` + editor.AuditEditSplit + `' AND e.edit_data->>'part' = '2'
	  AND e.edit_data->>'source_hash' = $2 AND a.file_hash IS NULL`

// ListRecordingParts returns the activities that were split off the recording
// with this content hash, by the time of the split. The activity that holds the
// hash is not one of them.
func (db *DB) ListRecordingParts(ctx context.Context, userID, hash string) ([]RecordingPart, error) {
	if hash == "" {
		return nil, nil
	}
	// A part that was split again has a second record, but only as part 1.
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text, a.strava_activity_id, (e.edit_data->>'split_at')::timestamptz AS split_at,
		       COALESCE(a.import_pending_hash = $2, false)`+recordingPartSQL+`
		ORDER BY split_at, a.id`, userID, hash)
	if err != nil {
		return nil, fmt.Errorf("list parts of the recording: %w", err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[RecordingPart])
	if err != nil {
		return nil, fmt.Errorf("read parts of the recording: %w", err)
	}
	return parts, nil
}

// IsRecordingPart reports whether the activity is one of ListRecordingParts.
func (db *DB) IsRecordingPart(ctx context.Context, userID, activityID, hash string) (part bool, err error) {
	if hash == "" {
		return false, nil
	}
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1`+recordingPartSQL+` AND a.id = $3)`, userID, hash, activityID).Scan(&part); err != nil {
		return false, fmt.Errorf("check part of the recording: %w", err)
	}
	return part, nil
}

// StravaActivity is a stored activity that is known by its Strava ID.
type StravaActivity struct {
	ID         string
	Start, End time.Time
}

// StravaActivitiesDuring returns the activities, by Strava ID, that have one of
// the IDs and overlap the time from start to end.
func (db *DB) StravaActivitiesDuring(ctx context.Context, userID string, ids []int64, start, end time.Time) (map[int64]StravaActivity, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT strava_activity_id, id::text, started_at, COALESCE(ended_at, started_at) FROM activities
		WHERE user_id = $1 AND strava_activity_id = ANY($2) AND started_at <= $4 AND COALESCE(ended_at, started_at) >= $3`,
		userID, ids, start, end)
	if err != nil {
		return nil, fmt.Errorf("find activities of the recording: %w", err)
	}
	found := map[int64]StravaActivity{}
	var stravaID int64
	var a StravaActivity
	if _, err := pgx.ForEachRow(rows, []any{&stravaID, &a.ID, &a.Start, &a.End}, func() error {
		found[stravaID] = a
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read activities of the recording: %w", err)
	}
	return found, nil
}
