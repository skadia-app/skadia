package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recordings whose activities were deleted, so that an automatic import can
// leave them out. A recording is remembered by each of its marks on its own:
// its file, its Garmin activity ID, and when it began and ended. The times
// recognize a file that a service has repacked, which has another hash.

// recordingMarks are the marks of the recordings that a deletion removes.
type recordingMarks struct {
	hashes       []string
	garminIDs    []int64
	starts, ends []time.Time
}

// recordingMarksTx reads the marks of activities that the caller has locked.
//
// Times are read only of an activity with a file hash. The result of a fusion,
// a later part of a split recording and an activity entered by hand in Skadia
// have none, so their times say nothing about a recording.
func recordingMarksTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) (recordingMarks, error) {
	var (
		marks         recordingMarks
		trimmed       []string
		id, hash      string
		garminID      int64
		start         time.Time
		end           *time.Time
		shownPartOnly bool
	)
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, COALESCE(a.file_hash, ''), COALESCE(a.garmin_activity_id, 0),
		       a.started_at, `+knownEndSQL("a")+`, `+WindowEditedSQL(`a.id`)+`
		FROM activities a WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return marks, fmt.Errorf("read deleted recordings: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&id, &hash, &garminID, &start, &end, &shownPartOnly}, func() error {
		if garminID != 0 {
			marks.garminIDs = append(marks.garminIDs, garminID)
		}
		if hash == "" {
			return nil
		}
		marks.hashes = append(marks.hashes, hash)
		if shownPartOnly {
			trimmed = append(trimmed, id)
		} else if end != nil {
			marks.starts, marks.ends = append(marks.starts, start), append(marks.ends, *end)
		}
		return nil
	}); err != nil {
		return marks, fmt.Errorf("read deleted recordings: %w", err)
	}
	for _, id := range trimmed {
		from, to, found, err := storedRecordingTimes(ctx, tx, id)
		if err != nil {
			return marks, err
		}
		if found {
			marks.starts, marks.ends = append(marks.starts, from), append(marks.ends, to)
		}
	}
	return marks, nil
}

// rememberDeletedRecordingsTx stores the marks. It is the last step of a
// deletion: one that waits for a mark of another deletion must not need further
// locks on activities, which that other one may hold.
func rememberDeletedRecordingsTx(ctx context.Context, tx pgx.Tx, userID string, marks recordingMarks) error {
	// One order for all writers, so that two deletions with the same marks do
	// not wait for each other.
	if _, err := tx.Exec(ctx, `
		INSERT INTO deleted_recordings (user_id, file_hash, garmin_activity_id, started_at, ended_at)
		SELECT $1::uuid, hash, NULL::bigint, NULL::timestamptz, NULL::timestamptz FROM unnest($2::text[]) hash
		UNION SELECT $1::uuid, NULL, garmin_id, NULL, NULL FROM unnest($3::bigint[]) garmin_id
		UNION SELECT $1::uuid, NULL, NULL, t.started_at, t.ended_at
			FROM unnest($4::timestamptz[], $5::timestamptz[]) t(started_at, ended_at)
		ORDER BY 2, 3, 4, 5
		ON CONFLICT (user_id, file_hash, garmin_activity_id, started_at, ended_at)
		DO UPDATE SET deleted_at = GREATEST(deleted_recordings.deleted_at, EXCLUDED.deleted_at)`,
		userID, marks.hashes, marks.garminIDs, marks.starts, marks.ends); err != nil {
		return fmt.Errorf("remember deleted recordings: %w", err)
	}
	return nil
}

// ImportedRecording is what an import knows of a recording that no activity
// stands for.
type ImportedRecording struct {
	FileHash         string
	GarminActivityID int64
	// LegHashes identify the legs of a multisport recording.
	LegHashes []string
	// ParentID is the multisport activity of a leg. Only deletions since its
	// creation count: an earlier one was undone by importing it again.
	ParentID string
}

// IsDeletedRecording reports whether the account deleted the activity of a
// recording, or one of its legs. One of which a split-off part is left counts as
// deleted too, even if that happened before deletions were remembered.
func (db *DB) IsDeletedRecording(ctx context.Context, userID string, r ImportedRecording) (deleted bool, err error) {
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM deleted_recordings
			WHERE user_id = $1 AND (file_hash = $2 OR file_hash = ANY($4) OR garmin_activity_id = $3)
			  AND deleted_at > COALESCE((SELECT created_at FROM activities WHERE user_id = $1 AND id = NULLIF($5, '')::uuid), '-infinity')
		) OR EXISTS (SELECT 1`+recordingPartSQL+`)`,
		userID, r.FileHash, r.GarminActivityID, r.LegHashes, r.ParentID).Scan(&deleted); err != nil {
		return false, fmt.Errorf("check deleted recordings: %w", err)
	}
	return deleted, nil
}
