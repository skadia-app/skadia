package tcximport

import (
	"fmt"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func validPointDistance(distance *float64) bool {
	return distance == nil || elevfilter.ValidImportDistance(*distance)
}

// Check raw readings before duplicate timestamps can overwrite them.
func (track tcxTrack) appendStreams(streams []model.StreamPoint) ([]model.StreamPoint, error) {
	for _, pt := range track.Points {
		distance := activityutil.FinitePtr(pt.Distance)
		if !validPointDistance(distance) {
			return nil, fmt.Errorf("invalid TCX trackpoint distance")
		}
		t, err := time.Parse(time.RFC3339Nano, pt.Time)
		if err != nil {
			continue
		}

		sp := model.StreamPoint{Time: t, DistanceM: distance}

		if pt.Position != nil && activityutil.IsValidGPSCoord(pt.Position.Lat, pt.Position.Lon) {
			lat := pt.Position.Lat
			lng := pt.Position.Lon
			sp.Lat = &lat
			sp.Lng = &lng
		}

		sp.AltitudeM = activityutil.FinitePtr(pt.Altitude)

		if pt.HR != nil {
			hr := int16(pt.HR.Value)
			sp.HeartRate = &hr
		}

		if pt.Cadence != nil {
			v := int16(*pt.Cadence)
			sp.Cadence = &v
		}

		if w := pt.Extension.TPX.Watts; w != nil && *w >= 0 && *w <= math.MaxInt16 {
			v := int16(*w)
			sp.PowerW = &v
		}

		sp.SpeedMS = activityutil.FinitePtr(pt.Extension.TPX.Speed)

		streams = append(streams, sp)
	}
	return streams, nil
}

func completeTCXStreams(data *model.ActivityData, streams []model.StreamPoint, maxSpeed, avgSpeed float64) error {
	var trackPoints []model.TrackPoint
	var allElevations, allDistances []float64
	minEle, maxEle := math.MaxFloat64, -math.MaxFloat64
	// Consolidate duplicate timestamps (preserving distinct sub-second points)
	// before computing device maxSpeed, track geometry, and summary stats.
	// Capture device-reported TPX maxSpeed BEFORE FillMissingDistanceAndSpeed
	// so TCX files without TPX speed do not derive inflated maxSpeed from
	// raw unsmoothed distance deltas (especially on sub-second intervals).
	streams = activityutil.ConsolidateParsedStreams(streams, activityutil.ConflictLastNonNil).Points
	for i := range streams {
		if streams[i].SpeedMS != nil && *streams[i].SpeedMS > maxSpeed {
			maxSpeed = *streams[i].SpeedMS
		}
	}
	streams = activityutil.FillMissingDistanceAndSpeed(activityutil.FixDistanceResets(streams))
	for i := range streams {
		sp := &streams[i]
		// Resets and GPS gaps can push otherwise valid readings over the limit.
		if !validPointDistance(sp.DistanceM) {
			return fmt.Errorf("invalid TCX cumulative distance")
		}
		if sp.Lat != nil && sp.Lng != nil {
			trackPoints = append(trackPoints, model.TrackPoint{Lat: *sp.Lat, Lng: *sp.Lng})
		}
		if sp.AltitudeM != nil {
			alt := *sp.AltitudeM
			if sp.DistanceM != nil {
				allElevations = append(allElevations, alt)
				allDistances = append(allDistances, *sp.DistanceM)
			}
			if alt < minEle {
				minEle = alt
			}
			if alt > maxEle {
				maxEle = alt
			}
		}
	}

	data.Streams = streams
	data.MaxSpeedMS = maxSpeed
	if len(allElevations) > 0 {
		elevGain, elevLoss := elevfilter.FilterElevationGainLoss(allElevations, allDistances, avgSpeed)
		data.ElevationGainM = elevGain
		data.ElevationLossM = elevLoss
	}
	if minEle != math.MaxFloat64 {
		data.MinElevationM = minEle
	}
	if maxEle != -math.MaxFloat64 {
		data.MaxElevationM = maxEle
	}

	data.TrackPoints = trackPoints
	data.HasGPS = len(trackPoints) >= 2

	if data.HasGPS {
		data.StartLat = trackPoints[0].Lat
		data.StartLng = trackPoints[0].Lng
		last := trackPoints[len(trackPoints)-1]
		data.EndLat = last.Lat
		data.EndLng = last.Lng
	}

	return nil
}
