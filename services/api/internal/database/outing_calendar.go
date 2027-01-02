package database

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// OutingCalendar maps ambiguous names to full names and invalid zones to empty.
// Use it only in the transaction in which it was read.
type OutingCalendar struct{ replacements map[string]string }

// These IANA links are also fixed abbreviations in the database. Use the
// link targets so summer time and historical offsets follow the named zone.
var outingZoneLinks = map[string]string{
	"CET": "Europe/Brussels",
	"MET": "Europe/Brussels",
	"EET": "Europe/Athens",
	"WET": "Europe/Lisbon",
	"EST": "America/Panama",
	"MST": "America/Phoenix",
	"HST": "Pacific/Honolulu",
}

const outingZonesSQL = `SELECT DISTINCT timezone FROM activities WHERE user_id = $1 AND timezone <> ''`

// segmentZonesSQL covers every activity whose day segmentEffortsSQL may compute,
// also those that others do not see: one zone the database cannot convert would
// fail the leaderboard for everyone.
const segmentZonesSQL = `
	SELECT DISTINCT a.timezone
	FROM segment_efforts se
	JOIN activities a ON a.id = se.activity_id
	WHERE se.segment_id = $1 AND se.superseded_at IS NULL AND a.timezone <> ''`

// ReadOutingCalendar checks the distinct activity zones in a read-only,
// repeatable-read transaction. Some invalid offsets are accepted as named
// zones by the database, so a failed conversion alone is not sufficient.
func ReadOutingCalendar(ctx context.Context, tx pgx.Tx, accountID string) (OutingCalendar, error) {
	return readCalendar(ctx, tx, outingZonesSQL, accountID)
}

// readSegmentCalendar is ReadOutingCalendar for the activities with a time on a
// segment. Read it with the rights of the query that uses it.
func readSegmentCalendar(ctx context.Context, tx pgx.Tx, segmentID string) (OutingCalendar, error) {
	return readCalendar(ctx, tx, segmentZonesSQL, segmentID)
}

func readCalendar(ctx context.Context, tx pgx.Tx, zonesSQL, id string) (OutingCalendar, error) {
	rows, err := tx.Query(ctx, zonesSQL, id)
	if err != nil {
		return OutingCalendar{}, err
	}
	zones, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return OutingCalendar{}, err
	}
	cal := OutingCalendar{replacements: make(map[string]string)}
	candidates := make([]string, 0, len(zones))
	for _, zone := range zones {
		if _, err := timezone.LoadRecorded(zone); err != nil {
			cal.replacements[zone] = ""
			continue
		}
		if target, ok := outingZoneLinks[zone]; ok {
			cal.replacements[zone] = target
			zone = target
		}
		candidates = append(candidates, zone)
	}
	if len(candidates) == 0 {
		return cal, nil
	}
	// Check database support together. Only isolate individual conversions
	// when the two zone databases disagree. Never retry a statistics query.
	err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, "SELECT "+localDateSQL("now()", "z")+" FROM unnest($1::text[]) AS names(z)", candidates)
		return err
	})
	if !isUnknownZoneError(err) {
		return cal, err
	}
	found := false
	for _, zone := range zones {
		name, replaced := cal.replacements[zone]
		if !replaced {
			name = zone
		} else if name == "" {
			continue
		}
		ok, checkErr := KnowsTimeZone(ctx, tx, name)
		if checkErr != nil {
			return OutingCalendar{}, checkErr
		}
		if !ok {
			cal.replacements[zone] = ""
			found = true
		}
	}
	if !found {
		return OutingCalendar{}, err
	}
	return cal, nil
}

// Apply enables the same outing_day on both outings and their units.
func (c OutingCalendar) Apply(filter OutingFilter) OutingFilter {
	filter.localDays = true
	if len(c.replacements) > 0 {
		filter.args = slices.Clone(filter.args)
		filter.zoneReplacements = filter.Arg(c.replacements)
	}
	return filter
}

// outingDay is outing_day outside the database: the local date on which an outing
// with this recorded zone began, or that of UTC without a valid zone.
func outingDay(startedAt time.Time, zones ...*string) string {
	for _, zone := range zones {
		if zone == nil || *zone == "" {
			continue
		}
		name := cmp.Or(outingZoneLinks[*zone], *zone)
		if location, err := timezone.LoadRecorded(name); err == nil {
			return startedAt.In(location).Format(time.DateOnly)
		}
	}
	return startedAt.UTC().Format(time.DateOnly)
}

func (db *DB) withOutingSnapshot(ctx context.Context, userID string, read func(pgx.Tx, string, OutingCalendar) error) error {
	return db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		cal, err := ReadOutingCalendar(ctx, tx, accountID)
		if err != nil {
			return err
		}
		return read(tx, accountID, cal)
	})
}

// LocalDates selects the whole before its units are grouped. An inverted
// intersection deliberately matches no rows.
func (f *OutingFilter) LocalDates(r calendar.Range) {
	if r.From != "" {
		f.Totals("outing.outing_day >= " + f.Arg(r.From) + "::date")
	}
	if r.To != "" {
		f.Totals("outing.outing_day <= " + f.Arg(r.To) + "::date")
	}
}

// OutingPeriodSQL truncates a date as a timestamp without a session zone.
func OutingPeriodSQL(granularity string) string {
	return "date_trunc('" + safeGranularity(granularity) + "', outing_day::timestamp)::date"
}

func (f OutingFilter) knownZoneSQL(zone string) string {
	if f.zoneReplacements == "" {
		return zone
	}
	return "COALESCE(" + f.zoneReplacements + "::jsonb ->> (" + zone + "), " + zone + ")"
}

// zoneSQL returns the SQL for a recorded zone the database can convert, or NULL.
// bind adds a parameter to the query and returns its placeholder.
func (c OutingCalendar) zoneSQL(bind func(any) string) func(zone string) string {
	f := OutingFilter{}
	if len(c.replacements) > 0 {
		f.zoneReplacements = bind(c.replacements)
	}
	return func(zone string) string { return "NULLIF(" + f.knownZoneSQL(zone) + ", '')" }
}

// RecordingDaySQL joins local_day to activity a, together with the parent that
// RecordingDayJoinSQL expects.
func (c OutingCalendar) RecordingDaySQL(args *[]any) string {
	return outingParentJoinSQL + c.RecordingDayJoinSQL(args)
}

// RecordingDayJoinSQL supplies local_day for activity a with its real parent
// whole (from ActivityNetJoinSQL or a ranked outing). Only a leg can borrow a
// zone. Its siblings include legs excluded by any of the caller's filters.
func (c OutingCalendar) RecordingDayJoinSQL(args *[]any) string {
	known := c.zoneSQL(func(value any) string {
		*args = append(*args, value)
		return "$" + strconv.Itoa(len(*args))
	})
	zone := func(alias string) string { return known(alias + ".timezone") }
	return ` CROSS JOIN LATERAL (
		SELECT COALESCE(` + zone("a") + `, ` + zone("whole") + `, (
			` + recordingLegZonesSQL(zone("a"), " AND "+zone("a")+" IS NOT NULL") + ` LIMIT 1
		)) AS zone OFFSET 0
	) local_zone CROSS JOIN LATERAL (SELECT ` + localDateSQL("a.started_at", "local_zone.zone") + ` AS local_day) recording_date `
}

// Both a snapshot read and a locked recording use the first leg with a
// usable zone when neither the recording nor its parent has one.
func recordingLegZonesSQL(zone, condition string) string {
	return `SELECT ` + zone + ` FROM activities a
 WHERE a.user_id = $1 AND a.parent_id = whole.id AND ` + multisportParentIDSQL + ` IS NOT NULL` + condition + `
 ORDER BY a.started_at, a.id`
}

// A write cannot validate a snapshot of all zones before locking the row.
// Read related zones in the statement snapshot. Only the candidate is locked.
// outingDay uses the application zone database, so a zone missing only from
// the SQL server can still be resolved here.
func recordingZonesSQL() string {
	return `CASE WHEN whole.id IS NULL THEN ARRAY[a.timezone] ELSE ARRAY[a.timezone, whole.timezone] || ARRAY(` + recordingLegZonesSQL("a.timezone", "") + `) END`
}
