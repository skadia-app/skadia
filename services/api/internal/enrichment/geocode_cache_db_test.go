package enrichment

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// cannedProvider answers every request with city, "" for no place.
type cannedProvider struct {
	geocoding.Provider
	city  string
	calls int
}

func (g *cannedProvider) Reverse(context.Context, geocoding.OutsidePosition, string) (*geocoding.Result, error) {
	g.calls++
	if g.city == "" {
		return nil, nil
	}
	return &geocoding.Result{City: g.city}, nil
}

// All users share the cache, so an answer may only be found again by somebody
// who uses the same service.
func TestReverseGeocodeCacheKeepsServicesApart(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	const lat, lng = 12.345, 67.891
	clearCache := func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM reverse_geocode_cache WHERE lat_key = 12345 AND lng_key = 67891`); err != nil {
			t.Error(err)
		}
	}
	clearCache()
	t.Cleanup(clearCache)
	worker, _ := strict.Open(t)
	user := retractTestUser(t, db.Pool)
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO user_enrichment_settings (user_id) VALUES ($1)`, user); err != nil {
		t.Fatal(err)
	}
	at, err := geocoding.OutsideZones(dbaccount.As(t.Context(), user), worker, user, Spot{Lat: lat, Lng: lng})
	if err != nil {
		t.Fatal(err)
	}

	own, padded, other, blank := "https://geo.example/reverse?key=secret", " https://geo.example/reverse?key=secret ", "https://other.example/reverse", "  "
	for _, step := range []struct {
		name     string
		provider string
		endpoint *string
		answer   string
		want     string
		calls    int
	}{
		{"own endpoint", geocoding.ProviderPhoton, &own, "Own Town", "Own Town", 1},
		{"own endpoint again", geocoding.ProviderPhoton, &padded, "Changed", "Own Town", 0},
		{"another endpoint without a place", geocoding.ProviderPhoton, &other, "", "", 1},
		{"another endpoint again", geocoding.ProviderPhoton, &other, "Changed", "", 0},
		{"public service", geocoding.ProviderPhoton, nil, "Public Town", "Public Town", 1},
		{"blank endpoint is the public service", geocoding.ProviderPhoton, &blank, "Changed", "Public Town", 0},
		{"own endpoint after the public service", geocoding.ProviderPhoton, &own, "Changed", "Own Town", 0},
		{"own endpoint of another kind", geocoding.ProviderNominatim, &own, "Third Town", "Third Town", 1},
		{"public service of another kind", geocoding.ProviderNominatim, nil, "Fourth Town", "Fourth Town", 1},
	} {
		built, err := buildProvider(&model.EnrichmentSettings{GeocodeFallbackProvider: step.provider, GeocodeFallbackURL: step.endpoint})
		if err != nil {
			t.Fatal(err)
		}
		provider := &cannedProvider{Provider: built, city: step.answer}
		got := geocoding.NewCache(worker).Reverse(t.Context(), provider, at)
		if city := cityOf(got); city != step.want || provider.calls != step.calls {
			t.Errorf("%s: city %q after %d requests, want %q after %d", step.name, city, provider.calls, step.want, step.calls)
		}
	}
	var readable int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM reverse_geocode_cache WHERE endpoint LIKE '%example%'`).Scan(&readable); err != nil || readable != 0 {
		t.Errorf("%d rows contain an address (%v)", readable, err)
	}
}

func cityOf(r *geocoding.Result) string {
	if r == nil {
		return ""
	}
	return r.City
}
