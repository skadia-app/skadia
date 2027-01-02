package enrichment

import (
	"context"
	"errors"
	"math"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func addLocationFields(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, geocoder ReverseGeocoder, fields map[string]any) error {
	var result error
	// Reverse geocoding (PostGIS primary; optional external fallback via user
	// settings — Nominatim or Photon when osm_boundaries has no match).
	// Skip virtual activities: GPS is simulated.
	if hasStartPosition(data) && !data.IsVirtual {
		geo, err := geocoder.Reverse(ctx, db, userID, Spot{Lat: data.StartLat, Lng: data.StartLng, ActivityID: activityID})
		result = errors.Join(result, err)
		if geo != nil && err == nil {
			if geo.City != "" {
				fields["start_city"] = geo.City
			}
			if geo.State != "" {
				fields["start_state"] = geo.State
			}
			if geo.Country != "" {
				fields["start_country"] = geo.Country
			}
			if geo.CountryCode != "" {
				fields["start_country_code"] = geo.CountryCode
			}
		}
	}
	if (data.EndLat != 0 || data.EndLng != 0) && !data.IsVirtual {
		geo, err := geocoder.Reverse(ctx, db, userID, Spot{Lat: data.EndLat, Lng: data.EndLng, ActivityID: activityID, End: true})
		result = errors.Join(result, err)
		if geo != nil && err == nil {
			if geo.City != "" {
				fields["end_city"] = geo.City
			}
			if geo.Country != "" {
				fields["end_country"] = geo.Country
			}
			if geo.CountryCode != "" {
				fields["end_country_code"] = geo.CountryCode
			}
		}
	}

	return result
}

// RefreshImportLocations resolves the endpoints after import rules have
// decided whether the track is virtual. A failed lookup keeps geo blocked.
func RefreshImportLocations(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, deps *Stage1Deps) error {
	fields := map[string]any{"start_city": nil, "start_state": nil, "start_country": nil, "start_country_code": nil, "end_city": nil, "end_country": nil, "end_country_code": nil}
	if data.HasGPS {
		_, geocoder := resolveStage1Deps(deps)
		if err := addLocationFields(ctx, db, userID, activityID, data, geocoder, fields); err != nil {
			return err
		}
	}
	return db.UpdateEnrichmentFields(ctx, activityID, fields)
}

// hasStartPosition reports whether the activity has a start position. Only
// (0, 0) means missing; a point on the equator or the prime meridian has one
// zero coordinate and is valid.
func hasStartPosition(d *model.ActivityData) bool {
	return d.StartLat != 0 || d.StartLng != 0
}

func usableLocation(d *model.ActivityData) bool {
	return !d.IsVirtual && !d.StartedAt.IsZero() && hasStartPosition(d) && math.Abs(d.StartLat) <= 90 && math.Abs(d.StartLng) <= 180
}
