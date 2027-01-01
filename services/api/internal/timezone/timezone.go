// Package timezone decides which time zone names are valid.
package timezone

import (
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"
	_ "time/tzdata" // names must not depend on the zone files of the host
)

// recordedOffset is a fixed UTC offset as stored in activities.timezone.
var recordedOffset = regexp.MustCompile(`^(?:UTC)?([+-])([0-9]{2}):([0-9]{2})$`)

// loaded keeps every zone in use (name -> *time.Location). Reading one takes
// longer than evaluating a maintenance task in it.
var loaded sync.Map

// Load loads an IANA time zone by name. Unlike time.LoadLocation it rejects
// "", "Local", "localtime" and "posixrules": they stand for the zone of
// whichever host reads them and therefore differ between instances.
func Load(name string) (*time.Location, error) {
	switch name {
	case "", "Local", "localtime", "posixrules":
		return nil, fmt.Errorf("%q is not an IANA time zone name", name)
	}
	if loc, ok := loaded.Load(name); ok {
		return loc.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q", name)
	}
	loaded.Store(name, loc)
	return loc, nil
}

// Resolve returns the zone name and its location, or UTC for a name that Load
// rejects: a stored zone can come from an older version or a restored archive.
func Resolve(name string) (string, *time.Location) {
	loc, err := Load(name)
	if err != nil {
		return "UTC", time.UTC
	}
	return name, loc
}

// LoadRecorded loads the zone of an activity: an IANA name or a fixed offset
// between -14:00 and +14:00.
func LoadRecorded(name string) (*time.Location, error) {
	parts := recordedOffset.FindStringSubmatch(name)
	if parts == nil {
		return Load(name)
	}
	hour, _ := strconv.Atoi(parts[2])
	minute, _ := strconv.Atoi(parts[3])
	total := hour*60 + minute
	if minute >= 60 || total > 14*60 {
		return nil, fmt.Errorf("time zone offset %q is out of range", name)
	}
	if parts[1] == "-" {
		total = -total
	}
	return time.FixedZone(name, total*60), nil
}

// ClockTimes returns the instants at which clocks in loc show the date and
// time of clock; its own location does not matter. They only differ in an hour
// that clocks show twice, when they are set back.
func ClockTimes(clock time.Time, loc *time.Location) (earlier, later time.Time) {
	shown := time.Date(clock.Year(), clock.Month(), clock.Day(), clock.Hour(), clock.Minute(), clock.Second(), clock.Nanosecond(), time.UTC)
	at := time.Date(clock.Year(), clock.Month(), clock.Day(), clock.Hour(), clock.Minute(), clock.Second(), clock.Nanosecond(), loc)
	earlier, later = at, at
	// at is one of the two; the offset before or after the one in force then
	// gives the other.
	start, end := at.ZoneBounds()
	for _, change := range []time.Time{start, end} {
		if change.IsZero() {
			continue
		}
		for _, near := range []time.Time{change.Add(-time.Second), change} {
			_, offset := near.Zone()
			other := shown.Add(-time.Duration(offset) * time.Second).In(loc)
			if _, actual := other.Zone(); actual != offset {
				continue
			}
			if other.Before(earlier) {
				earlier = other
			}
			if other.After(later) {
				later = other
			}
		}
	}
	return earlier, later
}
