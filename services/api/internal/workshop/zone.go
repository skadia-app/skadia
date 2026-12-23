package workshop

import (
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// Sources of a derived workshop time zone.
const (
	ZoneFromActivities = "activities"
	ZoneFromProfile    = "profile"
	ZoneDefault        = "default"
)

// ValidZone reports whether an account can choose the zone.
func ValidZone(name string) bool {
	_, err := timezone.Load(name)
	return err == nil
}

// LoadZone is the only way a stored or requested zone name becomes a
// location. An account that never chose one evaluates in UTC.
func LoadZone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	zone, err := timezone.Load(name)
	if err != nil {
		return nil, fmt.Errorf("workshop time zone: %w", err)
	}
	return zone, nil
}

// DeriveZone picks the workshop time zone for an automatic takeover: the zone
// chosen for the account. UTC is also what an account has that never chose
// one, so then the most frequent valid zone of the latest activities wins, on
// a tie the one seen most recently. recent lists them, newest first.
func DeriveZone(recent []string, profile string) (zone, source string) {
	if profile != "UTC" && ValidZone(profile) {
		return profile, ZoneFromProfile
	}
	counts := map[string]int{}
	var order []string
	for _, name := range recent {
		if counts[name] == 0 {
			if !ValidZone(name) {
				continue
			}
			order = append(order, name)
		}
		counts[name]++
	}
	best := ""
	// order is by most recent occurrence, so a tie keeps the newer zone.
	for _, name := range order {
		if best == "" || counts[name] > counts[best] {
			best = name
		}
	}
	switch {
	case best != "":
		return best, ZoneFromActivities
	case ValidZone(profile):
		return profile, ZoneFromProfile
	default:
		return "UTC", ZoneDefault
	}
}
