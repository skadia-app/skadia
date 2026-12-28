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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// ErrUnknownTimeZone means the process or the database does not know a time
// zone name. Stored, it would break every query that groups by local day.
var ErrUnknownTimeZone = errors.New("unknown time zone")

const pgInvalidParameterValue = "22023"

// CheckTimeZone returns ErrUnknownTimeZone unless zone is an IANA name that
// both the process and the database know. The two have their own zone lists.
func CheckTimeZone(ctx context.Context, q txBeginner, zone string) error {
	if _, err := timezone.Load(zone); err != nil {
		return fmt.Errorf("%w: %q", ErrUnknownTimeZone, zone)
	}
	return checkStoredTimeZone(ctx, q, zone)
}

type txBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// KnowsTimeZone reports whether zone is valid for activities.timezone: an IANA
// name or a fixed offset in which both the process and the database can compute
// local days. A writer leaves any other zone out: one such activity breaks
// every query over local days.
func KnowsTimeZone(ctx context.Context, q txBeginner, zone string) (bool, error) {
	if _, err := timezone.LoadRecorded(zone); err != nil {
		return false, nil
	}
	err := checkStoredTimeZone(ctx, q, zone)
	if errors.Is(err, ErrUnknownTimeZone) {
		return false, nil
	}
	return err == nil, err
}

// checkStoredTimeZone returns ErrUnknownTimeZone when localDateSQL fails for
// zone, which can also be a fixed offset. In a transaction it runs in a
// savepoint, so the caller can continue after the error.
func checkStoredTimeZone(ctx context.Context, q txBeginner, zone string) error {
	err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT `+localDateSQL("now()", "$1::text"), zone)
		return err
	})
	if isUnknownZoneError(err) {
		return fmt.Errorf("%w: %q", ErrUnknownTimeZone, zone)
	}
	return err
}

func isUnknownZoneError(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == pgInvalidParameterValue
}

// withUnknownZones runs query over the user's local days. If the database does
// not know a stored zone, query runs again with these zones in broken, for
// activityLoadDaySQL. Writers leave such zones out, but older versions and
// restored archives stored them, and one must not stop the whole query.
func (db *DB) withUnknownZones(ctx context.Context, userID string, query func(broken []string) error) error {
	err := query([]string{})
	if !isUnknownZoneError(err) {
		return err
	}
	broken, err := unknownStoredZones(ctx, db.Pool, userID)
	if err != nil {
		return err
	}
	slog.Warn("activities or the account have an unknown time zone", "user_id", userID, "zones", broken)
	return query(broken)
}

// unknownStoredZones returns those of the user's activity zones, the account
// zone and more that the database does not know.
func unknownStoredZones(ctx context.Context, q zoneChecker, userID string, more ...string) ([]string, error) {
	return unknownZonesOf(ctx, q, more, `
		SELECT timezone FROM activities WHERE user_id = $1 AND timezone <> ''
		UNION SELECT timezone FROM users WHERE id = $1`, userID)
}

// unknownActivityZonesTx is unknownStoredZones for the activity zones alone,
// for a reader of outingDaysSQL in a request transaction: the days of outings
// do not depend on the account zone, and the request role cannot read users.
func unknownActivityZonesTx(ctx context.Context, tx pgx.Tx, accountID string) ([]string, error) {
	return unknownZonesOf(ctx, tx, nil, `
		SELECT DISTINCT timezone FROM activities
		WHERE user_id = $1 AND timezone <> ''`, accountID)
}

// zoneChecker reads stored zones and checks each in a savepoint.
type zoneChecker interface {
	Querier
	txBeginner
}

// unknownZonesOf returns those of the zones that query selects and of more
// that the database does not know.
func unknownZonesOf(ctx context.Context, q zoneChecker, more []string, query string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	unknown, err := unknownTimeZones(append(stored, more...), func(zone string) error { return checkStoredTimeZone(ctx, q, zone) })
	return slices.AppendSeq([]string{}, maps.Keys(unknown)), err
}

// unknownTimeZones returns the zones that fail check, without duplicates.
func unknownTimeZones(zones []string, check func(zone string) error) (map[string]error, error) {
	seen := map[string]bool{}
	unknown := map[string]error{}
	for _, zone := range zones {
		if seen[zone] {
			continue
		}
		seen[zone] = true
		err := check(zone)
		if errors.Is(err, ErrUnknownTimeZone) {
			unknown[zone] = err
		} else if err != nil {
			return nil, err
		}
	}
	return unknown, nil
}

// AccountTimeZone returns the zone of the account (users.timezone), UTC when
// it is unset or unknown.
func (db *DB) AccountTimeZone(ctx context.Context, userID string) (string, error) {
	return ReadAccountTimeZone(ctx, db.Pool, userID)
}

// ReadAccountTimeZone is AccountTimeZone on a pool or in a transaction.
func ReadAccountTimeZone(ctx context.Context, q rowQuerier, userID string) (string, error) {
	var zone *string
	err := q.QueryRow(ctx, `SELECT timezone FROM users WHERE id = $1`, userID).Scan(&zone)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read account time zone: %w", err)
	}
	name, _ := accountZone(zone)
	return name, nil
}

// accountZone returns the zone of an account for its stored name: UTC for an
// account without a row (nil) and for a name that timezone.Resolve does not
// know. ReadAccountTimeZone and readRequestAccountProfile share this rule;
// readers that leave the zone to the database or derive one of their own do
// not use it.
func accountZone(stored *string) (string, *time.Location) {
	if stored == nil {
		return "UTC", time.UTC
	}
	return timezone.Resolve(*stored)
}

// AccountNow returns the present time in the zone of the account, for readers
// that need the current calendar day of the user.
func (db *DB) AccountNow(ctx context.Context, userID string) (time.Time, error) {
	return db.InAccountZone(ctx, userID, time.Now())
}

// CalendarDay returns the calendar day of an instant in its own location as
// midnight in UTC, the form in which readers compare local days. AccountNow
// and readRequestAccountProfile give the location of an account.
func CalendarDay(at time.Time) time.Time {
	return calendar.Day(at)
}

// InAccountZone returns an instant in the zone of the account.
func (db *DB) InAccountZone(ctx context.Context, userID string, at time.Time) (time.Time, error) {
	zone, err := db.AccountTimeZone(ctx, userID)
	if err != nil {
		return time.Time{}, err
	}
	_, loc := timezone.Resolve(zone)
	return at.In(loc), nil
}

// SetActivityTimezone stores the time zone determined for one activity of the
// user (SetActivityTimezones). An unknown zone is logged and left out, as in
// an import: it is no failure of the activity.
func (db *DB) SetActivityTimezone(ctx context.Context, userID, activityID, zone string) error {
	_, err := db.SetActivityTimezones(ctx, userID, map[string]string{activityID: zone})
	if errors.Is(err, ErrUnknownTimeZone) {
		slog.Warn("activity time zone left out", "activity_id", activityID, "error", err)
		return nil
	}
	return err
}

// SetActivityTimezones sets the IANA time zones of the user's activities
// (zones maps activity ID to zone) in one transaction and returns how many of
// them it updated. An activity whose training load now counts for another
// day is queued for the derived recompute in the same transaction, so the
// training load curve follows even when the process ends after the commit.
// Unknown zones are left out; the other activities are still updated and the
// error wraps ErrUnknownTimeZone. Multisport activities
// follow their legs (zonesOfLegs).
func (db *DB) SetActivityTimezones(ctx context.Context, userID string, zones map[string]string) (int, error) {
	if len(zones) == 0 {
		return 0, nil
	}
	ids, names := make([]string, 0, len(zones)), make([]string, 0, len(zones))
	for id, zone := range zones {
		ids, names = append(ids, id), append(names, zone)
	}
	var updated, moved int64
	var unknown error
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		rejected, err := unknownTimeZones(names, func(zone string) error { return CheckTimeZone(ctx, tx, zone) })
		if err != nil {
			return err
		}
		n := 0
		for i, zone := range names {
			if rejected[zone] == nil {
				ids[n], names[n] = ids[i], zone
				n++
			}
		}
		ids, names = ids[:n], names[:n]
		for _, err := range rejected {
			unknown = errors.Join(unknown, err)
		}
		requested := ids
		if ids, names, err = withParentZones(ctx, tx, userID, ids, names); err != nil {
			return err
		}
		movedIDs, err := lockMovedActivities(ctx, tx, userID, ids, names)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			WITH stored AS (
				UPDATE activities a SET timezone = r.zone
				FROM unnest($2::uuid[], $3::text[]) AS r(id, zone)
				WHERE a.id = r.id AND a.user_id = $1
				RETURNING a.id
			)
			SELECT count(*) FROM stored WHERE id = ANY($4::uuid[])`, userID, ids, names, requested).Scan(&updated); err != nil {
			return err
		}
		if len(movedIDs) == 0 {
			return nil
		}
		moved, err = enqueueDerivedRecomputeOfTx(ctx, tx, true, `SELECT unnest($1::uuid[])`, movedIDs)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("set activity time zones: %w", err)
	}
	if moved > 0 {
		db.StartQueuedRecompute(ctx, userID)
	} else {
		db.StartCountingRefresh(ctx, userID)
	}
	return int(updated), unknown
}

// withParentZones adds the multisport activities of the user's legs ids to them.
// These and the ones already in ids get the zone their legs give them once
// zones are stored. All of them are locked in id order first, so that a zone
// that a parallel call stores for another leg is seen.
func withParentZones(ctx context.Context, tx pgx.Tx, userID string, ids, zones []string) (allIDs, allZones []string, err error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT parent.id::text
		FROM activities a JOIN activities parent ON parent.id = a.parent_id AND parent.user_id = a.user_id
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[]) AND `+multisportParentIDSQL+` IS NOT NULL`, userID, ids)
	if err != nil {
		return nil, nil, err
	}
	parents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	all := slices.Concat(ids, parents)
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])
		ORDER BY id FOR NO KEY UPDATE`, userID, all); err != nil {
		return nil, nil, err
	}
	parentZones, err := zonesOfLegs(ctx, tx, userID, all, ids, zones)
	if err != nil {
		return nil, nil, err
	}
	allIDs, allZones = slices.Clone(ids), slices.Clone(zones)
	for id, zone := range parentZones {
		if i := slices.Index(allIDs, id); i >= 0 {
			allZones[i] = zone
			continue
		}
		allIDs, allZones = append(allIDs, id), append(allZones, zone)
	}
	return allIDs, allZones, nil
}

// zonesOfLegs maps the user's multisport activities parents to their time zone:
// that of the first leg whose zone is known. The day of the whole follows from
// it. zones are zones of the activities ids that are about to be stored. A
// multisport activity without such a leg is left out.
func zonesOfLegs(ctx context.Context, tx pgx.Tx, userID string, parents, ids, zones []string) (map[string]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.parent_id::text, COALESCE(r.zone, a.timezone)
		FROM activities a
		LEFT JOIN unnest($3::uuid[], $4::text[]) AS r(id, zone) ON r.id = a.id
		WHERE a.user_id = $1 AND a.parent_id = ANY($2::uuid[]) AND `+multisportParentIDSQL+` IS NOT NULL
		  AND COALESCE(r.zone, a.timezone) <> ''
		ORDER BY a.started_at, a.id`, userID, parents, ids, zones)
	if err != nil {
		return nil, err
	}
	type legZone struct{ parent, zone string }
	legs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (leg legZone, err error) {
		err = row.Scan(&leg.parent, &leg.zone)
		return leg, err
	})
	if err != nil {
		return nil, err
	}
	found, known := map[string]string{}, map[string]bool{}
	for _, leg := range legs {
		if found[leg.parent] != "" {
			continue
		}
		if _, checked := known[leg.zone]; !checked {
			if known[leg.zone], err = KnowsTimeZone(ctx, tx, leg.zone); err != nil {
				return nil, err
			}
		}
		if known[leg.zone] {
			found[leg.parent] = leg.zone
		}
	}
	return found, nil
}

// lockMovedActivities locks the user's activities ids in id order and returns
// those whose training load counts for another day in their new zone.
func lockMovedActivities(ctx context.Context, tx pgx.Tx, userID string, ids, zones []string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+activityDayZoneSQL("a", "u.timezone")+`
		FROM activities a JOIN users u ON u.id = a.user_id
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		ORDER BY a.id
		FOR NO KEY UPDATE OF a`, userID, ids)
	if err != nil {
		return nil, err
	}
	previous, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	unknown, err := unknownTimeZones(previous, func(zone string) error { return checkStoredTimeZone(ctx, tx, zone) })
	if err != nil {
		return nil, err
	}
	broken := slices.AppendSeq([]string{}, maps.Keys(unknown))
	rows, err = tx.Query(ctx, `
		SELECT a.id::text
		FROM unnest($2::uuid[], $3::text[]) AS r(id, zone)
		JOIN activities a ON a.id = r.id
		JOIN users u ON u.id = a.user_id
		WHERE a.user_id = $1
		  AND `+storedTrainingLoadFilter+`
		  AND `+dayMovedSQL("a.started_at", activityDayZoneSQL("a", "u.timezone"), "r.zone", "$4::text[]"),
		userID, ids, zones, broken)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
