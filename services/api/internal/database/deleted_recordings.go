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

// StoredRecording is what an activity tells about the recording it stands for.
type StoredRecording struct {
	ActivityID string
	FileHash   string // empty without a file of its own
	GarminID   int64  // 0 if unknown
	// Unfinished means that the first import of the file was interrupted.
	Unfinished bool
	// Start and End are zero if unknown. Of a trimmed or split activity they are
	// those of the whole recording, of a multisport activity those of the legs
	// that are left.
	Start, End time.Time
}

// storedRecordings reads the recordings of the activities a that meet the
// condition. Remembered deletions are compared with what this returns, so both
// come from here.
//
// Times are read only of an activity with a file hash. The result of a fusion,
// a later part of a split recording and an activity entered by hand in Skadia
// have none, so their times say nothing about a recording.
func storedRecordings(ctx context.Context, q Querier, condition string, args ...any) ([]StoredRecording, error) {
	var (
		r             StoredRecording
		list          []StoredRecording
		start         time.Time
		end, from, to *time.Time
		shownPartOnly bool
		unknown       []int
	)
	rows, err := q.Query(ctx, `
		SELECT a.id::text, COALESCE(a.file_hash, ''), COALESCE(a.garmin_activity_id, 0), COALESCE(a.import_pending_hash = a.file_hash, false),
		       a.started_at, `+knownEndSQL("a")+`, `+WindowEditedSQL(`a.id`)+`,
		       CASE WHEN a.stream_time_rev = a.streams_rev THEN a.stream_time_min END,
		       CASE WHEN a.stream_time_rev = a.streams_rev THEN a.stream_time_max END
		FROM activities a WHERE `+condition, args...)
	if err != nil {
		return nil, fmt.Errorf("read recordings: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&r.ActivityID, &r.FileHash, &r.GarminID, &r.Unfinished, &start, &end, &shownPartOnly, &from, &to}, func() error {
		r.Start, r.End = time.Time{}, time.Time{}
		switch {
		case r.FileHash == "":
		case !shownPartOnly:
			if end != nil {
				r.Start, r.End = start, *end
			}
		case from != nil && to != nil:
			r.Start, r.End = *from, *to
		default:
			unknown = append(unknown, len(list))
		}
		list = append(list, r)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read recordings: %w", err)
	}
	for _, i := range unknown {
		from, to, found, err := storedRecordingTimes(ctx, q, list[i].ActivityID)
		if err != nil {
			return nil, err
		}
		if found {
			list[i].Start, list[i].End = from, to
		}
	}
	return list, nil
}

// recordingMarksTx reads the marks of activities that the caller has locked.
func recordingMarksTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) (recordingMarks, error) {
	var marks recordingMarks
	list, err := storedRecordings(ctx, tx, `a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return marks, err
	}
	for _, r := range list {
		if r.GarminID != 0 {
			marks.garminIDs = append(marks.garminIDs, r.GarminID)
		}
		if r.FileHash != "" {
			marks.hashes = append(marks.hashes, r.FileHash)
		}
		if !r.Start.IsZero() {
			marks.starts, marks.ends = append(marks.starts, r.Start), append(marks.ends, r.End)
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
	// WantedSince is when the account asked for the recording again, or zero.
	// Only deletions since then count.
	WantedSince time.Time
}

// IsDeletedRecording reports whether the account deleted the activity of a
// recording, or one of its legs. One of which a split-off part is left counts as
// deleted too, even if that happened before deletions were remembered.
func (db *DB) IsDeletedRecording(ctx context.Context, userID string, r ImportedRecording) (deleted bool, err error) {
	var wanted *time.Time
	if !r.WantedSince.IsZero() {
		wanted = &r.WantedSince
	}
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM deleted_recordings
			WHERE user_id = $1 AND (file_hash = $2 OR file_hash = ANY($4) OR garmin_activity_id = $3)
			  AND deleted_at > COALESCE((SELECT created_at FROM activities WHERE user_id = $1 AND id = NULLIF($5, '')::uuid), '-infinity')
			  AND ($6::timestamptz IS NULL OR deleted_at > $6)
		) OR $6 IS NULL AND EXISTS (SELECT 1`+recordingPartSQL+`)`,
		userID, r.FileHash, r.GarminActivityID, r.LegHashes, r.ParentID, wanted).Scan(&deleted); err != nil {
		return false, fmt.Errorf("check deleted recordings: %w", err)
	}
	return deleted, nil
}
