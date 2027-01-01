package database

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A day holds one sleep, the one that ends on it. If several sleeps end on the
// same day, the one from the better source counts, like for every other value.
// Of two from the platform it is the one of the newer state, because the
// platform can correct a night to a shorter one. Otherwise the longest of one
// source counts. A device night can therefore never displace a night of the
// platform. A sleep whose times a person has confirmed always stays.

// storedSleep describes the row of one day.
type storedSleep struct {
	day    string
	wake   string // day of waking in the account zone
	start  time.Time
	end    time.Time
	source string // source of the sleep times
	state  string // state of the platform that named them, see model.ExportStateAt
	rank   int    // see health_source_rank
	fixed  bool   // a person has confirmed the sleep times
	legacy bool   // stored before sources were recorded
}

// lockSleep serialises all writers that can add a row for a night, because one
// sleep can move the rows of several days. The caller must not hold any of
// these rows. Writers that only supplement a stored night need no lock.
func lockSleep(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "sleep:"+userID)
	return err
}

func (s storedSleep) overlaps(start, end time.Time) bool {
	return s.start.Before(end) && start.Before(s.end)
}

// misplaced reports a night that earlier versions stored under the day on
// which it began.
func (s storedSleep) misplaced() bool {
	return s.source == "garmin_fit" && s.legacy && s.wake > s.day
}

const storedSleepQuery = `SELECT to_char(h.calendar_date,'YYYY-MM-DD') AS day,
       to_char(h.sleep_end_utc AT TIME ZONE $4,'YYYY-MM-DD') AS wake,
       h.sleep_start_utc AS start, h.sleep_end_utc AS end, w.origin->>'source' AS source,
       COALESCE(w.origin->>'export', '') AS state,
       health_source_rank('sleep_start_utc', w.origin) AS rank,
       health_is_confirmed('sleep_start_utc', w.origin) AS fixed, w.origin ? 'legacy' AS legacy
  FROM health_sleep h
 CROSS JOIN LATERAL (SELECT health_field_origin(h.metric_meta, 'sleep_start_utc', h.source_type) AS origin) w
 WHERE h.user_id = $1 AND h.calendar_date BETWEEN $2::date - $3::int AND $2::date + $3::int
 ORDER BY h.calendar_date FOR UPDATE OF h`

// storedSleeps returns the rows of a day and of so many days around it.
func storedSleeps(ctx context.Context, tx pgx.Tx, userID, day string, around int) ([]storedSleep, error) {
	zone, err := ReadAccountTimeZone(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, storedSleepQuery, userID, day, around, zone)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedSleep, error) {
		var s storedSleep
		err := row.Scan(&s.day, &s.wake, &s.start, &s.end, &s.source, &s.state, &s.rank, &s.fixed, &s.legacy)
		return s, err
	})
}

// prepareSleep makes the day of an imported sleep ready for the merge. It
// reports false if nothing is left to write.
func prepareSleep(ctx context.Context, tx pgx.Tx, s *model.HealthSleep) (bool, error) {
	if s.SleepStartUTC == nil || s.SleepEndUTC == nil {
		// A partial assessment can supplement a known night, never redefine
		// its endpoints or manufacture a window at midnight.
		err := writePartialSleep(ctx, tx, s)
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrIncompleteSleep
		}
		return false, err
	}
	if !s.SleepEndUTC.After(*s.SleepStartUTC) {
		return false, ErrIncompleteSleep
	}
	if err := lockSleep(ctx, tx, s.UserID); err != nil {
		return false, err
	}
	if s.SourceType != "garmin_fit" && s.SourceType != "garmin" {
		return true, nil
	}
	nearby, err := storedSleeps(ctx, tx, s.UserID, s.CalendarDate, 1)
	if err != nil {
		return false, err
	}
	// The same night can be stored under a neighbouring day: by an earlier
	// version, or because the device and the account were in different zones.
	// The day named by the platform export counts, between device files the
	// later one.
	var elsewhere []string
	for _, other := range nearby {
		if other.day == s.CalendarDate || !other.overlaps(*s.SleepStartUTC, *s.SleepEndUTC) {
			continue
		}
		if other.source == "garmin_fit" && (s.SourceType == "garmin" || other.legacy || other.day < s.CalendarDate) {
			elsewhere = append(elsewhere, other.day)
		} else if s.SourceType == "garmin_fit" && (other.source == "garmin" || other.source == "garmin_fit") {
			s.CalendarDate = other.day
			break
		}
	}
	free, err := makeRoomForSleep(ctx, tx, s.UserID, s.CalendarDate, storedSleep{
		source: s.SourceType, state: s.Origin.ExportState, start: *s.SleepStartUTC, end: *s.SleepEndUTC,
	})
	if err != nil || !free {
		return false, err
	}
	for _, day := range elsewhere {
		if err := moveSleep(ctx, tx, s.UserID, day, s.CalendarDate); err != nil {
			return false, err
		}
	}
	return true, nil
}

// makeRoomForSleep reports whether sleep, of which the source, its state and the
// times are set, may be written to the day. A misplaced night moves on to its own day first, which can shift a
// chain of them. Their files may arrive later or never.
func makeRoomForSleep(ctx context.Context, tx pgx.Tx, userID, day string, sleep storedSleep) (bool, error) {
	found, err := storedSleeps(ctx, tx, userID, day, 0)
	if err != nil || len(found) == 0 {
		return err == nil, err
	}
	stored := found[0]
	switch {
	case stored.rank < 0 || !stored.end.After(stored.start) || stored.overlaps(sleep.start, sleep.end):
		return true, nil // A placeholder, or the same sleep.
	case stored.misplaced():
		free, err := makeRoomForSleep(ctx, tx, userID, stored.wake, stored)
		if err != nil {
			return false, err
		}
		if free {
			return true, moveSleep(ctx, tx, userID, day, stored.wake)
		}
	case stored.source == "garmin" || stored.source == "garmin_fit":
		// Days and lengths of device files can be wrong or differ from the
		// export, so they only count between sleeps of the same rank.
		var rank int
		if err := tx.QueryRow(ctx, `SELECT health_source_rank('sleep_start_utc', jsonb_build_object('source', $1::text))`, sleep.source).Scan(&rank); err != nil {
			return false, err
		}
		order := cmp.Or(cmp.Compare(stored.rank, rank), cmp.Compare(stored.state, sleep.state),
			cmp.Compare(stored.end.Sub(stored.start), sleep.end.Sub(sleep.start)), stored.end.Compare(sleep.end))
		if order > 0 {
			slog.Info("health sleep: day already holds another sleep", "module", "health", "source", sleep.source, "stored_source", stored.source)
			return false, nil
		}
	default:
		// Confirmed times stay. Weaker entries give way value by value.
		return !stored.fixed, nil
	}
	return true, clearSleep(ctx, tx, userID, day)
}

// moveSleep files a night under another day. If that day has a row already,
// the merge rule decides between the values of both.
func moveSleep(ctx context.Context, tx pgx.Tx, userID, from, to string) error {
	tag, err := tx.Exec(ctx, `UPDATE health_sleep SET calendar_date=$3 WHERE user_id=$1 AND calendar_date=$2
        AND NOT EXISTS (SELECT 1 FROM health_sleep WHERE user_id=$1 AND calendar_date=$3)`, userID, from, to)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	var night []byte
	err = tx.QueryRow(ctx, `DELETE FROM health_sleep AS h WHERE user_id=$1 AND calendar_date=$2 RETURNING to_jsonb(h)`+withOrigin,
		userID, from).Scan(&night)
	if err != nil {
		return err
	}
	return writeHealth(ctx, tx, sleepStatement.partial, "garmin", nil, nil, userID, to, night)
}

// clearSleep removes the values of a sleep that no longer counts for the day.
// Values that a person has confirmed stay. The times become a placeholder.
func clearSleep(ctx context.Context, tx pgx.Tx, userID, day string) error {
	_, err := tx.Exec(ctx, `UPDATE health_sleep AS h SET (`+sleepStatement.assigned+`) = (
        SELECT `+sleepStatement.assigned+` FROM jsonb_populate_record(NULL::health_sleep, (
            SELECT COALESCE(jsonb_object_agg(k, to_jsonb(h)->k), '{}') || jsonb_build_object(
                'sleep_start_utc', h.sleep_start_utc, 'sleep_end_utc', h.sleep_end_utc, 'source_type', 'mobile',
                'metric_meta', COALESCE(jsonb_object_agg(k, v), '{}') || '{"sleep_start_utc":{"source":"mobile","placeholder":true}}')
            FROM jsonb_each(COALESCE(h.metric_meta, '{}')) AS known(k,v)
            WHERE jsonb_typeof(v) = 'object' AND health_is_confirmed(k, v))))
        WHERE user_id=$1 AND calendar_date=$2`, userID, day)
	return err
}
