package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stored time range of an activity's stream rows.
//
// activity_streams is a hypertable partitioned by time. A load of one
// activity's rows without a time predicate makes the planner open every
// chunk (all of them, compressed or not), which costs far more than reading
// the rows. activities.stream_time_min and stream_time_max bound the time of
// every stored row of the activity (both NULL: no rows are stored); readers
// pass them as a time predicate so the planner keeps only the chunks that
// can hold the activity's rows. The rows read are the same: the range is a
// bound, not a filter.
//
// The range is valid only while activities.stream_time_rev equals
// activities.streams_rev. Every stream writer bumps streams_rev in the same
// transaction as its write (streams_rev_guard_test.go). The plain bump
// (bumpStreamsRevTx) leaves stream_time_rev behind and so invalidates the
// range; only the writers that keep it a bound carry it forward:
//   - bumpStreamsRevWidenTx: rows were inserted; the range grows by their
//     time range.
//   - bumpStreamsRevKeepTimesTx: rows were changed in place (no insert, no
//     change of time or activity_id) or partly deleted; the old range still
//     bounds them.
//   - deleteStreams: every row is gone; the range becomes empty.
//   - InitNewActivityStreamTimeRangeTx: the activity was created in the same
//     transaction and stores no rows yet.
//
// Every carrying update first locks the activity row (the UPDATE itself, or
// deleteStreams' FOR NO KEY UPDATE before its DELETE), so concurrent writers
// of one activity are serialized on that row and each one widens or empties
// the range its predecessor committed. A writer that forgets the range, or
// one of an older application version, only makes readers fall back to the
// load without a time predicate. stream_time_guard_test.go keeps the
// carrying writers honest.

// streamTimeBoundSQL is the time predicate added to a load with a valid
// range; first is the number of its lower-bound parameter.
func streamTimeBoundSQL(first int) string {
	return fmt.Sprintf(` AND time >= $%d AND time <= $%d`, first, first+1)
}

// streamTimeRange is the stored range of one activity together with the
// streams_rev it was read at.
type streamTimeRange struct {
	rev    int64
	valid  bool
	lo, hi *time.Time // both nil: no rows stored
}

// readStreamTimeRange reads the stored range of activityID. found is false
// when the activity does not exist.
func readStreamTimeRange(ctx context.Context, q Querier, activityID string) (r streamTimeRange, found bool, err error) {
	err = q.QueryRow(ctx, `
		SELECT streams_rev, COALESCE(stream_time_rev = streams_rev, false),
		       stream_time_min, stream_time_max
		FROM activities WHERE id = $1`, activityID).Scan(&r.rev, &r.valid, &r.lo, &r.hi)
	if errors.Is(err, pgx.ErrNoRows) {
		return streamTimeRange{}, false, nil
	}
	if err != nil {
		return streamTimeRange{}, false, fmt.Errorf("read stream time range: %w", err)
	}
	if (r.lo == nil) != (r.hi == nil) {
		r.valid = false
	}
	return r, true, nil
}

// loadActivityStreamRows reads stream rows of one activity, every row the
// statement head+order selects, and calls scan for each one.
//
// head is the statement up to the end of the WHERE conditions that select
// the activity's activity_streams rows; order is the rest of the statement
// (ORDER BY …, LIMIT, or the outer query around a subquery). $1 is
// activityID and $2… are params. With a valid stored range the load runs as
// head + streamTimeBoundSQL + order, the bound's parameters following
// params, planned for its values (pgx.QueryExecModeCacheDescribe), so only
// the chunks of the range are planned. streams_rev is then read again: if a
// writer committed in between, reset discards the scanned rows and the load
// runs without the range. Without a valid range the load runs as
// head + order with unboundedMode (nothing, or a pgx exec mode) before
// activityID and params, the statement the caller ran before the range
// existed. A valid empty range runs no statement: callers of an aggregate
// (one row even over no rows) keep the value they set for no rows.
func loadActivityStreamRows(ctx context.Context, q Querier, activityID, head, order string, params,
	unboundedMode []any, reset func(), scan func(pgx.Rows) error) error {
	r, found, err := readStreamTimeRange(ctx, q, activityID)
	if err != nil {
		return err
	}
	if found && r.valid {
		if r.lo == nil {
			return nil // no rows stored at r.rev
		}
		args := append(append([]any{pgx.QueryExecModeCacheDescribe, activityID}, params...), *r.lo, *r.hi)
		if err := queryActivityStreamRows(ctx, q, head+streamTimeBoundSQL(2+len(params))+order,
			args, scan); err != nil {
			return err
		}
		var rev int64
		err := q.QueryRow(ctx, `SELECT streams_rev FROM activities WHERE id = $1`, activityID).Scan(&rev)
		switch {
		case err == nil && rev == r.rev:
			return nil
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("re-read streams_rev: %w", err)
		}
		reset()
	}
	return queryActivityStreamRows(ctx, q, head+order, append(append(slices.Clone(unboundedMode), activityID), params...), scan)
}

func queryActivityStreamRows(ctx context.Context, q Querier, sql string, args []any, scan func(pgx.Rows) error) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// bumpStreamsRevWidenTx is bumpStreamsRevTx for a writer that inserted rows
// whose times lie in [lo, hi]: a valid range grows to include them and stays
// valid. lo and hi are the earliest and latest time written, as the same
// pgx timestamptz encoding stores them (nil when no row was written, which
// keeps the range).
func bumpStreamsRevWidenTx(ctx context.Context, q Querier, activityID string, lo, hi *time.Time) error {
	if (lo == nil) != (hi == nil) {
		return fmt.Errorf("bump streams_rev: incomplete stream time range")
	}
	if _, err := q.Exec(ctx, `
		UPDATE activities
		SET streams_rev = streams_rev + 1,
		    stream_time_min = CASE WHEN stream_time_rev = streams_rev
		                           THEN LEAST(stream_time_min, $2::timestamptz) END,
		    stream_time_max = CASE WHEN stream_time_rev = streams_rev
		                           THEN GREATEST(stream_time_max, $3::timestamptz) END,
		    stream_time_rev = CASE WHEN stream_time_rev = streams_rev
		                           THEN streams_rev + 1 END
		WHERE id = $1`, activityID, lo, hi); err != nil {
		return fmt.Errorf("bump streams_rev: %w", err)
	}
	return nil
}

// BumpStreamsRevWidenTx is bumpStreamsRevWidenTx for writers outside this
// package that insert activity_streams rows directly.
func BumpStreamsRevWidenTx(ctx context.Context, q Querier, activityID string, lo, hi *time.Time) error {
	return bumpStreamsRevWidenTx(ctx, q, activityID, lo, hi)
}

// bumpStreamsRevKeepTimesTx is bumpStreamsRevTx for a writer that changed
// rows in place without inserting rows and without changing time or
// activity_id (or deleted some rows): a valid range stays valid.
func bumpStreamsRevKeepTimesTx(ctx context.Context, q Querier, activityID string) error {
	if _, err := q.Exec(ctx, `
		UPDATE activities
		SET streams_rev = streams_rev + 1,
		    stream_time_rev = CASE WHEN stream_time_rev = streams_rev
		                           THEN streams_rev + 1 END
		WHERE id = $1`, activityID); err != nil {
		return fmt.Errorf("bump streams_rev: %w", err)
	}
	return nil
}

// BumpStreamsRevKeepTimesTx is bumpStreamsRevKeepTimesTx for writers outside
// this package that update activity_streams rows in place.
func BumpStreamsRevKeepTimesTx(ctx context.Context, q Querier, activityID string) error {
	return bumpStreamsRevKeepTimesTx(ctx, q, activityID)
}

// bumpStreamsRevAllDeletedTx is bumpStreamsRevTx for a writer that deleted
// every row of the activity: the range becomes valid and empty. The caller
// must have locked the activity row before its DELETE (deleteStreams).
func bumpStreamsRevAllDeletedTx(ctx context.Context, q Querier, activityID string) error {
	if _, err := q.Exec(ctx, `
		UPDATE activities
		SET streams_rev = streams_rev + 1,
		    stream_time_min = NULL, stream_time_max = NULL,
		    stream_time_rev = streams_rev + 1
		WHERE id = $1`, activityID); err != nil {
		return fmt.Errorf("bump streams_rev: %w", err)
	}
	return nil
}

// markStreamTimeRangeEmptyTx records that the activity stores no rows,
// without a revision bump (no row changed). Callers know there are none:
// deleteStreams found none under the activity row lock, or the activity was
// created in the same transaction. Writes only when the range changes.
func markStreamTimeRangeEmptyTx(ctx context.Context, q Querier, activityID string) error {
	if _, err := q.Exec(ctx, `
		UPDATE activities
		SET stream_time_min = NULL, stream_time_max = NULL, stream_time_rev = streams_rev
		WHERE id = $1
		  AND (stream_time_rev IS DISTINCT FROM streams_rev
		       OR stream_time_min IS NOT NULL OR stream_time_max IS NOT NULL)`, activityID); err != nil {
		return fmt.Errorf("mark empty stream time range: %w", err)
	}
	return nil
}

// InitNewActivityStreamTimeRangeTx records that an activity created in the
// same transaction stores no stream rows yet, so the writers that follow keep
// a valid range from the start. Only for an activity inserted in q's
// transaction: no other writer can have stored rows for it.
func InitNewActivityStreamTimeRangeTx(ctx context.Context, q Querier, activityID string) error {
	return markStreamTimeRangeEmptyTx(ctx, q, activityID)
}

// streamTimeSpan returns the earliest and latest time of streams (nil, nil
// for none).
func streamTimeSpan[T any](streams []T, at func(*T) time.Time) (lo, hi *time.Time) {
	for i := range streams {
		t := at(&streams[i])
		if lo == nil || t.Before(*lo) {
			lo = &t
		}
		if hi == nil || t.After(*hi) {
			hi = &t
		}
	}
	return lo, hi
}
