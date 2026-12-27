package timezone

import (
	"errors"
	"fmt"
	"time"
)

// DayStart returns the first instant of calendar day YYYY-MM-DD in the IANA
// time zone accepted by Load. It handles midnight DST jumps (returns the first
// valid instant after the gap) and repeated midnights (returns the first one),
// and rejects invalid calendar dates, time parts, disallowed zones, and days
// skipped across the date line.
func DayStart(day, zoneName string) (time.Time, error) {
	loc, err := Load(zoneName)
	if err != nil {
		return time.Time{}, err
	}
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid calendar day %q", day)
	}
	start := DayBoundary(parsed, loc)
	if start.In(loc).Format(time.DateOnly) != day {
		return time.Time{}, fmt.Errorf("calendar day %q does not exist in %s", day, zoneName)
	}
	return start, nil
}

// CivilRange returns the half-open interval covering both local dates.
// A midnight transition can make the first instant of a day later than 00:00.
// The range of a day the date line skipped is empty.
func CivilRange(from, through string, zone *time.Location) (time.Time, time.Time, error) {
	if zone == nil {
		return time.Time{}, time.Time{}, errors.New("missing time zone")
	}
	first, err := time.Parse(time.DateOnly, from)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	last, err := time.Parse(time.DateOnly, through)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if last.Before(first) {
		return time.Time{}, time.Time{}, errors.New("end date precedes start date")
	}
	start := DayBoundary(first, zone)
	end := DayBoundary(last.AddDate(0, 0, 1), zone)
	return start, end, nil
}

// DayBoundary finds the first instant of a day in the constant-offset
// intervals that can contain it. Treat the wall fields as UTC solely for
// arithmetic. All civil UTC offsets lie within one day, including historical
// date-line changes.
func DayBoundary(day time.Time, zone *time.Location) time.Time {
	limit := day.Add(24 * time.Hour)
	for cursor := day.Add(-24 * time.Hour).In(zone); !cursor.After(limit); {
		_, offset := cursor.Zone()
		boundary := day.Add(-time.Duration(offset) * time.Second).In(zone)
		start, end := cursor.ZoneBounds()
		if !start.IsZero() && boundary.Before(start) {
			boundary = start
		}
		if end.IsZero() || boundary.Before(end) {
			return boundary
		}
		if !end.After(cursor) {
			break
		}
		cursor = end
	}
	return time.Time{}
}
