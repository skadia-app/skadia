package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

func TestResolveUserLocationOwnerIsolationAndLeakedRefRejected(t *testing.T) {
	pool := testdb.Open(t)
	userA := insertActivityToolUser(t, pool)
	userB := insertActivityToolUser(t, pool)
	insertRouteLocationTag(t, pool, userA, "Synthetic Depot", "standort", 48.10, 11.10)
	insertRouteLocationTag(t, pool, userB, "Synthetic Depot", "standort", 49.10, 12.10)

	deps := accountDeps(t, pool, userA)
	result, err := executeResolveUserLocation(t.Context(), deps, userA, json.RawMessage(`{
		"query": "Synthetic Depot",
		"category": "standort"
	}`))
	if err != nil {
		t.Fatalf("executeResolveUserLocation: %v", err)
	}
	got := result.(map[string]any)
	candidates := got["candidates"].([]map[string]any)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %#v, want exactly the current user's match", candidates)
	}
	if candidates[0]["lat"] != 48.10 || candidates[0]["lng"] != 11.10 {
		t.Fatalf("candidate coordinates = %#v, want user A tag only", candidates[0])
	}

	leakedRef := candidates[0]["ref"].(string)
	foreign := accountDeps(t, pool, userB)
	_, err = executeAnalyzeRoutePoints(reading(t.Context()), foreign, userB, json.RawMessage(`{
		"points": [{"ref": "`+leakedRef+`"}, {"lat": 48.2, "lng": 11.2}],
		"intent": "direct_route"
	}`))
	_, unknown := executeAnalyzeRoutePoints(reading(t.Context()), foreign, userB, json.RawMessage(`{
		"points": [{"ref": "route-ref:unknown"}, {"lat": 48.2, "lng": 11.2}]
	}`))
	if inputError(t, err) != inputError(t, unknown) {
		t.Fatalf("another account's reference answers %v, an unknown one %v", err, unknown)
	}
	// The right may be withdrawn while the reference still lives.
	_, err = loadReadablePlace(t.Context(), deps, leakedRef)
	if !errors.Is(err, errRoutePointRef) {
		t.Fatalf("reference without the right to read saved places: %v", err)
	}
	if _, err := loadReadablePlace(reading(t.Context()), deps, leakedRef); err != nil {
		t.Fatalf("reference with the right: %v", err)
	}
}

func TestResolveUserLocationAmbiguousMissingCoordinatesAndNotFound(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	insertRouteLocationTag(t, pool, userID, "Synthetic Start North", "standort", 48.10, 11.10)
	insertRouteLocationTag(t, pool, userID, "Synthetic Start South", "standort", 48.20, 11.20)
	insertRouteLocationTagWithoutCoords(t, pool, userID, "Synthetic Start Empty", "standort")

	result, err := executeResolveUserLocation(context.Background(), readerDeps(t, &database.DB{Pool: pool}), userID, json.RawMessage(`{
		"query": "Synthetic Start",
		"limit": 10
	}`))
	if err != nil {
		t.Fatalf("executeResolveUserLocation ambiguous: %v", err)
	}
	got := result.(map[string]any)
	if got["ambiguous"] != true {
		t.Fatalf("ambiguous = %#v, want true for two coordinate matches: %#v", got["ambiguous"], got)
	}
	if got["skipped_missing_coordinates"] != 1 {
		t.Fatalf("skipped_missing_coordinates = %#v, want 1", got["skipped_missing_coordinates"])
	}

	none, err := executeResolveUserLocation(context.Background(), readerDeps(t, &database.DB{Pool: pool}), userID, json.RawMessage(`{
		"query": "No Such Synthetic Pin"
	}`))
	if err != nil {
		t.Fatalf("executeResolveUserLocation not found: %v", err)
	}
	noneMap := none.(map[string]any)
	if noneMap["not_found_reason"] == nil || !strings.Contains(noneMap["not_found_reason"].(string), "no matching user location") {
		t.Fatalf("not_found_reason = %#v, want user-location no-result", noneMap["not_found_reason"])
	}
}

func TestGeocodePlaceUsesSharedSearchAndReturnsRouteRefs(t *testing.T) {
	provider := &geocodePlaceForwardProvider{results: []geosearch.Result{{
		Name:   "Synthetic External Place",
		Type:   "place",
		Lat:    48.3,
		Lng:    11.3,
		Source: geosearch.SourceExternal,
	}}}
	deps := &Deps{
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyAllowed,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
	}

	deps, _ = withReferences(deps, "user-a")
	result, err := executeGeocodePlace(context.Background(), deps, "user-a", json.RawMessage(`{
		"query": "Synthetic External Place",
		"sources": "external",
		"limit": 5
	}`))
	if err != nil {
		t.Fatalf("executeGeocodePlace: %v", err)
	}
	got := result.(map[string]any)
	if got["external_status"] != geosearch.ExternalStatusAvailable {
		t.Fatalf("external_status = %#v, want available", got["external_status"])
	}
	if got["status"] != "ok" {
		t.Fatalf("status = %#v, want ok: %#v", got["status"], got)
	}
	if got["next_action"] != "use_candidate_ref_then_check_routing_coverage" {
		t.Fatalf("next_action = %#v, want route ref usage", got["next_action"])
	}
	candidates := got["candidates"].([]map[string]any)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %#v, want one external candidate", candidates)
	}
	if !strings.HasPrefix(candidates[0]["ref"].(string), "route-ref:") {
		t.Fatalf("candidate ref = %#v, want route ref", candidates[0]["ref"])
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.calls)
	}
}

func TestGeocodePlaceExternalDisabledAndRateLimited(t *testing.T) {
	provider := &geocodePlaceForwardProvider{}
	disabled, err := executeGeocodePlace(context.Background(), &Deps{
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyDisabled,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
	}, "user-a", json.RawMessage(`{"query":"Synthetic Place","sources":"external"}`))
	if err != nil {
		t.Fatalf("executeGeocodePlace disabled: %v", err)
	}
	disabledMap := disabled.(map[string]any)
	if disabledMap["external_status"] != geosearch.ExternalStatusDisabled {
		t.Fatalf("external_status = %#v, want disabled", disabledMap["external_status"])
	}
	if disabledMap["status"] != "unavailable" {
		t.Fatalf("status = %#v, want unavailable: %#v", disabledMap["status"], disabledMap)
	}
	if provider.calls != 0 {
		t.Fatalf("provider calls = %d, want 0 while disabled", provider.calls)
	}

	limitedDeps := &Deps{
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyAllowed,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(1, time.Hour, geocodePlaceFixedClock()),
	}
	if _, err := executeGeocodePlace(context.Background(), limitedDeps, "user-a", json.RawMessage(`{"query":"First Synthetic Place","sources":"external"}`)); err != nil {
		t.Fatalf("executeGeocodePlace first allowed: %v", err)
	}
	blocked, err := executeGeocodePlace(context.Background(), limitedDeps, "user-a", json.RawMessage(`{"query":"Second Synthetic Place","sources":"external"}`))
	if err != nil {
		t.Fatalf("executeGeocodePlace rate limited: %v", err)
	}
	blockedMap := blocked.(map[string]any)
	if blockedMap["external_status"] != geosearch.ExternalStatusRateLimited {
		t.Fatalf("external_status = %#v, want rate_limited", blockedMap["external_status"])
	}
	if blockedMap["status"] != "rate_limited" {
		t.Fatalf("status = %#v, want rate_limited: %#v", blockedMap["status"], blockedMap)
	}
	if blockedMap["next_action"] != "report_external_place_search_rate_limit" {
		t.Fatalf("next_action = %#v, want rate-limit report", blockedMap["next_action"])
	}
	rateLimit := blockedMap["rate_limit"].(*geosearch.QuotaState)
	if rateLimit.BlockingReason != "rate_limited" {
		t.Fatalf("rate_limit = %#v, want blocking reason", rateLimit)
	}
}

func insertRouteLocationTag(t *testing.T, pool *pgxpool.Pool, userID, name, category string, lat, lng float64) string {
	t.Helper()
	id := uuid.NewString()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO tags (id, user_id, name, color, text_color, category, lat, lng)
		VALUES ($1, $2, $3, '#6366F1', '#FFFFFF', $4, $5, $6)`,
		id, userID, name, category, lat, lng,
	)
	if err != nil {
		t.Fatalf("insert route location tag: %v", err)
	}
	return id
}

type geocodePlaceForwardProvider struct {
	calls   int
	last    geosearch.SearchOptions
	results []geosearch.Result
}

func (p *geocodePlaceForwardProvider) ForwardSearch(_ context.Context, opts geosearch.SearchOptions) ([]geosearch.Result, error) {
	p.calls++
	p.last = opts
	if p.results != nil {
		return p.results, nil
	}
	return []geosearch.Result{{
		Name:   opts.Query,
		Type:   "place",
		Lat:    48.3,
		Lng:    11.3,
		Source: geosearch.SourceExternal,
	}}, nil
}

func geocodePlaceFixedClock() func() time.Time {
	now := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return now }
}

func insertRouteLocationTagWithoutCoords(t *testing.T, pool *pgxpool.Pool, userID, name, category string) string {
	t.Helper()
	id := uuid.NewString()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO tags (id, user_id, name, color, text_color, category)
		VALUES ($1, $2, $3, '#6366F1', '#FFFFFF', $4)`,
		id, userID, name, category,
	)
	if err != nil {
		t.Fatalf("insert route location tag without coords: %v", err)
	}
	return id
}

// Candidates of the place search keep the order of the search, which ranks
// a far city before a near hamlet of the same name; they are not sorted by
// distance again.
func TestGeocodePlaceKeepsSearchOrder(t *testing.T) {
	far, near := 800000.0, 5000.0
	provider := &geocodePlaceForwardProvider{results: []geosearch.Result{
		{Name: "Synthetic Twin", Type: "place", Subtype: "city", Lat: 55, Lng: 11, DistanceM: &far, Source: geosearch.SourceExternal,
			Area: &geosearch.Area{State: "Synthetic State"}},
		{Name: "Synthetic Twin", Type: "place", Subtype: "hamlet", Lat: 48, Lng: 11, DistanceM: &near, Source: geosearch.SourceExternal},
	}}
	deps := &Deps{
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyAllowed,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
	}
	result, err := executeGeocodePlace(context.Background(), deps, "user-a", json.RawMessage(`{
		"query": "Synthetic Twin",
		"sources": "external",
		"limit": 5
	}`))
	if err != nil {
		t.Fatalf("executeGeocodePlace: %v", err)
	}
	candidates := result.(map[string]any)["candidates"].([]map[string]any)
	if len(candidates) != 2 || candidates[0]["subtype"] != "city" || candidates[1]["subtype"] != "hamlet" {
		t.Fatalf("candidates = %#v, want the city first", candidates)
	}
	if area, _ := candidates[0]["area"].(*geosearch.Area); area == nil || area.State != "Synthetic State" {
		t.Fatalf("candidate area = %#v, want the area of the result", candidates[0]["area"])
	}
}

// One shown match does not prove that there is only one, the point of a
// street is no way in, and the reference point reaches the source.
func TestGeocodePlacePassesTheReferenceOnAndMarksStreets(t *testing.T) {
	provider := &geocodePlaceForwardProvider{results: []geosearch.Result{{Name: "Synthetic Lane", Type: "street", Lat: 48.3, Lng: 11.3, Source: geosearch.SourceExternal}}}
	deps := &Deps{
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyAllowed,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
	}
	deps, refs := withReferences(deps, "user-a", routeResolverRef{Kind: "place", GeometryKind: geosearch.GeometryPoint, Lat: 0, Lng: 7})
	near := refs[0]
	result, err := executeGeocodePlace(t.Context(), deps, "user-a", json.RawMessage(`{"query":"Synthetic Lane","sources":"external","near":{"ref":"`+near+`"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if provider.last.Near == nil || *provider.last.Near != (geosearch.Point{Lat: 0, Lng: 7}) {
		t.Errorf("near = %v, want the point of the reference", provider.last.Near)
	}
	got := result.(map[string]any)
	row := got["candidates"].([]map[string]any)[0]
	if got["uniqueness"] != "open" || row["orientation_only"] != true || row["object_kind"] != "unknown" {
		t.Errorf("result = %v, want an open match that only shows the way", got)
	}
	ref, err := loadPlace(deps, row["ref"].(string))
	if err != nil || !ref.isOrientation() {
		t.Errorf("reference = %+v, %v, want the mark kept", ref, err)
	}

	for _, args := range []string{
		`{"query":"Synthetic Lane","near":{"ref":"route-ref:gone"}}`,
		`{"query":"Synthetic Lane","near":{"lat":48}}`,
		`{"query":"Synthetic Lane","near":{"ref":"` + near + `","lat":48,"lng":11}}`,
	} {
		_, err := executeGeocodePlace(t.Context(), deps, "user-a", json.RawMessage(args))
		inputError(t, err)
	}
	if provider.calls != 1 {
		t.Errorf("the source was asked %d times, want no search with an unusable reference", provider.calls)
	}
}

func TestGeocodePlaceKeepsExternalGeometryForRouting(t *testing.T) {
	for _, tt := range []struct {
		name        string
		kind        string
		geometry    string
		want        string
		blockReason string
	}{
		{"administrative area", "place", geosearch.GeometryPolygon, geosearch.GeometryPolygon, "orientation_point"},
		{"point of interest", "place", geosearch.GeometryPoint, geosearch.GeometryPoint, ""},
		{"unresolved place", "place", "", "unknown", "unclear_place"},
		{"street", "street", geosearch.GeometryLine, geosearch.GeometryLine, "orientation_point"},
		{"street without geometry", "street", "", geosearch.GeometryLine, "orientation_point"},
		{"address", "address", "", geosearch.GeometryPoint, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider := &geocodePlaceForwardProvider{results: []geosearch.Result{{
				Name: "Synthetic Place", Type: tt.kind, Lat: 48, Lng: 11, Source: geosearch.SourceExternal,
				Object: geosearch.MapObject{Geometry: tt.geometry},
			}}}
			deps := &Deps{
				GeoSearchExternal: provider,
				GeoSearchPolicy:   geosearch.ExternalPolicyAllowed,
				GeoSearchCache:    geosearch.NewCache(time.Minute),
				GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
			}
			deps, _ = withReferences(deps, "user-a")
			result, err := executeGeocodePlace(t.Context(), deps, "user-a", json.RawMessage(`{"query":"Synthetic Place","sources":"external"}`))
			if err != nil {
				t.Fatal(err)
			}
			row := result.(map[string]any)["candidates"].([]map[string]any)[0]
			if row["geometry_kind"] != tt.want || (row["orientation_only"] == true) != (tt.blockReason == "orientation_point") {
				t.Errorf("candidate = %v, want geometry %q and orientation only for streets and areas", row, tt.want)
			}
			ref, err := loadPlace(deps, row["ref"].(string))
			if err != nil {
				t.Fatal(err)
			}
			block := placePointBlock([]routeResolverRef{ref})
			if tt.blockReason == "" {
				if block != nil {
					t.Fatalf("point candidate blocked: %+v", block)
				}
			} else if block == nil || block.reason != tt.blockReason {
				t.Fatalf("block = %+v, want reason %q", block, tt.blockReason)
			}
		})
	}
}

// accountDeps binds the reader and the stored references to an account.
func accountDeps(t *testing.T, pool *pgxpool.Pool, userID string) *Deps {
	t.Helper()
	return (&ExecutionEnvelope{Deps: readerDeps(t, &database.DB{Pool: pool})}).withServices(t.Context(), userID).Deps
}
