package rules

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sixdouglas/suncalc"
)

var (
	activityLocations sync.Map // string -> *time.Location
	activityOffset    = regexp.MustCompile(`^(?:UTC)?([+-])([0-9]{2}):([0-9]{2})$`)
)

// LocalActivityTime uses a recorded zone or fixed UTC offset. The server's
// local time zone must never affect rule matching.
func LocalActivityTime(startedAt time.Time, tz *string) time.Time {
	if tz == nil || startedAt.IsZero() {
		return startedAt.UTC()
	}
	name := strings.TrimSpace(*tz)
	if name == "" || name == "Local" || name == "UTC" {
		return startedAt.UTC()
	}
	if cached, ok := activityLocations.Load(name); ok {
		return startedAt.In(cached.(*time.Location))
	}

	var loc *time.Location
	if parts := activityOffset.FindStringSubmatch(name); parts != nil {
		hour, _ := strconv.Atoi(parts[2])
		minute, _ := strconv.Atoi(parts[3])
		total := hour*60 + minute
		if minute >= 60 || total > 14*60 {
			return startedAt.UTC()
		}
		if parts[1] == "-" {
			total = -total
		}
		loc = time.FixedZone(name, total*60)
	} else {
		var err error
		loc, err = time.LoadLocation(name)
		if err != nil {
			return startedAt.UTC()
		}
	}
	activityLocations.Store(name, loc)
	return startedAt.In(loc)
}

// SunElevation returns the solar elevation in degrees at the recorded start,
// or nil when the time or location is missing. Callers decide whether the
// current or historical rule projection exposes it for virtual activities.
func SunElevation(input map[string]any) any {
	started, _ := input["started_at"].(time.Time)
	lat, latOK := input["start_lat"].(float64)
	lon, lonOK := input["start_lon"].(float64)
	if !latOK || !lonOK || started.IsZero() {
		return nil
	}
	return suncalc.GetPosition(started, lat, lon).Altitude * 180 / math.Pi
}
