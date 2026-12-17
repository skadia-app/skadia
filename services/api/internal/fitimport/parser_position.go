package fitimport

import (
	"math"
	"time"

	"github.com/muktihari/fit/kit/semicircles"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func applyActivityPosition(data *model.ActivityData, session *mesgdef.Session) {
	// Start position from Session (fallback if no trackpoints)
	if session.StartPositionLat != basetype.Sint32Invalid &&
		session.StartPositionLong != basetype.Sint32Invalid {
		data.StartLat = semicircles.ToDegrees(session.StartPositionLat)
		data.StartLng = semicircles.ToDegrees(session.StartPositionLong)
	}

	// GPS info
	data.HasGPS = len(data.TrackPoints) >= 2
	if data.HasGPS {
		data.StartLat = data.TrackPoints[0].Lat
		data.StartLng = data.TrackPoints[0].Lng
		last := data.TrackPoints[len(data.TrackPoints)-1]
		data.EndLat = last.Lat
		data.EndLng = last.Lng
	}

	// Fallback: compute max/min elevation from stream data when session summary
	// doesn't provide them (common with some Garmin firmware versions).
	if data.MaxElevationM == 0 || data.MinElevationM == 0 {
		var maxAlt, minAlt float64
		minAlt = math.MaxFloat64
		maxAlt = -math.MaxFloat64
		altCount := 0
		for _, sp := range data.Streams {
			if sp.AltitudeM != nil {
				alt := *sp.AltitudeM
				if alt > maxAlt {
					maxAlt = alt
				}
				if alt < minAlt {
					minAlt = alt
				}
				altCount++
			}
		}
		if altCount > 0 {
			if data.MaxElevationM == 0 {
				data.MaxElevationM = maxAlt
			}
			if data.MinElevationM == 0 {
				data.MinElevationM = minAlt
			}
		}
	}
}

func applySessionPositionFallback(data *model.ActivityData, session *mesgdef.Session) {
	// === FIT SDK — Session GPS accuracy and end position fallback ===
	if session.GpsAccuracy != basetype.Uint8Invalid {
		data.GpsAccuracyM = int(session.GpsAccuracy)
	}
	// End position fallback from session (used when no trackpoints available)
	if session.EndPositionLat != basetype.Sint32Invalid &&
		session.EndPositionLong != basetype.Sint32Invalid {
		if data.EndLat == 0 && data.EndLng == 0 {
			data.EndLat = semicircles.ToDegrees(session.EndPositionLat)
			data.EndLng = semicircles.ToDegrees(session.EndPositionLong)
		}
	}
}

func applySessionBounds(data *model.ActivityData, session *mesgdef.Session) {
	// Bounding box (semicircles → degrees)
	if session.NecLat != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.NecLat)
		data.NecLat = &v
	}
	if session.NecLong != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.NecLong)
		data.NecLng = &v
	}
	if session.SwcLat != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.SwcLat)
		data.SwcLat = &v
	}
	if session.SwcLong != basetype.Sint32Invalid {
		v := semicircles.ToDegrees(session.SwcLong)
		data.SwcLng = &v
	}
}

// assignHeadingToStreams assigns GPS heading values from gps_metadata messages to
// stream points by nearest timestamp. A heading is only assigned when the closest
// gps_metadata point is within 2 seconds of the stream point's timestamp.
func assignHeadingToStreams(streams []model.StreamPoint, headings []gpsHeadingPoint) {
	// headings is assumed to be in chronological order (same as messages in FIT file)
	hi := 0
	for i := range streams {
		// Advance heading index to the closest point in time
		for hi < len(headings)-1 && headings[hi+1].Time.Before(streams[i].Time) {
			hi++
		}
		if hi < len(headings) {
			diff := streams[i].Time.Sub(headings[hi].Time)
			if diff < 0 {
				diff = -diff
			}
			if diff <= 2*time.Second {
				h := float32(headings[hi].Heading)
				streams[i].Heading = &h
			}
		}
	}
}

// gpsHeadingPoint holds a GPS heading extracted from a gps_metadata FIT message.
type gpsHeadingPoint struct {
	Time    time.Time
	Heading float64 // degrees (0–360)
}
