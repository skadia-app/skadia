package database

import "fmt"

// activityLocalDateSQL uses interval offsets because PostgreSQL treats textual
// offsets as POSIX zones, whose sign is the opposite of the stored ISO offsets.
// The fixed-offset branch follows the activity rule range of -14:00 to +14:00.
// alias must be a static SQL alias from the caller, or empty.
func activityLocalDateSQL(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return localDateSQL(prefix+"started_at", prefix+"timezone")
}

func localDateSQL(instant, zone string) string {
	return fmt.Sprintf(`(CASE WHEN %[2]s ~ '^(UTC)?[+-]((0[0-9]|1[0-3]):[0-5][0-9]|14:00)$'
		THEN %[1]s AT TIME ZONE (right(%[2]s, 6)::interval)
		ELSE %[1]s AT TIME ZONE COALESCE(%[2]s, 'UTC')
	END)::date`, instant, zone)
}

// activityDayZoneSQL is the zone that decides an activity's calendar day: the
// recorded zone, else the account zone. Both arguments are static SQL.
func activityDayZoneSQL(alias, accountZone string) string {
	return fmt.Sprintf(`COALESCE(NULLIF(%s.timezone, ''), %s)`, alias, accountZone)
}

// activityLoadDaySQL is the calendar day an activity's training load counts for,
// for an activity alias a and its user u. instant is the start. Zones in the
// text array broken count as not recorded, for the account as UTC
// (withUnknownZones).
func activityLoadDaySQL(instant, broken string) string {
	known := func(zone string) string {
		return fmt.Sprintf(`CASE WHEN %[1]s <> ALL(%[2]s) THEN %[1]s END`, zone, broken)
	}
	return localDateSQL(instant, `COALESCE(`+known("NULLIF(a.timezone, '')")+`, `+known("u.timezone")+`)`)
}

// dayMovedSQL reports whether instant falls on another calendar day in next
// than in previous. A previous zone in the text array broken has no day, so
// every instant counts as moved.
func dayMovedSQL(instant, previous, next, broken string) string {
	return fmt.Sprintf(`CASE WHEN %s = ANY(%s) THEN true ELSE %s <> %s END`,
		previous, broken, localDateSQL(instant, previous), localDateSQL(instant, next))
}
