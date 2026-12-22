package rules

import (
	"math"
	"strings"
	"sync"
	"time"

	"github.com/sixdouglas/suncalc"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

var activityLocations sync.Map // string -> *time.Location

// LocalActivityTime uses a recorded zone or fixed UTC offset. The server's
// local time zone must never affect rule matching.
func LocalActivityTime(startedAt time.Time, tz *string) time.Time {
	if tz == nil || startedAt.IsZero() {
		return startedAt.UTC()
	}
	name := strings.TrimSpace(*tz)
	if name == "" || name == "UTC" {
		return startedAt.UTC()
	}
	if cached, ok := activityLocations.Load(name); ok {
		return startedAt.In(cached.(*time.Location))
	}

	loc, err := timezone.LoadRecorded(name)
	if err != nil {
		return startedAt.UTC()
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
