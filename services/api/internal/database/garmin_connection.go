package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The connection of an account to its Garmin account, and what Skadia knows
// about the entries of Garmin's list beyond what the activities tell.
//
// Everything that writes locks in this order: activities, the connection with
// the state of its health values, its entries, the remembered deletions. The one
// exception is the group of a merged recording, whose activities a deferred
// trigger locks at the commit; deletions run again if that ends in a deadlock. No
// lock is held during a request to Garmin.

var (
	ErrGarminNotConnected = errors.New("no Garmin account is connected")
	ErrGarminConnected    = errors.New("a Garmin account is already connected")
	// ErrGarminOutdated means that the connection or its period changed since
	// Garmin's list was read for it.
	ErrGarminOutdated = errors.New("the Garmin connection has changed since")
)

// GarminConnection is the connection of an account. Days are at midnight UTC.
type GarminConnection struct {
	ID           string
	EncryptedKey string
	KeyExpiresOn *time.Time
	// OwnerID is the Garmin account, nil until one of its activities was seen.
	OwnerID *int64
	// Since is the first local day to import, the zero time for all.
	Since time.Time
	// EarlierSince applies instead once the selection for it is confirmed.
	EarlierSince *time.Time
	Confirmed    bool
	// IntervalMinutes is 0 if Skadia looks for new activities only on request.
	IntervalMinutes int
	Paused          bool
	ThrottledUntil  *time.Time
	ConnectedAt     time.Time
	// Change is another one after every action of the account.
	Change string
	// NextFetchAt is nil if the next fetch waits for the account.
	NextFetchAt *time.Time
	// Problem tells why the last fetch did not end as planned, empty if it did.
	Problem       string
	FetchedAt     *time.Time // the last fetch without a problem
	NewActivities int        // what the last fetches with new ones imported
	Counts        *GarminCounts
	// Health has the state of every kind, in the order of GarminHealthKinds.
	Health []GarminHealth

	// Activities tells a fetch that it is time for them, and the fetch notes in
	// ActivitiesDone that nothing stopped it there.
	Activities, ActivitiesDone bool

	// countsAnew means that the next new activity is the first after everything
	// was there.
	countsAnew   bool
	storedHealth []GarminHealth // as read

	failures, throttles, keyRejections int
	toldDone, toldExpiry, toldKey      bool
	now                                time.Time
}

// GarminCounts is how many entries of Garmin's list since GarminConnection.Since
// are there, still missing, failed or left out.
type GarminCounts struct{ Present, Missing, Failed, Skipped int }

// Began returns the time of the database when the connection was read, for a fetch
// when it began.
func (c *GarminConnection) Began() time.Time { return c.now }

// ListedSince is the first day of the period that a selection is about.
func (c *GarminConnection) ListedSince() time.Time {
	if c.EarlierSince != nil {
		return *c.EarlierSince
	}
	return c.Since
}

// Listed tells whether a list read for the other state still fits.
func (c *GarminConnection) Listed(id string, since time.Time) bool {
	return c.ID == id && c.ListedSince().Equal(since)
}

// ChangeSince sets the first day to import. An earlier one than that of a
// confirmed selection waits for its own.
func (c *GarminConnection) ChangeSince(day time.Time) {
	if c.Confirmed && day.Before(c.Since) {
		c.EarlierSince = &day
		return
	}
	c.Since, c.EarlierSince = day, nil
}

func (c *GarminConnection) confirm() {
	c.Since, c.EarlierSince, c.Confirmed = c.ListedSince(), nil, true
}

const garminConnectionSQL = `
	SELECT id::text, api_key_enc, key_expires_on, garmin_owner_id, since, earlier_since, selection_confirmed,
	       interval_minutes, paused, throttled_until, connected_at, change::text, next_fetch_at, COALESCE(problem, ''),
	       fetched_at, new_activities, present, missing, failed, skipped, failures, throttles, key_rejections,
	       told_done, told_expiry, told_key, clock_timestamp()
	FROM garmin_connections WHERE user_id = $1`

func readGarminConnection(ctx context.Context, q Querier, userID, lock string) (*GarminConnection, error) {
	var c GarminConnection
	var present, missing, failed, skipped *int
	err := q.QueryRow(ctx, garminConnectionSQL+lock, userID).Scan(&c.ID, &c.EncryptedKey, &c.KeyExpiresOn, &c.OwnerID, &c.Since, &c.EarlierSince,
		&c.Confirmed, &c.IntervalMinutes, &c.Paused, &c.ThrottledUntil, &c.ConnectedAt, &c.Change, &c.NextFetchAt, &c.Problem,
		&c.FetchedAt, &c.NewActivities, &present, &missing, &failed, &skipped, &c.failures, &c.throttles, &c.keyRejections,
		&c.toldDone, &c.toldExpiry, &c.toldKey, &c.now)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGarminNotConnected
	}
	if err != nil {
		return nil, fmt.Errorf("read Garmin connection: %w", err)
	}
	if present != nil {
		c.Counts = &GarminCounts{*present, *missing, *failed, *skipped}
	}
	if c.Health, err = readGarminHealth(ctx, q, userID); err != nil {
		return nil, err
	}
	c.storedHealth = slices.Clone(c.Health)
	return &c, nil
}

// GetGarminConnection returns ErrGarminNotConnected if there is none.
func (db *DB) GetGarminConnection(ctx context.Context, userID string) (*GarminConnection, error) {
	return readGarminConnection(ctx, db.Pool, userID, "")
}

// CreateGarminConnection stores the key, its expiry, the owner and the period of
// a new connection. The rest starts with the defaults. health has all kinds of
// health values fetched.
func (db *DB) CreateGarminConnection(ctx context.Context, userID string, c GarminConnection, health bool) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO garmin_connections (user_id, api_key_enc, key_expires_on, garmin_owner_id, since)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (user_id) DO NOTHING`,
			userID, c.EncryptedKey, c.KeyExpiresOn, c.OwnerID, c.Since)
		if err != nil {
			return fmt.Errorf("create Garmin connection: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrGarminConnected
		}
		if !health {
			return nil
		}
		created, err := readGarminConnection(ctx, tx, userID, " FOR UPDATE")
		if err != nil {
			return err
		}
		for _, kind := range GarminHealthKinds {
			created.SwitchHealth(kind, true)
		}
		created.scheduleHealth(created.now)
		return created.save(ctx, tx, userID)
	})
}

// UpdateGarminConnection is an action of the account: change changes the
// connection while no one else can, and the next fetch is due at once. Without a
// change that is all it does. It returns the result. An error of change leaves
// the connection as it was.
func (db *DB) UpdateGarminConnection(ctx context.Context, userID string, change func(*GarminConnection) error) (*GarminConnection, error) {
	var c *GarminConnection
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		if c, err = readGarminConnection(ctx, tx, userID, " FOR UPDATE"); err != nil {
			return err
		}
		expires := c.KeyExpiresOn
		if err := change(c); err != nil {
			return err
		}
		c.acted()
		if expires == nil || c.KeyExpiresOn == nil || !expires.Equal(*c.KeyExpiresOn) {
			c.toldExpiry = false
		}
		return c.save(ctx, tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (c *GarminConnection) save(ctx context.Context, tx pgx.Tx, userID string) error {
	var present, missing, failed, skipped *int
	if n := c.Counts; n != nil {
		present, missing, failed, skipped = &n.Present, &n.Missing, &n.Failed, &n.Skipped
	}
	if _, err := tx.Exec(ctx, `
		UPDATE garmin_connections SET api_key_enc = $2, key_expires_on = $3, garmin_owner_id = $4, since = $5, earlier_since = $6,
		       selection_confirmed = $7, interval_minutes = $8, paused = $9, throttled_until = $10, change = $11, next_fetch_at = $12,
		       problem = NULLIF($13, ''), fetched_at = $14, new_activities = $15, present = $16, missing = $17, failed = $18, skipped = $19,
		       failures = $20, throttles = $21, key_rejections = $22, told_done = $23, told_expiry = $24, told_key = $25
		WHERE user_id = $1`,
		userID, c.EncryptedKey, c.KeyExpiresOn, c.OwnerID, c.Since, c.EarlierSince, c.Confirmed, c.IntervalMinutes, c.Paused, c.ThrottledUntil,
		c.Change, c.NextFetchAt, c.Problem, c.FetchedAt, c.NewActivities, present, missing, failed, skipped,
		c.failures, c.throttles, c.keyRejections, c.toldDone, c.toldExpiry, c.toldKey); err != nil {
		return fmt.Errorf("save Garmin connection: %w", err)
	}
	return c.saveHealth(ctx, tx, userID)
}

// DeleteGarminConnection forgets the key, the settings and what was still to be
// imported. Which activity belongs to which entry stays known.
func (db *DB) DeleteGarminConnection(ctx context.Context, userID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM garmin_connections WHERE user_id = $1`, userID); err != nil {
			return fmt.Errorf("delete Garmin connection: %w", err)
		}
		ids, err := openGarminEntriesTx(ctx, tx, userID)
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM garmin_entries WHERE user_id = $1 AND garmin_activity_id = ANY($2) AND activity_id IS NULL`, userID, ids)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE garmin_entries SET wanted_since = NULL, `+noGarminAttemptsSQL+` WHERE user_id = $1 AND garmin_activity_id = ANY($2)`, userID, ids)
		}
		if err != nil {
			return fmt.Errorf("forget Garmin entries: %w", err)
		}
		return nil
	})
}

// noGarminAttemptsSQL forgets the failed attempts of an entry.
const noGarminAttemptsSQL = `attempts = 0, next_attempt_at = NULL, failure = NULL, start_day = NULL`

// openGarminEntriesTx locks the entries that are wanted or failed.
func openGarminEntriesTx(ctx context.Context, tx pgx.Tx, userID string) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT garmin_activity_id FROM garmin_entries
		WHERE user_id = $1 AND (wanted_since IS NOT NULL OR attempts > 0) ORDER BY 1 FOR UPDATE`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// GarminKnown is what an account has and what it deleted.
type GarminKnown struct {
	Recordings []StoredRecording
	// Linked is the activity of an entry.
	Linked map[int64]string
	// Wanted is since when the account wants an entry although it was deleted or
	// left out before.
	Wanted map[int64]time.Time
	// Failed is when to try an entry again that failed, the zero time for never.
	// One whose import runs is not among them.
	Failed map[int64]time.Time
	// Deleted are the remembered IDs. Choosing an entry removes its ID.
	Deleted      map[int64]bool
	DeletedTimes []DeletedTimes
}

// DeletedTimes are the times of a recording and when it was deleted.
type DeletedTimes struct{ Start, End, DeletedAt time.Time }

// GetGarminKnown reads what Garmin's list is compared with. The deletions come
// last: an activity that is deleted meanwhile counts as present or as deleted,
// but never as missing.
func (db *DB) GetGarminKnown(ctx context.Context, userID string) (*GarminKnown, error) {
	known := &GarminKnown{Linked: map[int64]string{}, Wanted: map[int64]time.Time{}, Failed: map[int64]time.Time{}, Deleted: map[int64]bool{}}
	var err error
	if known.Recordings, err = storedRecordings(ctx, db.Pool, `a.user_id = $1`, userID); err != nil {
		return nil, err
	}
	var (
		garminID    int64
		activityID  *string
		wantedSince *time.Time
		failed      bool
		next        *time.Time
	)
	rows, err := db.Pool.Query(ctx, `SELECT garmin_activity_id, activity_id::text, wanted_since, attempts > 0 AND failure <> $2, next_attempt_at FROM garmin_entries WHERE user_id = $1`, userID, garminAttemptRuns)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&garminID, &activityID, &wantedSince, &failed, &next}, func() error {
			if activityID != nil {
				known.Linked[garminID] = *activityID
			}
			if wantedSince != nil {
				known.Wanted[garminID] = *wantedSince
			}
			if failed {
				known.Failed[garminID] = time.Time{}
				if next != nil {
					known.Failed[garminID] = *next
				}
			}
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read Garmin entries: %w", err)
	}
	var (
		deletedID  *int64
		start, end *time.Time
		deletedAt  time.Time
	)
	rows, err = db.Pool.Query(ctx, `SELECT garmin_activity_id, started_at, ended_at, deleted_at FROM deleted_recordings WHERE user_id = $1 AND file_hash IS NULL`, userID)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&deletedID, &start, &end, &deletedAt}, func() error {
			if deletedID != nil {
				known.Deleted[*deletedID] = true
			} else {
				known.DeletedTimes = append(known.DeletedTimes, DeletedTimes{*start, *end, deletedAt})
			}
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read deleted recordings: %w", err)
	}
	return known, nil
}

// GarminFindings is what a comparison found out, and the state of the
// connection it was made for.
type GarminFindings struct {
	ConnectionID string
	Since        time.Time
	// Change is that of a fetch, empty if the account asked for the comparison.
	Change  string
	OwnerID *int64
	// Linked are entries whose activity was recognized by its times.
	Linked map[int64]string
	// Deleted are entries that were recognized as deleted.
	Deleted []int64
	// Wanted is what the comparison knew of them. A wish made since then counts.
	Wanted map[int64]time.Time
	// Settled are entries that failed before and now are there, left out or no
	// longer in the list.
	Settled []int64
	// Counts of a comparison for the account without anything missing or failed
	// confirm the selection, as there is nothing to select.
	Counts GarminCounts
}

// SaveGarminFindings stores them and returns the connection, or
// ErrGarminOutdated if it has another period meanwhile.
func (db *DB) SaveGarminFindings(ctx context.Context, userID string, f GarminFindings) (*GarminConnection, error) {
	var c *GarminConnection
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		held, err := holdActivitiesTx(ctx, tx, userID, slices.Collect(maps.Values(f.Linked)))
		if err != nil {
			return err
		}
		if c, err = readGarminConnection(ctx, tx, userID, " FOR UPDATE"); err != nil {
			return err
		}
		if f.Change == "" && !c.Listed(f.ConnectionID, f.Since) || f.Change != "" && f.Change != c.Change {
			return ErrGarminOutdated
		}
		wanted, err := saveGarminEntriesTx(ctx, tx, userID, f, held)
		if err != nil {
			return err
		}
		if c.OwnerID == nil {
			c.OwnerID = f.OwnerID
		}
		c.keyWorks(f.Change == "")
		if f.Change == "" && f.Counts.Missing+f.Counts.Failed == 0 && !wanted && (!c.Confirmed || c.EarlierSince != nil) {
			c.confirm()
			c.acted()
		}
		if c.EarlierSince == nil || f.Change != "" {
			c.Counts = &f.Counts
		}
		return c.save(ctx, tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// saveGarminEntriesTx links the entries whose activities are held and leaves out
// those that were deleted. wanted tells that the account chose one of these
// meanwhile, which stays as it is.
func saveGarminEntriesTx(ctx context.Context, tx pgx.Tx, userID string, f GarminFindings, held map[string]bool) (wanted bool, err error) {
	var linked []int64
	var to []string
	deleted := slices.Clone(f.Deleted)
	for garminID, activityID := range f.Linked {
		if held[activityID] {
			linked, to = append(linked, garminID), append(to, activityID)
		} else {
			deleted = append(deleted, garminID)
		}
	}
	wishes, err := lockGarminEntriesTx(ctx, tx, userID, slices.Concat(linked, deleted, f.Settled))
	if err != nil {
		return false, err
	}
	if err := forgetGarminAttemptsTx(ctx, tx, userID, f.Settled, f.Since); err != nil {
		return false, err
	}
	if err := linkGarminEntriesTx(ctx, tx, userID, linked, to); err != nil {
		return false, err
	}
	found := len(deleted)
	deleted = slices.DeleteFunc(deleted, func(id int64) bool {
		since, ok := wishes[id]
		return ok && !since.Equal(f.Wanted[id])
	})
	return len(deleted) < found, skipGarminEntriesTx(ctx, tx, userID, deleted)
}

// linkGarminEntriesTx stores the activities of entries. The caller holds them.
func linkGarminEntriesTx(ctx context.Context, tx pgx.Tx, userID string, ids []int64, activities []string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO garmin_entries (user_id, garmin_activity_id, activity_id)
		SELECT $1, l.garmin_id, l.activity_id FROM unnest($2::bigint[], $3::uuid[]) l(garmin_id, activity_id) ORDER BY 2
		ON CONFLICT (user_id, garmin_activity_id) DO UPDATE SET activity_id = EXCLUDED.activity_id, wanted_since = NULL, `+noGarminAttemptsSQL,
		userID, ids, activities); err != nil {
		return fmt.Errorf("link Garmin entries: %w", err)
	}
	return nil
}

// holdActivitiesTx keeps activities from being deleted, so that no entry names
// one that is gone. It returns those that still exist.
func holdActivitiesTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT id::text FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR KEY SHARE`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("hold activities: %w", err)
	}
	var id string
	held := map[string]bool{}
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error { held[id] = true; return nil }); err != nil {
		return nil, fmt.Errorf("hold activities: %w", err)
	}
	return held, nil
}

// ConfirmGarminSelection leaves out the entries in skip from now on, has those
// in load imported although they were deleted or left out, and confirms the
// selection for the period since. Those in load that only failed are tried
// again, which overrides no deletion. Entries that got an activity meanwhile stay
// as they are. It returns ErrGarminOutdated if the connection has another period
// meanwhile.
func (db *DB) ConfirmGarminSelection(ctx context.Context, userID, connectionID string, since time.Time, skip, load []int64) (*GarminConnection, error) {
	var c *GarminConnection
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		if c, err = readGarminConnection(ctx, tx, userID, " FOR UPDATE"); err != nil {
			return err
		}
		if !c.Listed(connectionID, since) {
			return ErrGarminOutdated
		}
		present, err := garminEntriesWithActivityTx(ctx, tx, userID, slices.Concat(load, skip))
		if err != nil {
			return err
		}
		without := func(ids []int64) []int64 {
			return slices.DeleteFunc(slices.Clone(ids), func(id int64) bool { return present[id] })
		}
		skip, load := without(skip), without(load)
		if _, err := lockGarminEntriesTx(ctx, tx, userID, slices.Concat(load, skip)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT garmin_activity_id FROM garmin_entries e WHERE user_id = $1 AND garmin_activity_id = ANY($2) AND attempts > 0
			AND NOT EXISTS (SELECT 1 FROM deleted_recordings d WHERE d.user_id = e.user_id AND d.garmin_activity_id = e.garmin_activity_id)`, userID, load)
		if err != nil {
			return fmt.Errorf("read failed Garmin entries: %w", err)
		}
		failed, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return fmt.Errorf("read failed Garmin entries: %w", err)
		}
		if err := forgetGarminAttemptsTx(ctx, tx, userID, failed, time.Time{}); err != nil {
			return err
		}
		load = slices.DeleteFunc(load, func(id int64) bool { return slices.Contains(failed, id) })
		if _, err := tx.Exec(ctx, `
			INSERT INTO garmin_entries (user_id, garmin_activity_id, wanted_since) SELECT $1, id, now() FROM unnest($2::bigint[]) id ORDER BY id
			ON CONFLICT (user_id, garmin_activity_id) DO UPDATE SET wanted_since = now(), `+noGarminAttemptsSQL, userID, load); err != nil {
			return fmt.Errorf("choose Garmin entries: %w", err)
		}
		if err := skipGarminEntriesTx(ctx, tx, userID, skip); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM deleted_recordings WHERE user_id = $1 AND garmin_activity_id = ANY($2)`, userID, load); err != nil {
			return fmt.Errorf("choose Garmin entries: %w", err)
		}
		c.confirm()
		c.acted()
		return c.save(ctx, tx, userID)
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// garminEntriesWithActivityTx returns which of the entries are present, as in the
// comparison: linked to an activity, or with the ID of one whose import is
// finished. One that is deleted right now counts: the deletion
// waits for the connection and then remembers the entry.
func garminEntriesWithActivityTx(ctx context.Context, tx pgx.Tx, userID string, ids []int64) (map[int64]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT garmin_id FROM (
			SELECT a.garmin_activity_id AS garmin_id FROM activities a WHERE a.user_id = $1 AND (a.import_pending_hash = a.file_hash) IS NOT TRUE
			UNION ALL
			SELECT e.garmin_activity_id FROM garmin_entries e
			JOIN activities a ON a.id = e.activity_id AND a.user_id = e.user_id WHERE e.user_id = $1
		) known WHERE garmin_id = ANY($2)`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("read present Garmin entries: %w", err)
	}
	var id int64
	present := map[int64]bool{}
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error { present[id] = true; return nil }); err != nil {
		return nil, fmt.Errorf("read present Garmin entries: %w", err)
	}
	return present, nil
}

// lockGarminEntriesTx locks what is stored about the entries. The caller holds
// the connection, so nothing new is stored about them meanwhile. It returns
// since when entries are wanted.
func lockGarminEntriesTx(ctx context.Context, tx pgx.Tx, userID string, ids []int64) (map[int64]time.Time, error) {
	var (
		id     int64
		since  *time.Time
		wanted = map[int64]time.Time{}
	)
	rows, err := tx.Query(ctx, `SELECT garmin_activity_id, wanted_since FROM garmin_entries WHERE user_id = $1 AND garmin_activity_id = ANY($2) ORDER BY 1 FOR UPDATE`, userID, ids)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&id, &since}, func() error {
			if since != nil {
				wanted[id] = *since
			}
			return nil
		})
	}
	if err == nil {
		_, err = tx.Exec(ctx, `SELECT 1 FROM deleted_recordings WHERE user_id = $1 AND garmin_activity_id = ANY($2) ORDER BY garmin_activity_id FOR UPDATE`, userID, ids)
	}
	if err != nil {
		return nil, fmt.Errorf("lock Garmin entries: %w", err)
	}
	return wanted, nil
}

// skipGarminEntriesTx has no import create an activity for the entries again.
func skipGarminEntriesTx(ctx context.Context, tx pgx.Tx, userID string, ids []int64) error {
	if _, err := forgetGarminEntriesTx(ctx, tx, userID, nil, ids); err != nil {
		return err
	}
	return rememberDeletedRecordingsTx(ctx, tx, userID, recordingMarks{garminIDs: ids})
}

// forgetGarminEntriesTx removes the given entries and those of the activities,
// and returns all their IDs. The caller remembers them as deleted.
func forgetGarminEntriesTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string, ids []int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `
		WITH gone AS MATERIALIZED (
			SELECT garmin_activity_id FROM garmin_entries
			WHERE user_id = $1 AND (activity_id = ANY($2::uuid[]) OR garmin_activity_id = ANY($3::bigint[]))
			ORDER BY garmin_activity_id FOR UPDATE)
		DELETE FROM garmin_entries e USING gone WHERE e.user_id = $1 AND e.garmin_activity_id = gone.garmin_activity_id
		RETURNING e.garmin_activity_id`, userID, activityIDs, ids)
	if err != nil {
		return nil, fmt.Errorf("forget Garmin entries: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("forget Garmin entries: %w", err)
	}
	all := slices.Concat(found, ids)
	slices.Sort(all)
	return slices.Compact(all), nil
}
