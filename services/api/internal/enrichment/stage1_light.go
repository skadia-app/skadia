package enrichment

import (
	"context"
	"time"

	suncalc "github.com/sixdouglas/suncalc"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func addLightFields(fields map[string]any, data *model.ActivityData) {
	// Time of day (requires GPS + start/end time; skip virtual — GPS is simulated)
	if usableLocation(data) && !data.EndedAt.Before(data.StartedAt) {
		if periods := TimeOfDayPeriods(data.StartLat, data.StartLng, data.StartedAt, data.EndedAt); len(periods) > 0 {
			fields["time_of_day"] = periods
		}

		sun := CalculateSunTimes(
			data.StartLat, data.StartLng, data.EndLat, data.EndLng,
			data.StartedAt, data.EndedAt, data.Streams,
		)
		if sun.SunriseAt != nil {
			fields["sunrise_at"] = *sun.SunriseAt
		}
		if sun.SunsetAt != nil {
			fields["sunset_at"] = *sun.SunsetAt
		}
	}

}

// RefreshImportLight handles a rule changing the virtual flag. It never
// regenerates intensity, title or automatic modifier tags.
func RefreshImportLight(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData) error {
	fields := map[string]any{"time_of_day": nil, "sunrise_at": nil, "sunset_at": nil}
	addLightFields(fields, data)
	return db.UpdateEnrichmentFields(ctx, activityID, fields)
}

// dayPeriod defines a named time-of-day period with its boundaries.
type dayPeriod struct {
	name  string
	start time.Time // inclusive
	end   time.Time // exclusive
}

// TimeOfDayPeriods returns all time-of-day periods an activity passes through,
// based on astronomical sun position at the given coordinates.
//
// Periods (chronological order for a day):
//   - nacht:               astronomical night (sun below -18°)
//   - astronomische-daemmerung: astronomical twilight (-18° to -12°)
//   - nautische-daemmerung:     nautical twilight (-12° to -6°)
//   - buergerliche-daemmerung:  civil twilight (-6° to sunrise/sunset)
//   - goldene-stunde:           golden hour (sun 0° to 6°)
//   - tag:                      full daylight (sun above 6°)
//
// Morning and evening periods of the same type are merged (e.g. only one
// "goldene-stunde" even if both morning and evening golden hour are touched).
func TimeOfDayPeriods(lat, lng float64, start, end time.Time) []string {
	times := suncalc.GetTimes(start, lat, lng)

	// Build ordered periods for the day. Some times can be zero (polar regions);
	// we skip those and let the surrounding periods absorb the gap.
	nightEnd := times[suncalc.NightEnd].Value // astro dawn
	nauticalDawn := times[suncalc.NauticalDawn].Value
	dawn := times[suncalc.Dawn].Value // civil dawn
	sunrise := times[suncalc.Sunrise].Value
	goldenHourEnd := times[suncalc.GoldenHourEnd].Value
	goldenHourStart := times[suncalc.GoldenHour].Value
	sunset := times[suncalc.Sunset].Value
	dusk := times[suncalc.Dusk].Value // civil dusk
	nauticalDusk := times[suncalc.NauticalDusk].Value
	night := times[suncalc.Night].Value // astro night

	// The first altitude crossed on a summer morning determines the
	// twilight that lasts across midnight. Extend just that period on
	// either side of the start day's solar events.
	early, late := start.Add(-24*time.Hour), start.Add(48*time.Hour)
	switch {
	case nightEnd.IsZero() && !nauticalDawn.IsZero():
		nightEnd, night = early, late
	case nauticalDawn.IsZero() && !dawn.IsZero():
		nauticalDawn, nauticalDusk = early, late
	case dawn.IsZero() && !sunrise.IsZero():
		dawn, dusk = early, late
	}

	// Build the period list; skip periods where boundaries are zero (polar)
	var periods []dayPeriod

	addPeriod := func(name string, s, e time.Time) {
		if s.IsZero() || e.IsZero() {
			return
		}
		if !e.After(s) {
			return
		}
		periods = append(periods, dayPeriod{name, s, e})
	}

	// Morning half
	addPeriod("nacht", early, nightEnd)
	addPeriod("astronomische-daemmerung", nightEnd, nauticalDawn)
	addPeriod("nautische-daemmerung", nauticalDawn, dawn)
	addPeriod("buergerliche-daemmerung", dawn, sunrise)
	addPeriod("goldene-stunde", sunrise, goldenHourEnd)

	// Daytime
	addPeriod("tag", goldenHourEnd, goldenHourStart)

	// Evening half
	addPeriod("goldene-stunde", goldenHourStart, sunset)
	addPeriod("buergerliche-daemmerung", sunset, dusk)
	addPeriod("nautische-daemmerung", dusk, nauticalDusk)
	addPeriod("astronomische-daemmerung", nauticalDusk, night)
	addPeriod("nacht", night, late)

	// Intervals are half-open. An instantaneous activity belongs to the
	// period beginning at that timestamp, never the one ending there.
	seen := make(map[string]bool)
	var result []string
	for _, p := range periods {
		overlaps := start.Before(p.end) && end.After(p.start)
		if start.Equal(end) {
			overlaps = !start.Before(p.start) && start.Before(p.end)
		}
		if overlaps && !seen[p.name] {
			seen[p.name] = true
			result = append(result, p.name)
		}
	}

	return result
}

// SunResult holds the calculated sunrise and sunset times for an activity.
type SunResult struct {
	SunriseAt *time.Time
	SunsetAt  *time.Time
}

// CalculateSunTimes computes sunrise/sunset times for an activity, using
// the GPS coordinates at the time of each event for accuracy on long tracks.
//
// Algorithm:
//  1. Compute preliminary times at the start point
//  2. If sunrise falls WITHIN [startedAt, endedAt]: find the stream point
//     closest to that time and recompute with its coordinates
//  3. If sunset falls WITHIN [startedAt, endedAt]: same refinement
//  4. If sunrise is BEFORE the activity: use start point coordinates
//  5. If sunset is AFTER the activity: use end point coordinates
//  6. If an event is completely irrelevant (e.g. next day): return nil
func CalculateSunTimes(
	startLat, startLng, endLat, endLng float64,
	startedAt, endedAt time.Time,
	streams []model.StreamPoint,
) SunResult {
	var result SunResult

	// Preliminary calculation at start point
	times := suncalc.GetTimes(startedAt, startLat, startLng)
	prelimSunrise := times[suncalc.Sunrise].Value
	prelimSunset := times[suncalc.Sunset].Value

	// Handle sunrise
	if !prelimSunrise.IsZero() {
		if prelimSunrise.After(startedAt) && prelimSunrise.Before(endedAt) {
			// Sunrise during activity — refine with track coordinates
			lat, lng := findCoordsAtTime(prelimSunrise, startLat, startLng, streams)
			refined := suncalc.GetTimes(startedAt, lat, lng)
			t := refined[suncalc.Sunrise].Value
			if !t.IsZero() {
				result.SunriseAt = &t
			}
		} else if !prelimSunrise.After(startedAt) {
			// Sunrise before activity — use start point value
			result.SunriseAt = &prelimSunrise
		}
		// else: sunrise after activity end → irrelevant (nil)
	}

	// Handle sunset
	if !prelimSunset.IsZero() {
		if prelimSunset.After(startedAt) && prelimSunset.Before(endedAt) {
			// Sunset during activity — refine with track coordinates
			lat, lng := findCoordsAtTime(prelimSunset, startLat, startLng, streams)
			refined := suncalc.GetTimes(startedAt, lat, lng)
			t := refined[suncalc.Sunset].Value
			if !t.IsZero() {
				result.SunsetAt = &t
			}
		} else if !prelimSunset.Before(endedAt) {
			// Sunset after activity — use end point (or start if no end GPS)
			if endLat != 0 || endLng != 0 {
				t := suncalc.GetTimes(startedAt, endLat, endLng)[suncalc.Sunset].Value
				if !t.IsZero() {
					result.SunsetAt = &t
				}
			} else {
				result.SunsetAt = &prelimSunset
			}
		}
		// else: sunset before activity start → irrelevant (nil)
	}

	return result
}

// findCoordsAtTime returns the GPS coordinates of the stream point closest to
// the given time. Uses binary search since streams are chronologically sorted.
// Falls back to the provided default coordinates if no streams have GPS data.
func findCoordsAtTime(t time.Time, defaultLat, defaultLng float64, streams []model.StreamPoint) (float64, float64) {
	if len(streams) == 0 {
		return defaultLat, defaultLng
	}

	target := t.UnixMilli()

	// Binary search for the closest timestamp
	lo, hi := 0, len(streams)-1
	for lo < hi {
		mid := (lo + hi) / 2
		if streams[mid].Time.UnixMilli() < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}

	// Check lo and lo-1 to find the closest
	bestIdx := lo
	if lo > 0 {
		diffLo := abs64(streams[lo].Time.UnixMilli() - target)
		diffPrev := abs64(streams[lo-1].Time.UnixMilli() - target)
		if diffPrev < diffLo {
			bestIdx = lo - 1
		}
	}

	// Walk outward from bestIdx to find a point with GPS data
	for d := range streams {
		for _, idx := range []int{bestIdx + d, bestIdx - d} {
			if idx < 0 || idx >= len(streams) {
				continue
			}
			if streams[idx].Lat != nil && streams[idx].Lng != nil {
				return *streams[idx].Lat, *streams[idx].Lng
			}
		}
	}

	return defaultLat, defaultLng
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
