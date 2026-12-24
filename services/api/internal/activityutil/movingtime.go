package activityutil

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// maxGapSeconds is the maximum time gap between two consecutive stream points
// that is still counted as a single interval. Gaps larger than this are
// treated as pauses regardless of speed (e.g. GPS signal loss, tunnel, rest).
const maxGapSeconds = 300 // 5 minutes

// movingThresholdForTuple returns the minimum speed in m/s that counts as
// "moving" for the given sport tuple. It delegates to the centralized taxonomy.
func movingThresholdForTuple(sportType, subType string) float64 {
	return sport.MovingThresholdForTuple(sportType, subType)
}

// CalcMovingTime berechnet die Bewegungszeit aus den Stream-Datenpunkten.
//
// Algorithmus:
//  1. Iteriere über aufeinanderfolgende Punktpaare.
//  2. Bestimme die Geschwindigkeit für das Intervall:
//     a. Falls sp.SpeedMS gesetzt ist, verwende diesen Wert direkt.
//     b. Andernfalls berechne v = haversine(prev, curr) / dt aus GPS-Koordinaten.
//  3. Zähle das Intervall nur dann als Bewegungszeit, wenn:
//     a. Die Geschwindigkeit >= sportspezifischer Schwellwert ist, UND
//     b. Die Zeitlücke zwischen den Punkten <= maxGapSeconds beträgt.
//
// Zeitlücken > 5 Minuten gelten als Pause (GPS-Ausfall, Tunnel, echte Pause)
// und werden nicht gezählt, unabhängig von der berechneten Geschwindigkeit.
//
// Gibt 0 zurück, wenn weniger als 2 auswertbare Punkte vorhanden sind.
func CalcMovingTime(streams []model.StreamPoint, sportType string) int {
	return CalcMovingTimeForTuple(streams, sportType, "")
}

// CalcMovingTimeForTuple berechnet die Bewegungszeit aus den Stream-Datenpunkten
// und berücksichtigt sportartspezifische Subtyp-Schwellwerte.
func CalcMovingTimeForTuple(streams []model.StreamPoint, sportType, subType string) int {
	if len(streams) < 2 {
		return 0
	}

	threshold := movingThresholdForTuple(sportType, subType)
	var movingSeconds float64

	// Find the first valid point (non-zero timestamp).
	startIdx := 0
	for startIdx < len(streams) && streams[startIdx].Time.IsZero() {
		startIdx++
	}
	if startIdx >= len(streams)-1 {
		return 0
	}

	prev := streams[startIdx]

	for i := startIdx + 1; i < len(streams); i++ {
		curr := streams[i]
		if curr.Time.IsZero() {
			continue
		}

		dt := curr.Time.Sub(prev.Time).Seconds()
		if dt <= 0 {
			// Same timestamp or backwards — skip.
			prev = curr
			continue
		}

		// Large gap: treat as pause, do not accumulate.
		if dt > maxGapSeconds {
			prev = curr
			continue
		}

		// Determine speed for this interval.
		speed := speedForInterval(prev, curr, dt)

		if speed >= threshold {
			movingSeconds += dt
		}

		prev = curr
	}

	return int(math.Round(movingSeconds))
}

// StreamMovingTime returns the stream-derived moving time for the given sport
// tuple of a track whose speed is derived from its positions (GPX). Callers
// must pass the sport tuple the activity is stored with: importers that
// replace the parsed sport afterwards have to call this again with the final
// tuple.
//
// With positions, movement is decided over displacement rather than over
// consecutive fixes (see positionMovingTime), so standstill position noise does
// not count. Without positions the speed values decide. fallback is returned
// only when the streams carry neither speed nor positions and cannot tell
// moving from standing; with data, 0 is a valid result.
func StreamMovingTime(streams []model.StreamPoint, sportType, subType string, fallback int) int {
	switch {
	case HasGPSData(streams):
		return positionMovingTime(streams, sportType, subType)
	case HasSpeedData(streams):
		return CalcMovingTimeForTuple(streams, sportType, subType)
	default:
		return fallback
	}
}

// WindowMovingTime returns the moving time of a part of a recording from the
// points inside it: StreamMovingTime for the sport tuple. Points without speed
// and positions cannot tell movement from rest: the recorded time without long
// gaps stands in, or timerS, the device timer of the part, when it is known. A
// device timer otherwise covers the whole recording and does not bound a part.
func WindowMovingTime(points []model.StreamPoint, sportType, subType string, elapsedS int, timerS *int) int {
	fallback := CalcRecordingTime(points)
	if timerS != nil {
		fallback = *timerS
	}
	return min(StreamMovingTime(points, sportType, subType, fallback), elapsedS)
}

// DeviceBoundedMovingTime returns the moving time of a file whose device
// records a timer time (FIT session timer, TCX lap time). The timer is
// authoritative: it already excludes the pauses the device detected. Stream
// moving time for the sport tuple only refines it downwards, for stops the
// device did not pause for (red lights, waiting at a summit). Streams without
// speed or positions, or without any interval above the sport's threshold,
// keep the timer. The result never exceeds elapsedS when that is known.
func DeviceBoundedMovingTime(streams []model.StreamPoint, sportType, subType string, deviceMovingS, elapsedS int) int {
	moving := deviceMovingS
	if HasSpeedData(streams) || HasGPSData(streams) {
		if streamMoving := CalcMovingTimeForTuple(streams, sportType, subType); streamMoving > 0 {
			moving = MinMovingTime(moving, streamMoving)
		}
	}
	if elapsedS > 0 && moving > elapsedS {
		moving = elapsedS
	}
	return moving
}

// MovingTimeBound keeps the GPX recording-time fallback separate from
// the stored device timer. The track may contain long gaps.
func MovingTimeBound(data *model.ActivityData) int {
	if data.FileFormat == "gpx" {
		return min(data.ElapsedTimeS, CalcRecordingTime(data.Streams))
	}
	return data.ElapsedTimeS
}

// RecomputeMovingTimeForSport recomputes data.MovingTimeS with the sport
// tuple the activity is stored with, using the rule of the file's format:
// StreamMovingTime for GPX, DeviceBoundedMovingTime for FIT and TCX, and
// WindowMovingTime for a part of a recording (data.Partial). The
// parsers apply the same rule with the parsed sport, so callers that replace
// the parsed sport afterwards (a platform sport on import, a kept or manual
// sport on reprocess) call this with the final tuple. With the parsed tuple
// the result equals the parse result. Data without the needed inputs (GPX
// with fewer than two stream points, FIT or TCX without a device timer) keeps
// its moving time.
func RecomputeMovingTimeForSport(data *model.ActivityData, sportType, subType string) {
	if data == nil {
		return
	}
	if data.Partial {
		if points := data.ShownStreams(); len(points) >= 2 {
			data.MovingTimeS = WindowMovingTime(points, sportType, subType, data.ElapsedTimeS, data.TimerTimeS)
			data.TotalsOrigins.MovingTime = model.OriginEdited
		}
		return
	}
	if m := data.ExportedMovingTimeS; m != nil && *m >= 0 && *m <= data.ElapsedTimeS {
		data.MovingTimeS = *m
		data.TotalsOrigins.MovingTime = model.OriginParserDerived
		data.TotalsOrigins.MovingTimeIsElapsedFallback = false
		return
	}
	switch data.FileFormat {
	case "gpx":
		if len(data.Streams) >= 2 {
			data.MovingTimeS = min(data.ElapsedTimeS, StreamMovingTime(data.Streams, sportType, subType, MovingTimeBound(data)))
			data.TotalsOrigins.MovingTime = model.OriginParserDerived
		}
	case "fit", "tcx":
		if data.DeviceMovingTimeS > 0 || data.FileFormat == "tcx" && len(data.Laps) > 0 {
			if data.FileFormat == "tcx" && len(data.Laps) > 0 {
				data.MovingTimeS = tcxMovingTime(data, sportType, subType)
			} else {
				data.MovingTimeS = DeviceBoundedMovingTime(data.Streams, sportType, subType, data.DeviceMovingTimeS, MovingTimeBound(data))
			}
			SetDeviceMovingTimeOrigin(data)
		}
	}
}

// A sampled lap can refine its own moving time. It cannot constrain the
// moving time of another lap for which only a summary was recorded.
func tcxMovingTime(data *model.ActivityData, sportType, subType string) int {
	var moving float64
	points := data.Streams
	for _, lap := range data.Laps {
		for len(points) > 0 && points[0].Time.Before(lap.StartTime) {
			points = points[1:]
		}
		n := 0
		for n < len(points) && !points[n].Time.After(lap.EndTime) {
			n++
		}
		seconds := lap.TotalTimerTimeS
		if !lap.HasTimer && lap.TotalMovingTimeS > 0 {
			moving += lap.TotalMovingTimeS
			continue
		}
		if n >= 2 {
			track := points[:n]
			if covered := CalcRecordingTime(track); covered > 0 {
				seconds = min(seconds, float64(covered))
			}
			if refined := CalcMovingTimeForTuple(track, sportType, subType); refined > 0 {
				if !lap.HasTimer {
					seconds = float64(refined)
				} else {
					seconds = min(seconds, float64(refined))
				}
			}
			// A sample at the boundary can also open the next lap.
			points = points[n-1:]
		}
		moving += seconds
	}
	return min(data.ElapsedTimeS, int(math.Round(moving)))
}

// SetDeviceMovingTimeOrigin records where data.MovingTimeS of a file with a
// device timer comes from: stream_min when the stream refinement lowered it
// below both the timer and the moving time bound, device_session otherwise (the
// timer itself, or the timer capped at the bound). Call it right after
// DeviceBoundedMovingTime. Without a device timer the moving time is not
// device-derived and the origin is parser_derived.
func SetDeviceMovingTimeOrigin(data *model.ActivityData) {
	bound := MovingTimeBound(data)
	switch {
	case data.DeviceMovingTimeS <= 0:
		data.TotalsOrigins.MovingTime = model.OriginParserDerived
	case data.MovingTimeS < data.DeviceMovingTimeS && (bound <= 0 || data.MovingTimeS < bound):
		data.TotalsOrigins.MovingTime = model.OriginStreamMin
	default:
		data.TotalsOrigins.MovingTime = model.OriginDeviceSession
	}
}

// stationaryRadiusM is how far a track must get from its last anchor position
// before the time since then can count as movement. A receiver reports a
// standing position with a few metres of noise (about 2-4 m per fix), which
// between consecutive 1 Hz fixes reads as several m/s, above every moving
// threshold.
const stationaryRadiusM = 10.0

// positionMovingTime computes moving time from positions with a minimum
// displacement: starting at an anchor fix, the track is followed until a fix
// lies at least stationaryRadiusM away; the time since the anchor counts as
// moving when that displacement over that time reaches the sport's moving
// threshold, and the fix becomes the next anchor. Noise around a stop stays
// within the radius and never counts; slow but steady movement leaves the
// radius and counts. Fixes more than maxGapSeconds apart are a pause, as in
// CalcMovingTimeForTuple. At most stationaryRadiusM of travel at each start
// and end of movement is not counted.
//
// Sports with a zero moving threshold count every interval by definition, so
// they keep CalcMovingTimeForTuple.
func positionMovingTime(streams []model.StreamPoint, sportType, subType string) int {
	threshold := movingThresholdForTuple(sportType, subType)
	if threshold <= 0 {
		return CalcMovingTimeForTuple(streams, sportType, subType)
	}

	var anchor, prev *model.StreamPoint
	var moving float64
	for i := range streams {
		p := &streams[i]
		if p.Time.IsZero() || p.Lat == nil || p.Lng == nil {
			continue
		}
		if anchor == nil {
			anchor, prev = p, p
			continue
		}
		dt := p.Time.Sub(prev.Time).Seconds()
		if dt <= 0 {
			continue
		}
		prev = p
		if dt > maxGapSeconds {
			anchor = p
			continue
		}
		d := geo.DistanceHaversine(*anchor.Lat, *anchor.Lng, *p.Lat, *p.Lng)
		if d < stationaryRadiusM {
			continue
		}
		if span := p.Time.Sub(anchor.Time).Seconds(); d/span >= threshold {
			moving += math.Round(span)
		}
		anchor = p
	}
	return int(moving)
}

// speedForInterval returns the speed in m/s for the interval between prev and
// curr. It prefers the recorded SpeedMS of the current point (device-measured,
// e.g. from a speed sensor or Doppler GPS). If that is unavailable but both
// points carry GPS coordinates, Haversine displacement divided by dt is used.
// If neither is available, 0 is returned (interval treated as stationary).
func speedForInterval(prev, curr model.StreamPoint, dt float64) float64 {
	// Prefer device-recorded speed at the current point.
	if curr.SpeedMS != nil && *curr.SpeedMS >= 0 {
		return *curr.SpeedMS
	}
	// Fall back to previous point's speed if current is missing.
	if prev.SpeedMS != nil && *prev.SpeedMS >= 0 {
		return *prev.SpeedMS
	}

	// Compute from GPS coordinates if available.
	if prev.Lat != nil && prev.Lng != nil && curr.Lat != nil && curr.Lng != nil {
		dist := geo.DistanceHaversine(*prev.Lat, *prev.Lng, *curr.Lat, *curr.Lng)
		return dist / dt
	}

	// No speed information available — caller treats as 0.
	return 0.0
}

// HasSpeedData reports whether any stream point carries a measured speed value.
// Used by callers to decide whether to prefer CalcMovingTime over device data.
func HasSpeedData(streams []model.StreamPoint) bool {
	for i := range streams {
		if streams[i].SpeedMS != nil {
			return true
		}
	}
	return false
}

// HasGPSData reports whether any stream point carries GPS coordinates.
func HasGPSData(streams []model.StreamPoint) bool {
	for i := range streams {
		if streams[i].Lat != nil && streams[i].Lng != nil {
			return true
		}
	}
	return false
}

// MinMovingTime returns the smaller of two durations — used to cap the
// stream-derived value against the device-recorded timer time when the device
// value is clearly an upper bound (FIT TotalTimerTime already excludes pauses
// that the device itself detected).
func MinMovingTime(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ExtendedMovingTime measures a continuation for which a session summary
// only describes the first part. Distance counters can supply missing speed
// without changing the source measurements.
func ExtendedMovingTime(points []model.StreamPoint, sportType, subType string, start, end time.Time) int {
	threshold := movingThresholdForTuple(sportType, subType)
	var moving float64
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		dt := b.Time.Sub(a.Time).Seconds()
		if dt <= 0 || dt > maxGapSeconds || a.Time.Before(start) || b.Time.After(end) {
			continue
		}
		speed := speedForInterval(a, b, dt)
		if a.SpeedMS == nil && b.SpeedMS == nil && a.DistanceM != nil && b.DistanceM != nil {
			speed = (*b.DistanceM - *a.DistanceM) / dt
		}
		if speed >= threshold {
			moving += dt
		}
	}
	return int(math.Round(moving))
}
