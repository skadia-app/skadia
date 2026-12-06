package fitimport

import (
	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func ExtractTrackPoints(records []*mesgdef.Record) []model.TrackPoint {
	points := make([]model.TrackPoint, 0, len(records))

	for _, rec := range records {
		if rec.PositionLat == int32(invalidSint32) || rec.PositionLong == int32(invalidSint32) {
			continue
		}

		lat := float64(rec.PositionLat) * semicirclesToDegrees
		lng := float64(rec.PositionLong) * semicirclesToDegrees

		if !activityutil.IsValidGPSCoord(lat, lng) {
			continue
		}

		points = append(points, model.TrackPoint{
			Lat: lat,
			Lng: lng,
		})
	}

	return points
}

// TrackToEWKB converts track points to EWKB binary (SRID 4326).
// Returns nil, nil when fewer than 2 points are present.
func TrackToEWKB(points []model.TrackPoint) ([]byte, error) {
	if len(points) < 2 {
		return nil, nil
	}
	ls := geo.LineStringFromLatLng(points, func(p model.TrackPoint) (lat, lng float64) {
		return p.Lat, p.Lng
	})
	return geo.MarshalEWKB(ls, 4326)
}
