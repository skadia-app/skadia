// Package workshop derives equipment history from dated facts.
package workshop

import (
	"errors"
	"time"
)

// Window is a period whose start belongs to it and whose end does not, so
// that consecutive periods neither overlap nor leave a gap. A zero bound is
// open. Every check of an activity or mounting against a period uses it.
type Window struct {
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
}

func (w Window) Contains(at time.Time) bool {
	return (w.Start.IsZero() || !at.Before(w.Start)) && (w.End.IsZero() || at.Before(w.End))
}

// Overlaps reports whether o has a share in w. A day the date line skipped is
// empty: nothing lies in it.
func (w Window) Overlaps(o Window) bool {
	return !w.empty() && (w.End.IsZero() || o.Start.Before(w.End)) && (o.End.IsZero() || w.Start.Before(o.End))
}

func (w Window) empty() bool { return !w.End.IsZero() && !w.Start.Before(w.End) }

// Clip limits o to the part inside w.
func (w Window) Clip(o Window) Window {
	if o.Start.Before(w.Start) {
		o.Start = w.Start
	}
	if !w.End.IsZero() && (o.End.IsZero() || o.End.After(w.End)) {
		o.End = w.End
	}
	return o
}

// CivilRange returns the half-open interval covering both local dates.
// A midnight transition can make the first instant of a day later than 00:00.
// The range of a day the date line skipped is empty.
func CivilRange(from, through string, zone *time.Location) (time.Time, time.Time, error) {
	if zone == nil {
		return time.Time{}, time.Time{}, errors.New("missing workshop time zone")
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
	start := dayBoundary(first, zone)
	end := dayBoundary(last.AddDate(0, 0, 1), zone)
	return start, end, nil
}

// dayBoundary finds the first instant of a day in the constant-offset
// intervals that can contain it. Treat the wall fields as UTC solely for
// arithmetic. All civil UTC offsets lie within one day, including historical
// date-line changes.
func dayBoundary(day time.Time, zone *time.Location) time.Time {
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

// CalendarDays counts local date changes, including across offset transitions.
func CalendarDays(start, end time.Time, zone *time.Location) int {
	return int(civilDay(end, zone) - civilDay(start, zone))
}

// civilDay numbers the local date of an instant.
func civilDay(at time.Time, zone *time.Location) int64 {
	y, m, d := at.In(zone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}
