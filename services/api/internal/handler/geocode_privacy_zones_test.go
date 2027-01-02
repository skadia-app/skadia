package handler

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding/geocodingtest"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// newZoneGeoFixture has a user with the external place service switched on and
// a zone of 200 m around 45° S 131° W, in the open ocean.
func newZoneGeoFixture(t *testing.T) (ruleValueFixture, *geocodingtest.Service) {
	t.Helper()
	f := newRuleValueFixture(t)
	for _, sql := range []string{
		`INSERT INTO user_enrichment_settings (user_id, geocode_fallback_provider) VALUES ($1, 'photon')`,
		`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
			VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(-131, -45), 4326), 200, true)`,
	} {
		if _, err := f.fixture.Exec(t.Context(), sql, f.user); err != nil {
			t.Fatal(err)
		}
	}
	return f, geocodingtest.Use(t, f.fixture)
}

func (f ruleValueFixture) zoneGeoActivity(t *testing.T, startedAt time.Time, hasGPS bool, lngs ...float64) string {
	t.Helper()
	ctx := dbaccount.As(t.Context(), f.user)
	data := &model.ActivityData{
		SportType: "cycling", StartedAt: startedAt, EndedAt: startedAt.Add(time.Hour), ElapsedTimeS: 3600,
		FileHash: fmt.Sprintf("zone-geo-%s-%d", f.user, startedAt.Unix()), HasGPS: hasGPS,
	}
	var points []model.TrackPoint
	for _, lng := range lngs {
		points = append(points, model.TrackPoint{Lat: -45, Lng: lng})
	}
	if hasGPS {
		data.StartLat, data.StartLng = -45, lngs[0]
		data.EndLat, data.EndLng = -45, lngs[len(lngs)-1]
	}
	act, err := f.h.DB.InsertActivity(ctx, f.user, data)
	if err != nil {
		t.Fatal(err)
	}
	if hasGPS {
		if err := f.h.DB.InsertTrack(ctx, act.ID, points); err != nil {
			t.Fatal(err)
		}
	}
	return act.ID
}

// A place set by hand has no track that could stand in for it.
func TestManualPlaceInAPrivacyZoneIsNotSent(t *testing.T) {
	f, service := newZoneGeoFixture(t)
	if _, err := f.fixture.Exec(t.Context(), `INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Small zone', 'circle', ST_SetSRID(ST_MakePoint(-131, -44.5), 4326), 30, true)`, f.user); err != nil {
		t.Fatal(err)
	}
	id := f.zoneGeoActivity(t, time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC), false)
	for _, tc := range []struct {
		body, country string
		asked         []string
	}{
		{`{"location_lat": -45.001, "location_lng": -131.001}`, "", nil},
		{`{"location_lat": -45.01, "location_lng": -131}`, "XO", []string{"-45.010 -131.000"}},
		{`{"location_lat": -45, "location_lng": -131}`, "", nil},
		// About 45 m from the centre, onto which it is rounded.
		{`{"location_lat": -44.5004, "location_lng": -131}`, "", nil},
	} {
		f.request(t, f.h.UpdateActivity, id, tc.body)
		if got := service.Asked(); !slices.Equal(got, tc.asked) {
			t.Errorf("%s: the service was asked about %q, want %q", tc.body, got, tc.asked)
		}
		var country string
		if err := f.fixture.QueryRow(t.Context(), `SELECT COALESCE(location_country_code, '') FROM activities WHERE id = $1`, id).Scan(&country); err != nil || country != tc.country {
			t.Errorf("%s: country %q, want %q (%v)", tc.body, country, tc.country, err)
		}
	}
}

func TestGeocodingBackfillStaysOutsidePrivacyZones(t *testing.T) {
	f, service := newZoneGeoFixture(t)
	day := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	hidden := f.zoneGeoActivity(t, day, true, -131.001, -131, -130.999)
	leaving := f.zoneGeoActivity(t, day.AddDate(0, 0, 1), true, -131, -130.995, -130.98)
	outside := f.zoneGeoActivity(t, day.AddDate(0, 0, 2), true, -130.95, -130.94)

	ctx := dbaccount.As(t.Context(), f.user)
	candidates, err := f.h.DB.ListActivitiesWithoutStartCity(ctx, f.user)
	if err != nil || len(candidates) != 3 {
		t.Fatalf("%d candidates, %v", len(candidates), err)
	}
	jobID, _, err := f.h.DB.InsertBackgroundJobGuarded(ctx, f.user, "geocoding_backfill", nil, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.runGeocodingBackfill(ctx, f.user, jobID, candidates); err != nil {
		t.Fatal(err)
	}
	if got, want := service.Asked(), []string{"-45.000 -130.950", "-45.000 -130.995"}; !slices.Equal(got, want) {
		t.Errorf("the service was asked about %q, want %q", got, want)
	}
	for id, want := range map[string]string{hidden: "", leaving: geocodingtest.City, outside: geocodingtest.City} {
		var city string
		if err := f.fixture.QueryRow(t.Context(), `SELECT COALESCE(start_city, '') FROM activities WHERE id = $1`, id).Scan(&city); err != nil || city != want {
			t.Errorf("city %q, want %q (%v)", city, want, err)
		}
	}
}
