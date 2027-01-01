package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// What a fetch of the activities of a Garmin account reads and stores. It keeps
// the connection as it was when it began. What it learns about entries is stored
// in any case, but the connection changes only as long as the account did nothing
// with it meanwhile.

var (
	// ErrGarminNotDue means that there is nothing to fetch now.
	ErrGarminNotDue = errors.New("no fetch from Garmin is due")
	// ErrGarminThrottled means that Garmin is not to be asked yet.
	ErrGarminThrottled = errors.New("garmin is not to be asked yet")
	// ErrGarminSkipped means that the entry was deleted or left out meanwhile.
	ErrGarminSkipped = errors.New("the Garmin entry is not to be imported")
)

const (
	notifyGarmin = "garmin"

	GarminNoticeDone       = "notifications.garmin.done"
	GarminNoticeKeyExpires = "notifications.garmin.keyExpires"
	GarminNoticeKeyNeeded  = "notifications.garmin.keyNeeded"
)

// ForEachDueGarminConnection visits the accounts that have something to fetch.
func (db *DB) ForEachDueGarminConnection(ctx context.Context, visit func(context.Context, string) error) error {
	return db.forSelectedUsers(ctx, dbaccount.Jobs, `SELECT c.user_id FROM garmin_connections c JOIN users u ON u.id = c.user_id WHERE `+garminDueSQL, visit)
}

const garminKeyExpiresSQL = `c.key_expires_on BETWEEN CURRENT_DATE AND CURRENT_DATE + 7 AND NOT c.told_expiry`

// TellExpiringGarminKeys notifies every account once whose key expires within a
// week.
func (db *DB) TellExpiringGarminKeys(ctx context.Context) error {
	return db.forSelectedUsers(ctx, dbaccount.Jobs, `SELECT c.user_id FROM garmin_connections c JOIN users u ON u.id = c.user_id
		WHERE u.is_active AND u.deleted_at IS NULL AND `+garminKeyExpiresSQL, func(ctx context.Context, userID string) error {
		return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			var expires time.Time
			err := tx.QueryRow(ctx, `UPDATE garmin_connections c SET told_expiry = true WHERE c.user_id = $1 AND `+garminKeyExpiresSQL+` RETURNING c.key_expires_on`, userID).Scan(&expires)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("note the expiry of a Garmin key: %w", err)
			}
			day := expires.Format(time.DateOnly)
			return NotifyUserKeyed(ctx, tx, userID, notifyGarmin, "Garmin key expires", "Your Garmin key expires on "+day+".", GarminNoticeKeyExpires, map[string]any{"date": day})
		})
	})
}

// BeginGarminFetch reserves the connection of the account for a fetch and
// returns it, or ErrGarminNotDue.
func (db *DB) BeginGarminFetch(ctx context.Context, userID string) (*GarminConnection, error) {
	var c *GarminConnection
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		if c, err = readGarminConnection(ctx, tx, userID, " FOR UPDATE"); err != nil {
			return err
		}
		var due bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM garmin_connections c JOIN users u ON u.id = c.user_id WHERE c.user_id = $1 AND `+garminDueSQL+`)`,
			userID).Scan(&due); err != nil {
			return fmt.Errorf("check Garmin connection: %w", err)
		}
		if !due {
			return ErrGarminNotDue
		}
		// Whoever began an attempt that still runs did not get to its end.
		if _, err := tx.Exec(ctx, `UPDATE garmin_entries SET failure = $2 WHERE user_id = $1 AND failure = $3`, userID, GarminFailureInterrupted, garminAttemptRuns); err != nil {
			return fmt.Errorf("note interrupted Garmin attempts: %w", err)
		}
		c.begin()
		return c.save(ctx, tx, userID)
	})
	if errors.Is(err, ErrGarminNotConnected) {
		err = ErrGarminNotDue
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// ThrottleGarmin has nothing ask Garmin for this connection for a while. stated
// is the time Garmin named, 0 without one. It returns the end of the wait.
func (db *DB) ThrottleGarmin(ctx context.Context, userID, connectionID string, stated time.Duration) (until time.Time, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		c, err := readGarminConnection(ctx, tx, userID, " FOR UPDATE")
		if err != nil {
			return err
		}
		if c.ID != connectionID {
			return ErrGarminOutdated
		}
		c.throttle(stated)
		until = *c.ThrottledUntil
		return c.save(ctx, tx, userID)
	})
	if errors.Is(err, ErrGarminNotConnected) || errors.Is(err, ErrGarminOutdated) {
		return time.Now().Add(GarminWait(stated, 0)), nil
	}
	return until, err
}

// BeginGarminAttempt counts an attempt to import an entry before it is made, so
// that one that takes the process down is not repeated at once. startDay names
// the entry if it fails. It returns since when the account wants the entry
// although it was deleted, or the zero time. ErrGarminOutdated and
// ErrGarminThrottled end the fetch, ErrGarminSkipped only passes over the entry.
func (db *DB) BeginGarminAttempt(ctx context.Context, userID string, fetch *GarminConnection, id int64, startDay time.Time) (wantedSince time.Time, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		c, err := readGarminConnection(ctx, tx, userID, " FOR UPDATE")
		if errors.Is(err, ErrGarminNotConnected) || err == nil && (c.Change != fetch.Change || c.Paused) {
			return ErrGarminOutdated
		}
		if err != nil {
			return err
		}
		if c.ThrottledUntil != nil && c.ThrottledUntil.After(c.now) {
			return ErrGarminThrottled
		}
		var active, deleted bool
		if err := tx.QueryRow(ctx, `SELECT (SELECT is_active AND deleted_at IS NULL FROM users WHERE id = $1),
			EXISTS (SELECT 1 FROM deleted_recordings WHERE user_id = $1 AND garmin_activity_id = $2)`, userID, id).Scan(&active, &deleted); err != nil {
			return fmt.Errorf("begin Garmin attempt: %w", err)
		}
		switch {
		case !active:
			return ErrGarminOutdated
		case deleted:
			return ErrGarminSkipped
		}
		var wanted *time.Time
		if err := tx.QueryRow(ctx, `
			INSERT INTO garmin_entries AS e (user_id, garmin_activity_id, attempts, next_attempt_at, failure, start_day)
			VALUES ($1, $2, 1, clock_timestamp() + ($5::interval[])[1], $3, $4)
			ON CONFLICT (user_id, garmin_activity_id) DO UPDATE
			SET attempts = e.attempts + 1, next_attempt_at = clock_timestamp() + ($5::interval[])[e.attempts + 1], failure = $3, start_day = $4
			RETURNING wanted_since`, userID, id, garminAttemptRuns, startDay, garminRetries).Scan(&wanted); err != nil {
			return fmt.Errorf("begin Garmin attempt: %w", err)
		}
		if wanted != nil {
			wantedSince = *wanted
		}
		return nil
	})
	return wantedSince, err
}

// garminAttemptRuns stands for the reason as long as an attempt runs. The entry
// counts as missing meanwhile. If the process ends, the next fetch notes that.
const garminAttemptRuns = "running"

// The reasons why the import of an entry failed.
const (
	GarminFailureInterrupted = "interrupted" // the process ended meanwhile
	GarminFailureNoFile      = "no_file"     // Garmin has no file, or none to import
	GarminFailureTooLarge    = "too_large"
	GarminFailureUnreadable  = "unreadable"  // the file is damaged
	GarminFailureSlow        = "slow"        // reading the file took too long
	GarminFailureDenied      = "denied"      // Garmin denies the file
	GarminFailureUnavailable = "unavailable" // Garmin did not send the file
	GarminFailureThrottled   = "throttled"   // Garmin asked for fewer requests
	GarminFailureStorage     = "storage"     // Skadia could not store the recording
)

// GarminFaultOf is what a failed attempt is due to.
type GarminFaultOf int

const (
	// GarminFileFault ends with the last attempt.
	GarminFileFault GarminFaultOf = iota
	// GarminHopelessFile is not tried again.
	GarminHopelessFile
	// GarminServiceFault says nothing about the file, so there is no last attempt.
	GarminServiceFault
)

// FailGarminAttempt stores why an attempt failed.
func (db *DB) FailGarminAttempt(ctx context.Context, userID string, fetch *GarminConnection, id int64, fault GarminFaultOf, failure string) error {
	return db.afterGarminAttempt(ctx, userID, fetch, func(tx pgx.Tx, c *GarminConnection) error {
		tag, err := tx.Exec(ctx, `
			UPDATE garmin_entries SET failure = $3, next_attempt_at = CASE $4::int
				WHEN 1 THEN NULL WHEN 2 THEN COALESCE(next_attempt_at, clock_timestamp() + $5::interval) ELSE next_attempt_at END
			WHERE user_id = $1 AND garmin_activity_id = $2 AND attempts > 0`, userID, id, failure, int(fault), garminRetries[len(garminRetries)-1])
		if err != nil {
			return fmt.Errorf("store failed Garmin attempt: %w", err)
		}
		if c != nil && c.Counts != nil && tag.RowsAffected() > 0 {
			c.Counts.Missing, c.Counts.Failed = max(0, c.Counts.Missing-1), c.Counts.Failed+1
		}
		return nil
	})
}

// ReturnGarminAttempt takes back an attempt that the server ended in good order.
func (db *DB) ReturnGarminAttempt(ctx context.Context, userID string, fetch *GarminConnection, id int64) error {
	return db.afterGarminAttempt(ctx, userID, fetch, func(tx pgx.Tx, _ *GarminConnection) error {
		if _, err := tx.Exec(ctx, `DELETE FROM garmin_entries WHERE user_id = $1 AND garmin_activity_id = $2
			AND attempts = 1 AND activity_id IS NULL AND wanted_since IS NULL`, userID, id); err != nil {
			return fmt.Errorf("return Garmin attempt: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE garmin_entries SET `+noGarminAttemptsSQL+` WHERE user_id = $1 AND garmin_activity_id = $2 AND attempts = 1`, userID, id); err != nil {
			return fmt.Errorf("return Garmin attempt: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE garmin_entries SET attempts = attempts - 1, next_attempt_at = clock_timestamp(), failure = $3
			WHERE user_id = $1 AND garmin_activity_id = $2 AND attempts > 1`, userID, id, GarminFailureInterrupted); err != nil {
			return fmt.Errorf("return Garmin attempt: %w", err)
		}
		return nil
	})
}

// afterGarminAttempt locks the connection and saves what store changes. It gets
// nil if the account changed the connection meanwhile.
func (db *DB) afterGarminAttempt(ctx context.Context, userID string, fetch *GarminConnection, store func(pgx.Tx, *GarminConnection) error) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		c, err := lockGarminFetchTx(ctx, tx, userID, fetch)
		if err != nil {
			return err
		}
		if err := store(tx, c); err != nil || c == nil {
			return err
		}
		return c.save(ctx, tx, userID)
	})
}

// lockGarminFetchTx locks the connection and returns it, or nil if the account
// changed or removed it since the fetch began.
func lockGarminFetchTx(ctx context.Context, tx pgx.Tx, userID string, fetch *GarminConnection) (*GarminConnection, error) {
	c, err := readGarminConnection(ctx, tx, userID, " FOR UPDATE")
	if errors.Is(err, ErrGarminNotConnected) || err == nil && c.Change != fetch.Change {
		return nil, nil
	}
	return c, err
}

// GarminImport is what became of a downloaded entry.
type GarminImport struct {
	GarminID int64
	// WantedSince is the wish that the import fulfilled.
	WantedSince time.Time
	// ActivityID is the activity of the recording, empty if it counts as deleted.
	ActivityID string
	Created    bool
}

// SettleGarminImport links the entry to its activity. Without one, or if that
// was deleted meanwhile, no import creates it again unless the account chose it
// since then.
func (db *DB) SettleGarminImport(ctx context.Context, userID string, fetch *GarminConnection, i GarminImport) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var activities []string
		if i.ActivityID != "" {
			activities = []string{i.ActivityID}
		}
		held, err := holdActivitiesTx(ctx, tx, userID, activities)
		if err != nil {
			return err
		}
		c, err := lockGarminFetchTx(ctx, tx, userID, fetch)
		if err != nil {
			return err
		}
		if err := settleGarminEntryTx(ctx, tx, userID, i, held[i.ActivityID]); err != nil || c == nil {
			return err
		}
		c.settled(held[i.ActivityID], i.Created)
		return c.save(ctx, tx, userID)
	})
}

func settleGarminEntryTx(ctx context.Context, tx pgx.Tx, userID string, i GarminImport, exists bool) error {
	ids := []int64{i.GarminID}
	wanted, err := lockGarminEntriesTx(ctx, tx, userID, ids)
	if err != nil {
		return err
	}
	if exists {
		if err := linkGarminEntriesTx(ctx, tx, userID, ids, []string{i.ActivityID}); err != nil || i.WantedSince.IsZero() {
			return err
		}
		return forgetWantedDeletionsTx(ctx, tx, userID, i.ActivityID, i.WantedSince)
	}
	if wanted[i.GarminID].After(i.WantedSince) {
		return nil
	}
	return skipGarminEntriesTx(ctx, tx, userID, ids)
}

// The tolerances within which two recordings have the same times.
const (
	RecordingStartTolerance    = 2 * time.Second
	RecordingDurationTolerance = 5 * time.Second
)

// forgetWantedDeletionsTx forgets that the recording of an activity was deleted
// before the account wanted it again.
func forgetWantedDeletionsTx(ctx context.Context, tx pgx.Tx, userID, activityID string, wantedSince time.Time) error {
	marks, err := recordingMarksTx(ctx, tx, userID, []string{activityID})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		WITH old AS MATERIALIZED (
			SELECT ctid FROM deleted_recordings d
			WHERE d.user_id = $1 AND d.deleted_at <= $2 AND (d.file_hash = ANY($3) OR EXISTS (
				SELECT 1 FROM unnest($4::timestamptz[], $5::timestamptz[]) t(started_at, ended_at)
				WHERE d.started_at BETWEEN t.started_at - $6::interval AND t.started_at + $6::interval
				  AND (d.ended_at - d.started_at) - (t.ended_at - t.started_at) BETWEEN - $7::interval AND $7::interval))
			ORDER BY file_hash, garmin_activity_id, started_at, ended_at FOR UPDATE)
		DELETE FROM deleted_recordings d USING old WHERE d.ctid = old.ctid`,
		userID, wantedSince, marks.hashes, marks.starts, marks.ends, RecordingStartTolerance, RecordingDurationTolerance); err != nil {
		return fmt.Errorf("forget deleted recordings: %w", err)
	}
	return nil
}

// FinishGarminFetch stores how the fetch ended and when the next one is due. It
// reports false if the account did something with the connection meanwhile; then
// another fetch is due already.
func (db *DB) FinishGarminFetch(ctx context.Context, userID string, fetch *GarminConnection, end GarminFetchEnd, problem string) (current bool, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		c, err := lockGarminFetchTx(ctx, tx, userID, fetch)
		if err != nil || c == nil {
			return err
		}
		current = true
		var retry *time.Time
		if err := tx.QueryRow(ctx, `SELECT min(next_attempt_at) FROM garmin_entries WHERE user_id = $1 AND attempts > 0 AND start_day >= $2`,
			userID, c.Since).Scan(&retry); err != nil {
			return fmt.Errorf("read failed Garmin entries: %w", err)
		}
		c.finish(end, problem, fetch.now, retry)
		if err := c.tell(ctx, tx, userID, end); err != nil {
			return err
		}
		return c.save(ctx, tx, userID)
	})
	return current, err
}

// tell notifies the account of what happens once: the first fetch after which
// nothing is missing, and a key that Garmin no longer accepts.
func (c *GarminConnection) tell(ctx context.Context, tx pgx.Tx, userID string, end GarminFetchEnd) error {
	switch {
	case end == GarminFetchDone && !c.toldDone && c.Counts != nil && c.Counts.Missing == 0:
		c.toldDone = true
		return NotifyUserKeyed(ctx, tx, userID, notifyGarmin, "Garmin activities imported", fmt.Sprintf("%d activities are in Skadia, %d failed.", c.Counts.Present, c.Counts.Failed),
			GarminNoticeDone, map[string]any{"present": c.Counts.Present, "failed": c.Counts.Failed})
	case c.NeedsKey() && !c.toldKey:
		c.toldKey = true
		return NotifyUserKeyed(ctx, tx, userID, notifyGarmin, "Garmin needs a new key", "Garmin no longer accepts your key. Enter a new one.", GarminNoticeKeyNeeded, nil)
	}
	return nil
}

// RetryGarminFailures forgets all failed attempts, and the next fetch is due at
// once. What the account wanted stays wanted.
func (db *DB) RetryGarminFailures(ctx context.Context, userID string) (*GarminConnection, error) {
	var c *GarminConnection
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		if c, err = readGarminConnection(ctx, tx, userID, " FOR UPDATE"); err != nil {
			return err
		}
		ids, err := openGarminEntriesTx(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("read failed Garmin entries: %w", err)
		}
		if err := forgetGarminAttemptsTx(ctx, tx, userID, ids, time.Time{}); err != nil {
			return err
		}
		if n := c.Counts; n != nil {
			n.Missing, n.Failed = n.Missing+n.Failed, 0
		}
		c.acted()
		return c.save(ctx, tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// forgetGarminAttemptsTx forgets the attempts to import those of the entries
// that began since a day. The caller holds the entries.
func forgetGarminAttemptsTx(ctx context.Context, tx pgx.Tx, userID string, ids []int64, since time.Time) error {
	const which = ` WHERE user_id = $1 AND garmin_activity_id = ANY($2) AND attempts > 0 AND start_day >= $3`
	_, err := tx.Exec(ctx, `DELETE FROM garmin_entries`+which+` AND activity_id IS NULL AND wanted_since IS NULL`, userID, ids, since)
	if err == nil {
		_, err = tx.Exec(ctx, `UPDATE garmin_entries SET `+noGarminAttemptsSQL+which, userID, ids, since)
	}
	if err != nil {
		return fmt.Errorf("forget Garmin attempts: %w", err)
	}
	return nil
}

// GarminFailure is an entry whose import failed.
type GarminFailure struct {
	GarminID      int64
	StartDay      time.Time
	Reason        string
	Attempts      int
	NextAttemptAt *time.Time // nil if the attempts are over
}

// ListGarminFailures returns the failed entries since a day, the newest first.
func (db *DB) ListGarminFailures(ctx context.Context, userID string, since time.Time) ([]GarminFailure, error) {
	rows, err := db.Pool.Query(ctx, `SELECT garmin_activity_id, start_day, failure, attempts, next_attempt_at FROM garmin_entries
		WHERE user_id = $1 AND attempts > 0 AND failure <> $3 AND start_day >= $2 ORDER BY start_day DESC, garmin_activity_id DESC`, userID, since, garminAttemptRuns)
	if err != nil {
		return nil, fmt.Errorf("read failed Garmin entries: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[GarminFailure])
	if err != nil {
		return nil, fmt.Errorf("read failed Garmin entries: %w", err)
	}
	return list, nil
}

// StoreGarminIDs gives activities the Garmin IDs of their entries. It replaces
// one only if Garmin's list does not have it: earlier imports stored the ID of
// the upload. It leaves out legs and merged recordings. Whoever fails keeps what
// it has, as the link of the entry does not depend on it.
func (db *DB) StoreGarminIDs(ctx context.Context, userID string, activities map[int64]string, listed []int64) {
	ids := slices.Sorted(maps.Keys(activities))
	to := make([]string, len(ids))
	for i, id := range ids {
		to[i] = activities[id]
	}
	if _, err := db.Pool.Exec(ctx, `
		WITH held AS MATERIALIZED (
			SELECT id FROM activities WHERE user_id = $1 AND id = ANY($3::uuid[]) AND (garmin_activity_id IS NULL OR garmin_activity_id <> ALL($4))
			ORDER BY id FOR NO KEY UPDATE)
		UPDATE activities a SET garmin_activity_id = l.garmin_id
		FROM held JOIN (SELECT DISTINCT ON (activity_id) * FROM unnest($2::bigint[], $3::uuid[]) l(garmin_id, activity_id) ORDER BY activity_id, garmin_id) l ON l.activity_id = held.id
		WHERE a.id = held.id AND a.user_id = $1 AND a.parent_id IS NULL
		  AND (a.garmin_activity_id IS NULL OR a.garmin_activity_id <> ALL($4))
		  AND NOT EXISTS (SELECT 1 FROM activities o WHERE o.user_id = $1 AND o.garmin_activity_id = l.garmin_id)
		  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.user_id = $1 AND m.merged_id = a.id)
		  AND NOT `+MergedActivitySQL("a"), userID, ids, to, listed); err != nil {
		slog.Warn("store Garmin IDs", "error", err)
	}
}
