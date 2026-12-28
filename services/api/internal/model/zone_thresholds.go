package model

import "slices"

// zoneThreshold returns the threshold that applies to activities of a sport
// and sub-sport, with the zones that hold it, or nil if there is none. This is
// the only place that ranks zones; calculation and display build on it:
//  1. zones the user entered, of the type the threshold belongs to
//  2. imported zones of that type
//  3. the other zones
//  4. the value from the profile of an export or an activity file
//
// Within each of them the sub-sport comes before the sport as a whole. The
// editor saves a threshold only with zones of its own type, so one that sits in
// other zones comes from a device, even if the user entered those zones.
//
// matchSportZones in the frontend applies the same order to the map colours.
func zoneThreshold[N int16 | int32 | float32](zones []TrainingZone, sport, subSport int16, zoneType string, value func(*TrainingZone) *N) (N, *TrainingZone) {
	var (
		best     *TrainingZone
		bestRank [2]int
	)
	for i := range zones {
		z := &zones[i]
		if v := value(z); v == nil || *v <= 0 || z.Sport != sport || z.SubSport != 0 && z.SubSport != subSport {
			continue
		}
		var rank [2]int
		switch {
		case z.ZoneType == zoneType && z.SourceType == ZoneSourceManual:
		case z.ZoneType == zoneType:
			rank[0] = 1
		case z.ZoneType != ZoneTypeProfile:
			rank[0] = 2
		default:
			rank[0] = 3
		}
		if z.SubSport != subSport {
			rank[1] = 1
		}
		if best == nil || slices.Compare(rank[:], bestRank[:]) < 0 {
			best, bestRank = z, rank
		}
	}
	if best == nil {
		return 0, nil
	}
	return *value(best), best
}

func ZoneThresholdHeartRate(zones []TrainingZone, sport, subSport int16) (int16, *TrainingZone) {
	return zoneThreshold(zones, sport, subSport, ZoneTypeHR, func(z *TrainingZone) *int16 { return z.ThresholdHeartRate })
}

func ZoneMaxHeartRate(zones []TrainingZone, sport, subSport int16) (int16, *TrainingZone) {
	return zoneThreshold(zones, sport, subSport, ZoneTypeHR, func(z *TrainingZone) *int16 { return z.MaxHeartRate })
}

func ZoneThresholdSpeedMps(zones []TrainingZone, sport, subSport int16) (float32, *TrainingZone) {
	return zoneThreshold(zones, sport, subSport, ZoneTypeSpeed, func(z *TrainingZone) *float32 { return z.ThresholdSpeedMps })
}

func ZoneFunctionalThresholdPower(zones []TrainingZone, sport, subSport int16) (int32, *TrainingZone) {
	return zoneThreshold(zones, sport, subSport, ZoneTypePower, func(z *TrainingZone) *int32 { return z.FunctionalThresholdPower })
}
