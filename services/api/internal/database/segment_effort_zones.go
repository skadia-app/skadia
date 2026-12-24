package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// Segment efforts and privacy zones. A trigger marks an effort when it is
// stored. If the zones of the rider or the GPS points change later, the marks
// follow here: at once for the points of one activity, in the background for
// the zones. Until all efforts are checked against a zone that covers more
// than before, nobody else sees any of them.

// JobTypeSegmentEffortZones is the lease job that drains a user's rows of
// segment_effort_zone_checks.
const JobTypeSegmentEffortZones = "segment_effort_zones"

// effortZoneCheckMaxAttempts is the number of failed runs after which a check
// is given up.
const effortZoneCheckMaxAttempts = 3

// errEffortZoneRanks marks a failure after the marks were stored.
var errEffortZoneRanks = errors.New("update segment ranks")

// EffortZoneCheck is a queued check of the efforts a user has on one segment.
// RequestedAt identifies the request: a later one keeps the row. With
// CheckSegments, the segment of the user is checked once as well: segments
// that others could see in a zone before new zones did that become private
// (ChangePrivacyZonesTx).
type EffortZoneCheck struct {
	UserID        string
	SegmentID     string
	RequestedAt   time.Time
	CheckSegments bool
}

// enqueueEffortZoneChecksTx queues all segments the user rode. The caller holds
// the zones exclusively, so no effort is stored in between.
func enqueueEffortZoneChecksTx(ctx context.Context, tx pgx.Tx, userID string, hold bool) error {
	return upsertEffortZoneChecksTx(ctx, tx, hold, false, `
		SELECT DISTINCT user_id, segment_id
		FROM segment_efforts
		WHERE user_id = $1 AND superseded_at IS NULL`, userID)
}

// upsertEffortZoneChecksTx queues the pairs of user and segment that sel
// returns. What an earlier request still needs stays.
func upsertEffortZoneChecksTx(ctx context.Context, tx pgx.Tx, hold, ranksDue bool, sel string, args ...any) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO segment_effort_zone_checks AS q (user_id, segment_id, hold, ranks_due)
		SELECT e.user_id, e.segment_id, %t, %t
		FROM (%s) e
		ORDER BY e.user_id, e.segment_id
		ON CONFLICT (user_id, segment_id) DO UPDATE SET
			hold = q.hold OR EXCLUDED.hold,
			ranks_due = q.ranks_due OR EXCLUDED.ranks_due,
			requested_at = clock_timestamp(),
			attempts = 0,
			last_error = NULL`, hold, ranksDue, sel), args...); err != nil {
		return fmt.Errorf("queue privacy zone check of efforts: %w", err)
	}
	return nil
}

// markEffortsInZonesTx decides again which of the current efforts matching
// filter (a condition on se) lie in a zone, and returns the segments where that
// changed. The caller shares the lock of the zones. The rows are locked first,
// so that two decisions about one effort follow each other and the later one
// sees the GPS points the earlier one saw, or newer ones.
func markEffortsInZonesTx(ctx context.Context, tx pgx.Tx, filter string, args ...any) ([]string, error) {
	if err := lockCurrentEffortsTx(ctx, tx, filter, args...); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		WITH checked AS MATERIALIZED (
			SELECT se.id, se.started_at,
			       skadia_effort_in_privacy_zone(se.activity_id, se.user_id, se.segment_version_id, se.started_at, se.elapsed_time_s) AS inside
			FROM segment_efforts se
			WHERE se.superseded_at IS NULL AND `+filter+`
		), changed AS (
			UPDATE segment_efforts se
			SET in_privacy_zone = checked.inside
			FROM checked
			WHERE se.id = checked.id AND se.started_at = checked.started_at
			  AND se.in_privacy_zone <> checked.inside
			RETURNING se.segment_id::text
		)
		SELECT DISTINCT segment_id FROM changed`, args...)
	if err != nil {
		return nil, fmt.Errorf("check efforts against privacy zones: %w", err)
	}
	segmentIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("check efforts against privacy zones: %w", err)
	}
	return segmentIDs, nil
}

// refreshEffortZonesOfActivityTx belongs to every change of the stored points
// and track of an activity and runs after both are written. The marks change
// with them; the background job updates the stored ranks.
func refreshEffortZonesOfActivityTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	var userID string
	if err := tx.QueryRow(ctx, `SELECT user_id::text FROM activities WHERE id = $1`, activityID).Scan(&userID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load rider of activity: %w", err)
	}
	// Efforts that are being stored right now were matched with the old points.
	if err := LockSegmentEffortReplacementTx(ctx, tx, activityID, userID); err != nil {
		return err
	}
	changed, err := markEffortsInZonesTx(ctx, tx, `se.activity_id = $1`, activityID)
	if err != nil || len(changed) == 0 {
		return err
	}
	return upsertEffortZoneChecksTx(ctx, tx, false, true,
		`SELECT $1::uuid AS user_id, unnest($2::uuid[]) AS segment_id`, userID, changed)
}

// retireEffortsOutsideWindowTx supersedes the current efforts of an activity
// that do not lie completely inside w, the part of the recording it shows, and
// queues the ranks of their segments. skadia_effort_in_privacy_zone asks the
// track first: an effort in a part the track no longer shows would count as
// outside every zone. The duration is a whole number of seconds, hence the
// extra one, as there. Efforts that still fit are found again by the matcher.
// The caller holds LockSegmentEffortReplacementTx. It returns whether there were
// such efforts.
func retireEffortsOutsideWindowTx(ctx context.Context, tx pgx.Tx, activityID, userID string, w editor.Window) (bool, error) {
	const outside = `se.activity_id = $1 AND se.user_id = $2 AND (
		se.started_at < $3::timestamptz OR se.started_at + make_interval(secs => se.elapsed_time_s + 1) > $4::timestamptz)`
	args := []any{activityID, userID, w.From, w.To}
	if err := lockCurrentEffortsTx(ctx, tx, outside, args...); err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `
		UPDATE segment_efforts se
		SET superseded_at = NOW(), superseded_reason = 'admin_correction',
		    superseded_by_recalculation_run_id = NULL, superseded_by_effort_id = NULL
		WHERE se.superseded_at IS NULL AND `+outside+`
		RETURNING se.segment_id::text`, args...)
	if err != nil {
		return false, fmt.Errorf("retire efforts outside the shown part: %w", err)
	}
	segmentIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("retire efforts outside the shown part: %w", err)
	}
	if len(segmentIDs) == 0 {
		return false, nil
	}
	return true, upsertEffortZoneChecksTx(ctx, tx, false, true,
		`SELECT DISTINCT $1::uuid AS user_id, id AS segment_id FROM unnest($2::uuid[]) id`, userID, segmentIDs)
}

// ClaimEffortZoneChecks returns up to limit queued checks of the user, oldest
// first, without the segments in skip. Only the single running job of the
// user drains them.
func (db *DB) ClaimEffortZoneChecks(ctx context.Context, userID string, limit int, skip []string) ([]EffortZoneCheck, error) {
	if skip == nil {
		skip = []string{}
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id::text, segment_id::text, requested_at, check_segments
		FROM segment_effort_zone_checks
		WHERE user_id = $1 AND segment_id <> ALL ($3::uuid[])
		ORDER BY hold DESC, requested_at, segment_id
		LIMIT $2`, userID, limit, skip)
	if err != nil {
		return nil, fmt.Errorf("claim privacy zone checks of efforts: %w", err)
	}
	checks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[EffortZoneCheck])
	if err != nil {
		return nil, fmt.Errorf("claim privacy zone checks of efforts: %w", err)
	}
	return checks, nil
}

// GetEffortZoneCheck returns the queued check of one segment, or nil.
func (db *DB) GetEffortZoneCheck(ctx context.Context, userID, segmentID string) (*EffortZoneCheck, error) {
	check := EffortZoneCheck{UserID: userID, SegmentID: segmentID}
	err := db.Pool.QueryRow(ctx, `
		SELECT requested_at, check_segments FROM segment_effort_zone_checks
		WHERE user_id = $1 AND segment_id = $2`, userID, segmentID).Scan(&check.RequestedAt, &check.CheckSegments)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load privacy zone check of efforts: %w", err)
	}
	return &check, nil
}

// RunEffortZoneCheck stores the marks of the efforts, then the ranks if a mark
// changed. A process that ends in between leaves ranks_due behind. With
// CheckSegments, it first makes the segment private if others could see it in
// a zone; that takes the zones exclusively.
func (db *DB) RunEffortZoneCheck(ctx context.Context, check EffortZoneCheck) error {
	var ranksDue bool
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if check.CheckSegments {
			if err := hideSegmentInZonesTx(ctx, tx, check); err != nil {
				return err
			}
		} else if err := LockZonesForEffortsTx(ctx, tx, check.UserID); err != nil {
			return err
		}
		changed, err := markEffortsInZonesTx(ctx, tx, `se.segment_id = $1 AND se.user_id = $2`, check.SegmentID, check.UserID)
		if err != nil {
			return err
		}
		ranksDue, err = releaseEffortZoneCheckTx(ctx, tx, check, len(changed) > 0)
		return err
	})
	if err != nil {
		return err
	}
	if ranksDue {
		if err := db.UpdateSegmentEffortRanks(ctx, check.SegmentID); err != nil {
			return fmt.Errorf("%w: %w", errEffortZoneRanks, err)
		}
	}
	return db.dropEffortZoneCheck(ctx, check)
}

// releaseEffortZoneCheckTx ends the hold once the marks are stored and reports
// whether ranks are due. A zone change cannot come in between, because the
// caller shares the lock of the zones. A later request for new points keeps
// its row, but its marks are stored as well.
func releaseEffortZoneCheckTx(ctx context.Context, tx pgx.Tx, check EffortZoneCheck, changed bool) (bool, error) {
	var ranksDue bool
	err := tx.QueryRow(ctx, `
		UPDATE segment_effort_zone_checks
		SET hold = false, check_segments = false, ranks_due = ranks_due OR $3
		WHERE user_id = $1 AND segment_id = $2
		RETURNING ranks_due`, check.UserID, check.SegmentID, changed).Scan(&ranksDue)
	if errors.Is(err, pgx.ErrNoRows) {
		return changed, nil
	}
	if err != nil {
		return false, fmt.Errorf("release privacy zone check of efforts: %w", err)
	}
	return ranksDue, nil
}

func (db *DB) dropEffortZoneCheck(ctx context.Context, check EffortZoneCheck) error {
	if _, err := db.Pool.Exec(ctx, `
		DELETE FROM segment_effort_zone_checks
		WHERE user_id = $1 AND segment_id = $2 AND requested_at = $3`, check.UserID, check.SegmentID, check.RequestedAt); err != nil {
		return fmt.Errorf("finish privacy zone check of efforts: %w", err)
	}
	return nil
}

// FailEffortZoneCheck records a failed run. A transient error says nothing
// about the efforts and counts for nothing. After effortZoneCheckMaxAttempts
// others the check is given up (GiveUpEffortZoneCheck); a transient error of
// that is returned, and the check waits for the next run.
func (db *DB) FailEffortZoneCheck(ctx context.Context, check EffortZoneCheck, cause error) error {
	if IsTransientDBError(cause) {
		return nil
	}
	var attempts int
	err := db.Pool.QueryRow(ctx, `
		UPDATE segment_effort_zone_checks
		SET attempts = attempts + 1, last_error = $4
		WHERE user_id = $1 AND segment_id = $2 AND requested_at = $3
		RETURNING attempts`, check.UserID, check.SegmentID, check.RequestedAt, cause.Error()).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record failed privacy zone check of efforts: %w", err)
	}
	if attempts < effortZoneCheckMaxAttempts {
		return nil
	}
	return db.GiveUpEffortZoneCheck(ctx, check, cause)
}

// GiveUpEffortZoneCheck drops a check that keeps failing, so that it does not
// hold back the other efforts of the account forever. Efforts nobody could
// check count as inside a zone. If the segment still waited for CheckSegments,
// it becomes private (hideUncheckedSegment). The next change of the segment
// updates its ranks.
func (db *DB) GiveUpEffortZoneCheck(ctx context.Context, check EffortZoneCheck, cause error) error {
	// Before the marks: storing them ends CheckSegments. A transient error
	// keeps the check for the next run. A lasting one leaves the segment as it
	// is, as nothing else could change it either.
	if err := db.hideUncheckedSegment(ctx, check); err != nil {
		if IsTransientDBError(err) || ctx.Err() != nil {
			return err
		}
		slog.Error("segment of a given-up privacy zone check could not be made private",
			"segment_id", check.SegmentID, "user_id", check.UserID, "error", err)
	}
	slog.Error("privacy zone check of segment efforts given up",
		"segment_id", check.SegmentID, "user_id", check.UserID, "error", cause)
	if !errors.Is(cause, errEffortZoneRanks) {
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			if err := LockZonesForEffortsTx(ctx, tx, check.UserID); err != nil {
				return err
			}
			if err := lockCurrentEffortsTx(ctx, tx, `se.segment_id = $1 AND se.user_id = $2`, check.SegmentID, check.UserID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE segment_efforts SET in_privacy_zone = true
				WHERE segment_id = $1 AND user_id = $2 AND superseded_at IS NULL`, check.SegmentID, check.UserID); err != nil {
				return fmt.Errorf("mark unchecked efforts: %w", err)
			}
			_, err := releaseEffortZoneCheckTx(ctx, tx, check, true)
			return err
		}); err != nil {
			return err
		}
	}
	return db.dropEffortZoneCheck(ctx, check)
}

// hideSegmentInZonesTx runs the check of CheckSegments. It takes the zones
// exclusively, which also covers the efforts.
func hideSegmentInZonesTx(ctx context.Context, tx pgx.Tx, check EffortZoneCheck) error {
	if err := lockPrivacyZonesTx(ctx, tx, check.UserID, true); err != nil {
		return err
	}
	var zones []byte
	if err := tx.QueryRow(ctx, `SELECT ST_AsEWKB(skadia_privacy_zones_geom($1))`, check.UserID).Scan(&zones); err != nil {
		return fmt.Errorf("load privacy zones: %w", err)
	}
	if zones == nil {
		return nil
	}
	_, err := hideSegmentsInAreaTx(ctx, tx, check.UserID, zones, true, check.SegmentID)
	return err
}

// hideUncheckedSegment makes the segment of a given-up check private if it was
// still due for CheckSegments and the user has a zone: nobody knows whether the
// segment lies in it.
func (db *DB) hideUncheckedSegment(ctx context.Context, check EffortZoneCheck) error {
	if !check.CheckSegments {
		return nil
	}
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockPrivacyZonesTx(ctx, tx, check.UserID, true); err != nil {
			return err
		}
		var due bool
		if err := tx.QueryRow(ctx, `
			SELECT check_segments FROM segment_effort_zone_checks
			WHERE user_id = $1 AND segment_id = $2
			FOR UPDATE`, check.UserID, check.SegmentID).Scan(&due); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("load check of the segment: %w", err)
		}
		if !due {
			return nil
		}
		var zoned bool
		if err := tx.QueryRow(ctx, `SELECT skadia_privacy_zones_geom($1) IS NOT NULL`, check.UserID).Scan(&zoned); err != nil {
			return fmt.Errorf("look for privacy zones: %w", err)
		}
		if zoned {
			if _, err := hideSegmentsInAreaTx(ctx, tx, check.UserID, nil, true, check.SegmentID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			UPDATE segment_effort_zone_checks SET check_segments = false
			WHERE user_id = $1 AND segment_id = $2`, check.UserID, check.SegmentID)
		return err
	})
}

// CountEffortZoneChecks returns the number of queued checks of the user.
func (db *DB) CountEffortZoneChecks(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM segment_effort_zone_checks WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count privacy zone checks of efforts: %w", err)
	}
	return n, nil
}

// InsertEffortZoneJob inserts the user's segment_effort_zones job. started =
// false: one is running and drains the queue.
func (db *DB) InsertEffortZoneJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypeSegmentEffortZones)
	return started, err
}

// EnsureEffortZoneJobs inserts a job for every user with queued checks and no
// running job (startUserJobs).
func (db *DB) EnsureEffortZoneJobs(ctx context.Context) (int, error) {
	users, err := db.usersWithoutRunningJob(ctx, "segment_effort_zone_checks", "true", JobTypeSegmentEffortZones)
	if err != nil {
		return 0, fmt.Errorf("users with queued privacy zone checks: %w", err)
	}
	return startUserJobs(users, func(u string) (bool, error) { return db.InsertEffortZoneJob(ctx, u) })
}

// startEffortZoneJob starts the job after a zone change at once. The sweep
// would find the queued checks as well, so a failure is only logged.
func (db *DB) startEffortZoneJob(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	n, err := db.CountEffortZoneChecks(ctx, userID)
	if err == nil && n > 0 {
		var started bool
		if started, err = db.InsertEffortZoneJob(ctx, userID); started {
			db.wakeLeaseJobRunner(userID)
		}
	}
	if err != nil {
		slog.Warn("privacy zone checks of efforts start with the next sweep", "user_id", userID, "error", err)
	}
}
