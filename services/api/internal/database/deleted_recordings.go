package database

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recordings whose activities were deleted, so that an automatic import can
// leave them out. A recording is remembered by each of its marks on its own:
// its file, its Garmin activity ID, its entries at other services, and when it
// began and ended. The times recognize a file that a service has repacked, which
// has another hash. Deleted planned routes are remembered by their entry only.

// EntryKind is a kind of entries that a service lists under IDs of its own.
//
// Such an entry is stored as a mark like "komoot_tour:123" in the column of the
// file hash, which no hash can equal. A column of its own would have to join the
// unique key of the table. Servers of earlier versions name the columns of that
// key when they delete an activity, and would fail during an upgrade.
type EntryKind string

const (
	KomootTour  EntryKind = "komoot_tour"  // a recorded tour, imported as an activity
	KomootRoute EntryKind = "komoot_route" // a planned tour, imported as a route
	StravaEntry EntryKind = "strava_activity"
)

func (k EntryKind) mark(id int64) string { return string(k) + ":" + strconv.FormatInt(id, 10) }

func (k EntryKind) marks(ids []int64) []string {
	marks := make([]string, len(ids))
	for i, id := range ids {
		marks[i] = k.mark(id)
	}
	return marks
}

// heldSQL is true if the account $1 has what was imported from entry.id.
func (k EntryKind) heldSQL() string {
	switch k {
	case KomootTour:
		return `EXISTS (SELECT 1 FROM activities WHERE user_id = $1 AND komoot_tour_id = entry.id)`
	case StravaEntry:
		return `EXISTS (SELECT 1 FROM activities WHERE user_id = $1 AND strava_activity_id = entry.id)`
	default:
		return `EXISTS (SELECT 1 FROM planned_routes WHERE user_id = $1 AND source_platform = 'komoot' AND source_id = entry.id::text)`
	}
}

// ListedEntry is an entry in the list of a service. Start and End are the period
// of an activity, or zero.
type ListedEntry struct {
	ID         int64
	Start, End time.Time
}

// entriesSQL lists the entries of a kind, see listedArgs.
const entriesSQL = `unnest($2::bigint[], $3::text[], $4::timestamptz[], $5::timestamptz[]) AS entry(id, mark, started_at, ended_at)`

func (k EntryKind) listedArgs(userID string, entries []ListedEntry) []any {
	ids, marks := make([]int64, len(entries)), make([]string, len(entries))
	starts, ends := make([]*time.Time, len(entries)), make([]*time.Time, len(entries))
	for i, e := range entries {
		ids[i], marks[i] = e.ID, k.mark(e.ID)
		if !e.Start.IsZero() {
			starts[i], ends[i] = &e.Start, &e.End
		}
	}
	return []any{userID, ids, marks, starts, ends}
}

// entryDeletedSQL is true if the entry is remembered as deleted and its
// recording cannot be back. It can if an activity of its period was added since
// then in any way. One from a restored archive keeps the time of its creation,
// but has a file that was deleted along with the entry. Only an import that
// reads the file of the entry can tell whether it is the same recording. If not,
// that import remembers the entry again.
var entryDeletedSQL = `EXISTS (
	SELECT 1 FROM deleted_recordings d WHERE d.user_id = $1 AND d.file_hash = entry.mark AND NOT EXISTS (
		SELECT 1 FROM activities a WHERE a.user_id = $1
		  AND a.started_at <= entry.ended_at + interval '1 minute'
		  AND COALESCE(` + knownEndSQL("a") + `, a.started_at) >= entry.started_at - interval '1 minute'
		  AND (a.created_at > d.deleted_at OR EXISTS (
			SELECT 1 FROM deleted_recordings f WHERE f.user_id = $1 AND f.file_hash = a.file_hash AND f.deleted_at >= d.deleted_at))))`

// DeletedEntries returns which of the entries an import leaves out because the
// account deleted what was imported from them. One that something else in Skadia
// is linked to is there, also if its import is not finished.
func (db *DB) DeletedEntries(ctx context.Context, userID string, kind EntryKind, entries []ListedEntry) (map[int64]bool, error) {
	deleted := map[int64]bool{}
	if len(entries) == 0 {
		return deleted, nil
	}
	rows, err := db.Pool.Query(ctx, `SELECT entry.id FROM `+entriesSQL+` WHERE `+entryDeletedSQL+` AND NOT `+kind.heldSQL(),
		kind.listedArgs(userID, entries)...)
	if err != nil {
		return nil, fmt.Errorf("read deleted entries: %w", err)
	}
	var id int64
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error { deleted[id] = true; return nil }); err != nil {
		return nil, fmt.Errorf("read deleted entries: %w", err)
	}
	return deleted, nil
}

// CountNewEntries counts the entries an import would add: those without
// anything in Skadia that were not deleted either.
func (db *DB) CountNewEntries(ctx context.Context, userID string, kind EntryKind, entries []ListedEntry) (count int, err error) {
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM `+entriesSQL+` WHERE NOT `+entryDeletedSQL+` AND NOT `+kind.heldSQL(),
		kind.listedArgs(userID, entries)...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count new entries: %w", err)
	}
	return count, nil
}

// recordingMarks are the marks of the recordings that a deletion removes.
type recordingMarks struct {
	hashes       []string
	entries      []string // see EntryKind
	garminIDs    []int64
	starts, ends []time.Time
}

// StoredRecording is what an activity tells about the recording it stands for.
type StoredRecording struct {
	ActivityID string
	FileHash   string // empty without a file of its own
	GarminID   int64  // 0 if unknown
	StravaID   int64  // 0 if unknown
	KomootID   int64  // 0 if unknown
	// Unfinished means that the first import of the file was interrupted.
	Unfinished bool
	// Start and End are zero if unknown. Of a trimmed or split activity they are
	// those of the whole recording, of a multisport activity those of the legs
	// that are left.
	Start, End time.Time
	// whole is the multisport recording that the activity is a leg of, or the
	// activity itself.
	whole string
}

// storedRecordings reads the recordings of the activities a that meet the
// condition. Remembered deletions are compared with what this returns, so both
// come from here.
//
// Times are read only of an activity with a file hash. The result of a fusion,
// a later part of a split recording and an activity entered by hand in Skadia
// have none, so their times say nothing about a recording.
func storedRecordings(ctx context.Context, q Querier, condition string, args ...any) ([]StoredRecording, error) {
	return readRecordings(ctx, q, false, condition, args...)
}

// readRecordings is storedRecordings. withoutFile also reads the times of
// activities without a file hash.
func readRecordings(ctx context.Context, q Querier, withoutFile bool, condition string, args ...any) ([]StoredRecording, error) {
	var (
		r             StoredRecording
		list          []StoredRecording
		start         time.Time
		end, from, to *time.Time
		shownPartOnly bool
		unknown       []int
	)
	rows, err := q.Query(ctx, `
		SELECT a.id::text, COALESCE(a.file_hash, ''), COALESCE(a.garmin_activity_id, 0),
		       COALESCE(a.strava_activity_id, 0), COALESCE(a.komoot_tour_id, 0), COALESCE(a.import_pending_hash = a.file_hash, false),
		       a.started_at, `+knownEndSQL("a")+`, `+WindowEditedSQL(`a.id`)+`,
		       CASE WHEN a.stream_time_rev = a.streams_rev THEN a.stream_time_min END,
		       CASE WHEN a.stream_time_rev = a.streams_rev THEN a.stream_time_max END,
		       COALESCE((SELECT p.id FROM activities p WHERE p.id = a.parent_id AND p.user_id = a.user_id AND p.file_hash IS NOT NULL), a.id)::text
		FROM activities a WHERE `+condition, args...)
	if err != nil {
		return nil, fmt.Errorf("read recordings: %w", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&r.ActivityID, &r.FileHash, &r.GarminID, &r.StravaID, &r.KomootID, &r.Unfinished, &start, &end, &shownPartOnly, &from, &to, &r.whole}, func() error {
		r.Start, r.End = time.Time{}, time.Time{}
		switch {
		case r.FileHash == "" && !withoutFile:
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
		if r.StravaID != 0 {
			marks.entries = append(marks.entries, StravaEntry.mark(r.StravaID))
		}
		if r.KomootID != 0 {
			marks.entries = append(marks.entries, KomootTour.mark(r.KomootID))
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
		userID, slices.Concat(marks.hashes, marks.entries), marks.garminIDs, marks.starts, marks.ends); err != nil {
		return fmt.Errorf("remember deleted recordings: %w", err)
	}
	return nil
}

// ImportedRecording is what an import knows of a recording that no activity
// stands for.
type ImportedRecording struct {
	FileHash         string
	GarminActivityID int64
	// KomootTourID and StravaActivityIDs are its entries at these services.
	// Several activities of Strava can come from one recording.
	KomootTourID      int64
	StravaActivityIDs []int64
	// Shared means that further entries stand for the recording, which can have
	// none of the activities that were deleted.
	Shared bool
	// Start and End are only set if the service can list the recording again
	// with another file.
	Start, End time.Time
	// LegHashes identify the legs of a multisport recording.
	LegHashes []string
	// ParentID is the multisport activity of a leg. Only deletions since its
	// creation count: an earlier one was undone by importing it again.
	ParentID string
	// WantedSince is when the account asked for the recording again, or zero.
	// Only deletions since then count.
	WantedSince time.Time
}

// entries returns the marks of the entries of a recording.
func (r ImportedRecording) entries() []string {
	marks := StravaEntry.marks(r.StravaActivityIDs)
	if r.KomootTourID != 0 {
		marks = append(marks, KomootTour.mark(r.KomootTourID))
	}
	return marks
}

// IsDeletedRecording reports whether the account deleted the activity of a
// recording, or one of its legs. One of which a split-off part is left counts as
// deleted too, even if that happened before deletions were remembered.
func (db *DB) IsDeletedRecording(ctx context.Context, userID string, r ImportedRecording) (deleted bool, err error) {
	known := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM deleted_recordings d
			WHERE user_id = $1 AND (file_hash = $2 OR file_hash = ANY($4) OR garmin_activity_id = $3
			    OR `+deletedTimesSQL("$7::timestamptz", "$8::timestamptz")+`)
			  AND deleted_at > COALESCE((SELECT created_at FROM activities WHERE user_id = $1 AND id = NULLIF($5, '')::uuid), '-infinity')
			  AND ($6::timestamptz IS NULL OR deleted_at > $6)
		) OR $6 IS NULL AND EXISTS (SELECT 1`+recordingPartSQL+`)`,
		userID, r.FileHash, r.GarminActivityID, slices.Concat(r.LegHashes, r.entries()), r.ParentID, known(r.WantedSince), known(r.Start), known(r.End)).Scan(&deleted); err != nil {
		return false, fmt.Errorf("check deleted recordings: %w", err)
	}
	return deleted, nil
}

// deletedTimesSQL is true if the remembered recording d has these times.
func deletedTimesSQL(start, end string) string {
	return fmt.Sprintf(`(d.started_at BETWEEN %[1]s - %[3]s AND %[1]s + %[3]s
		AND (d.ended_at - d.started_at) - (%[2]s - %[1]s) BETWEEN - %[4]s AND %[4]s)`, start, end,
		fmt.Sprintf("interval '%d seconds'", int(RecordingStartTolerance.Seconds())),
		fmt.Sprintf("interval '%d seconds'", int(RecordingDurationTolerance.Seconds())))
}

// RememberDeletedEntries has the next import leave out the entries of a deleted
// recording by their IDs alone, without fetching its file. The recording may
// have been recognized by another mark. Of a shared one, only those count that
// are remembered already: the others may never have had an activity.
func (db *DB) RememberDeletedEntries(ctx context.Context, userID string, r ImportedRecording) error {
	entries := r.entries()
	if len(entries) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if r.Shared {
			rows, err := tx.Query(ctx, `SELECT file_hash FROM deleted_recordings WHERE user_id = $1 AND file_hash = ANY($2)`, userID, entries)
			if err == nil {
				entries, err = pgx.CollectRows(rows, pgx.RowTo[string])
			}
			if err != nil {
				return fmt.Errorf("read deleted entries: %w", err)
			}
		}
		return rememberDeletedRecordingsTx(ctx, tx, userID, recordingMarks{entries: entries})
	})
}

// ForgetDeletedEntries is for an import that creates deleted activities again.
// It comes before the activity: should the import be interrupted before that is
// linked to its entries, the next one must not take them for deleted, or it
// would never finish it. The marks of the file stay. They only count as long as
// no activity has it.
func (db *DB) ForgetDeletedEntries(ctx context.Context, userID string, r ImportedRecording) error {
	entries := r.entries()
	if len(entries) == 0 {
		return nil
	}
	if _, err := db.Pool.Exec(ctx, `
		WITH old AS MATERIALIZED (
			SELECT ctid FROM deleted_recordings WHERE user_id = $1 AND file_hash = ANY($2) ORDER BY file_hash FOR UPDATE)
		DELETE FROM deleted_recordings d USING old WHERE d.ctid = old.ctid`, userID, entries); err != nil {
		return fmt.Errorf("forget deleted entries: %w", err)
	}
	return nil
}
