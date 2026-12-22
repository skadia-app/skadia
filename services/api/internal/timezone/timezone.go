// Package timezone decides which time zone names are valid.
package timezone

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
	_ "time/tzdata" // names must not depend on the zone files of the host
)

// recordedOffset is a fixed UTC offset as stored in activities.timezone.
var recordedOffset = regexp.MustCompile(`^(?:UTC)?([+-])([0-9]{2}):([0-9]{2})$`)

// Load loads an IANA time zone by name. Unlike time.LoadLocation it rejects
// "", "Local", "localtime" and "posixrules": they stand for the zone of
// whichever host reads them and therefore differ between instances.
func Load(name string) (*time.Location, error) {
	switch name {
	case "", "Local", "localtime", "posixrules":
		return nil, fmt.Errorf("%q is not an IANA time zone name", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q", name)
	}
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
