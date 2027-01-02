package enrichment

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding/geocodingtest"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// zoneGeoActivity is an activity in the open ocean whose recording runs along
// a parallel from 130° W to 129.98° W, one point per second and 0.001° (about
// 75 m).
type zoneGeoActivity struct {
	t      *testing.T
	owner  *pgxpool.Pool
	db     *database.DB
	ctx    context.Context
	userID string
	id     string
	lat    float64
	start  time.Time
}

const (
	zoneGeoWest = -130.0
	zoneGeoEast = -129.98
)

func newZoneGeoActivity(t *testing.T, owner *pgxpool.Pool, lat float64, observers ...pgx.QueryTracer) *zoneGeoActivity {
	t.Helper()
	userID := retractTestUser(t, owner)
	pool, accounts := strict.Open(t, observers...)
	a := &zoneGeoActivity{
		t: t, owner: owner, db: &database.DB{Pool: pool, Accounts: accounts},
		ctx: dbaccount.As(t.Context(), userID), userID: userID, lat: lat,
		start: time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC),
	}
	a.exec(`INSERT INTO user_enrichment_settings (user_id, geocode_fallback_provider) VALUES ($1, 'photon')`, userID)
	a.id = uuid.NewString()
	a.exec(`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash, has_gps, start_location, end_location)
		VALUES ($1, $2, 'cycling', $3, $3::timestamptz + interval '20 seconds', $7, true,
		        ST_SetSRID(ST_MakePoint($4, $6), 4326), ST_SetSRID(ST_MakePoint($5, $6), 4326))`,
		a.id, userID, a.start, zoneGeoWest, zoneGeoEast, lat, uuid.NewString())
	return a
}

func (a *zoneGeoActivity) exec(sql string, args ...any) {
	a.t.Helper()
	if _, err := a.owner.Exec(context.Background(), sql, args...); err != nil {
		a.t.Fatal(err)
	}
}

// storeTrack stores the whole recording, or one with other longitudes.
func (a *zoneGeoActivity) storeTrack(lngs ...float64) {
	a.t.Helper()
	if lngs == nil {
		for i := range 21 {
			lngs = append(lngs, zoneGeoWest+float64(i)*0.001)
		}
	}
	var points []model.TrackPoint
	for _, lng := range lngs {
		points = append(points, model.TrackPoint{Lat: a.lat, Lng: lng})
	}
	if err := a.db.InsertTrack(a.ctx, a.id, points); err != nil {
		a.t.Fatal(err)
	}
}

func (a *zoneGeoActivity) circle(lng float64, radiusM int, active bool) {
	a.t.Helper()
	a.exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), $4, $5)`, a.userID, lng, a.lat, radiusM, active)
}

// refresh looks the places of the activity up as an import does and returns
// the stored start and end.
func (a *zoneGeoActivity) refresh() (start, end database.CountryBoundary) {
	a.t.Helper()
	data := &model.ActivityData{HasGPS: true}
	if err := a.owner.QueryRow(a.t.Context(), `SELECT ST_Y(start_location::geometry), ST_X(start_location::geometry),
		ST_Y(end_location::geometry), ST_X(end_location::geometry) FROM activities WHERE id = $1`, a.id).
		Scan(&data.StartLat, &data.StartLng, &data.EndLat, &data.EndLng); err != nil {
		a.t.Fatal(err)
	}
	if err := RefreshImportLocations(a.ctx, a.db, a.userID, a.id, data, nil); err != nil {
		a.t.Fatalf("the import fails: %v", err)
	}
	if err := a.owner.QueryRow(a.t.Context(), `SELECT COALESCE(start_city, ''), COALESCE(start_country_code, ''),
		COALESCE(end_city, ''), COALESCE(end_country_code, '') FROM activities WHERE id = $1`, a.id).
		Scan(&start.Name, &start.Code, &end.Name, &end.Code); err != nil {
		a.t.Fatal(err)
	}
	return start, end
}

// The external service learns only the ends of the track that others may see.
func TestExternalPlaceNamesStayOutsidePrivacyZones(t *testing.T) {
	owner := testdb.Open(t)
	service := geocodingtest.Use(t, owner)

	for i, tc := range []struct {
		name  string
		setup func(*zoneGeoActivity)
		// The longitudes asked about, "" for no request.
		start, end string
	}{
		{"no zone", func(a *zoneGeoActivity) { a.storeTrack() }, "-130.000", "-129.980"},
		{"start in a zone", func(a *zoneGeoActivity) {
			a.circle(zoneGeoWest, 200, true)
			a.storeTrack()
		}, "-129.997", "-129.980"},
		{"end in a zone", func(a *zoneGeoActivity) {
			a.circle(zoneGeoEast, 200, true)
			a.storeTrack()
		}, "-130.000", "-129.983"},
		{"both ends outside", func(a *zoneGeoActivity) {
			a.circle(-129.99, 200, true)
			a.storeTrack()
		}, "-130.000", "-129.980"},
		{"whole track in a zone", func(a *zoneGeoActivity) {
			a.circle(-129.99, 5000, true)
			a.storeTrack()
		}, "", ""},
		{"leaving and entering zones", func(a *zoneGeoActivity) {
			a.circle(zoneGeoWest, 200, true)
			a.circle(-129.99, 100, true)
			a.circle(zoneGeoEast, 200, true)
			a.storeTrack()
		}, "-129.997", "-129.983"},
		{"inactive zone", func(a *zoneGeoActivity) {
			a.circle(-129.99, 5000, false)
			a.storeTrack()
		}, "-130.000", "-129.980"},
		{"polygon zone", func(a *zoneGeoActivity) {
			a.exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active, polygon)
				VALUES ($1, 'Zone', 'polygon', ST_SetSRID(ST_MakePoint(-130.002, $2), 4326), 100, true,
				        ST_MakeEnvelope(-130.005, $2 - 0.01, -129.9954, $2 + 0.01, 4326))`, a.userID, a.lat)
			a.storeTrack()
		}, "-129.995", "-129.980"},
		{"zone newer than the stored mask", func(a *zoneGeoActivity) {
			a.storeTrack()
			a.circle(zoneGeoWest, 200, true)
			var masked bool
			if err := a.owner.QueryRow(a.t.Context(), `SELECT track_public IS NOT NULL FROM activity_tracks WHERE activity_id = $1`, a.id).Scan(&masked); err != nil || masked {
				a.t.Fatalf("the stored mask knows the zone already: %v, %v", masked, err)
			}
		}, "-129.997", "-129.980"},
		// The position on the edge of such a zone is rounded back into it.
		{"smallest zone of the editor", func(a *zoneGeoActivity) {
			a.circle(zoneGeoWest, 100, true)
			a.circle(zoneGeoEast, 100, true)
			a.storeTrack()
		}, "-129.998", "-129.982"},
		// The second and the last but one position lie about 30 m from the
		// centre of a zone and are rounded onto it.
		{"positions rounded into a small zone", func(a *zoneGeoActivity) {
			a.circle(zoneGeoWest, 25, true)
			a.circle(zoneGeoEast, 25, true)
			a.storeTrack(zoneGeoWest, -129.9996, -129.998, -129.99, -129.982, -129.9804, zoneGeoEast)
		}, "-129.998", "-129.982"},
		{"all positions rounded into a zone", func(a *zoneGeoActivity) {
			a.circle(zoneGeoWest, 25, true)
			a.storeTrack(-130.0004, -129.9996)
		}, "", ""},
		{"recording gaps across the edges", func(a *zoneGeoActivity) {
			a.circle(zoneGeoWest, 200, true)
			a.circle(zoneGeoEast, 200, true)
			a.storeTrack(zoneGeoWest, -129.999, -129.992, -129.988, -129.981, zoneGeoEast)
		}, "-129.992", "-129.988"},
		{"no stored track", func(a *zoneGeoActivity) { a.circle(zoneGeoWest, 200, true) }, "", "-129.980"},
		{"trimmed recording", func(a *zoneGeoActivity) {
			// The activity shows the recording from 129.991° W on, where a zone
			// covers it; the cut-off part before the zone must not stand in.
			a.circle(-129.99, 200, true)
			a.exec(`INSERT INTO activity_streams (activity_id, time, lat, lng)
				SELECT $1, $2::timestamptz + i * interval '1 second', $3, -130 + i * 0.001 FROM generate_series(0, 20) i`, a.id, a.start, a.lat)
			a.storeTrack()
			a.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
				VALUES ($1, $2, 'trim', jsonb_build_object('trim_start', $3::text, 'trim_end', $4::text))`, a.id, a.userID,
				a.start.Add(9*time.Second).Format(time.RFC3339), a.start.Add(20*time.Second).Format(time.RFC3339))
			if err := a.db.RebuildShownTrack(a.ctx, a.id, a.userID); err != nil {
				a.t.Fatal(err)
			}
		}, "-129.987", "-129.980"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A parallel of its own keeps the cache out of the other cases.
			a := newZoneGeoActivity(t, owner, -47.5-float64(i)*0.05)
			tc.setup(a)
			start, end := a.refresh()

			var want []string
			wantCity := map[bool]string{true: geocodingtest.City}
			for _, lng := range []string{tc.start, tc.end} {
				if lng != "" {
					want = append(want, fmt.Sprintf("%.3f %s", a.lat, lng))
				}
			}
			if got := service.Asked(); !slices.Equal(got, want) {
				t.Errorf("the service was asked about %q, want %q", got, want)
			}
			if start.Name != wantCity[tc.start != ""] || end.Name != wantCity[tc.end != ""] {
				t.Errorf("places %q and %q", start.Name, end.Name)
			}
		})
	}
}

// The own map data is asked about the real ends, whatever a zone hides. Only
// what it does not know comes from the position outside.
func TestLocalPlaceNamesKeepTheRealPosition(t *testing.T) {
	owner := testdb.Open(t)
	service := geocodingtest.Use(t, owner)
	removeAreas := func() {
		if _, err := owner.Exec(context.Background(), `DELETE FROM osm_boundaries WHERE osm_id IN (-1200901, -1200902)`); err != nil {
			t.Error(err)
		}
	}
	removeAreas()
	t.Cleanup(removeAreas)
	resetOsmBoundariesCache()
	t.Cleanup(resetOsmBoundariesCache)
	// The zone covers the start, the town only the end. The service answers with
	// the country XO.
	if _, err := owner.Exec(t.Context(), `
		INSERT INTO osm_boundaries (osm_id, name, admin_level, boundary_type, country_code, geom) VALUES
			(-1200901, 'Own Country', 2, 'administrative', 'XW', ST_Multi(ST_MakeEnvelope(-130.5, -46.5, -129.5, -46, 4326))),
			(-1200902, 'Own Town', 8, 'administrative', NULL, ST_Multi(ST_MakeEnvelope(-129.985, -46.5, -129.5, -46, 4326)))`); err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct{ name, code, city string }{
		{"outside position completes the city", "XO", geocodingtest.City},
		{"outside position in another country", "XW", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := owner.Exec(t.Context(), `UPDATE osm_boundaries SET country_code = $1 WHERE osm_id = -1200901`, tc.code); err != nil {
				t.Fatal(err)
			}
			a := newZoneGeoActivity(t, owner, -46.1-float64(i)*0.05)
			a.circle(zoneGeoWest, 200, true)
			a.storeTrack()
			start, end := a.refresh()
			if got, want := service.Asked(), []string{fmt.Sprintf("%.3f -129.997", a.lat)}; !slices.Equal(got, want) {
				t.Errorf("the service was asked about %q, want %q: the own data knows the end", got, want)
			}
			if start.Name != tc.city || start.Code != tc.code {
				t.Errorf("start %+v, want city %q in %s", start, tc.city, tc.code)
			}
			if end.Name != "Own Town" || end.Code != tc.code {
				t.Errorf("end %+v, want the own data", end)
			}
		})
	}

	t.Run("unreadable zones", func(t *testing.T) {
		a := newZoneGeoActivity(t, owner, -46.2, testdb.FailQueries("skadia_privacy_zones_geom"))
		a.exec(`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
			SELECT $1, g, g, ST_Envelope(ST_Expand(g, 0.0000001)), 2
			FROM (SELECT ST_SetSRID(ST_MakeLine(ST_MakePoint(-130, $2), ST_MakePoint(-129.98, $2)), 4326) AS g) s`, a.id, a.lat)
		start, end := a.refresh()
		if got := service.Asked(); len(got) != 0 {
			t.Errorf("the service was asked about %q without knowing the zones", got)
		}
		if start.Name != "" || start.Code != "XW" || end.Name != "Own Town" {
			t.Errorf("start %+v, end %+v, want the own data", start, end)
		}
	})
}

// A connection that may not see the zones of a user must not find "no zone".
func TestExternalPlaceNamesNeedTheAccountOfTheZones(t *testing.T) {
	owner := testdb.Open(t)
	service := geocodingtest.Use(t, owner)
	a := newZoneGeoActivity(t, owner, -45.5)
	a.circle(zoneGeoWest, 200, true)
	a.storeTrack()
	settings, err := a.db.GetEnrichmentSettings(a.ctx, a.userID)
	if err != nil {
		t.Fatal(err)
	}
	other := dbaccount.As(t.Context(), retractTestUser(t, owner))
	for _, spot := range []Spot{{Lat: a.lat, Lng: zoneGeoWest, ActivityID: a.id}, {Lat: a.lat, Lng: zoneGeoWest}} {
		if got, err := ReverseGeocodeWithSettings(other, a.db, a.userID, settings, spot); got != nil || err != nil {
			t.Errorf("%+v: %+v, %v", spot, got, err)
		}
	}
	if got := service.Asked(); len(got) != 0 {
		t.Errorf("the service was asked about %q", got)
	}
}

// Without a zone the position is sent rounded to three decimals, halves away
// from zero.
func TestExternalPlaceNamesRoundThePosition(t *testing.T) {
	owner := testdb.Open(t)
	service := geocodingtest.Use(t, owner)
	a := newZoneGeoActivity(t, owner, -45.6)
	for spot, want := range map[Spot]string{
		{Lat: 1.26891234, Lng: 2.3931112}: "1.269 2.393",
		{Lat: 1.0625, Lng: -0.0005001}:    "1.063 -0.001",
		{Lat: -1.0625, Lng: -2.3934999}:   "-1.063 -2.393",
	} {
		_, err := ReverseGeocode(a.ctx, a.db, a.userID, spot)
		if got := service.Asked(); err != nil || !slices.Equal(got, []string{want}) {
			t.Errorf("%+v: the service was asked about %q, want %q (%v)", spot, got, want, err)
		}
	}
}
