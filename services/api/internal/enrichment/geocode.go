package enrichment

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// osmBoundariesTTL controls how long a "table does not exist" answer is cached.
// After a fresh OSM import the table appears mid-process; without a TTL the
// negative answer sticks for the whole process lifetime and geocoding stays
// broken until the container is restarted. 60 s is long enough to spare the
// information_schema query from per-request pressure but short enough that
// imports propagate in about a minute.
const osmBoundariesTTL = 60 * time.Second

// osmBoundariesCheck caches the "does osm_boundaries exist" check with a TTL.
// On an error (e.g. pool exhausted, context cancelled by the very first caller)
// we do NOT write to lastChecked, so the next caller re-checks immediately. A
// positive result is still cached for TTL seconds. `exists` is tri-state
// through `checked`: `checked=false` means "never successfully probed".
type osmBoundariesCheckState struct {
	mu          sync.Mutex
	exists      atomic.Bool
	checked     atomic.Bool
	lastChecked time.Time
}

var osmBoundariesCheck osmBoundariesCheckState

// resetOsmBoundariesCache clears the cache. Only used in tests.
func resetOsmBoundariesCache() {
	osmBoundariesCheck.mu.Lock()
	defer osmBoundariesCheck.mu.Unlock()
	osmBoundariesCheck.exists.Store(false)
	osmBoundariesCheck.checked.Store(false)
	osmBoundariesCheck.lastChecked = time.Time{}
}

// checkOsmBoundariesExists returns whether the osm_boundaries table is
// available, using a TTL-guarded cache. `probe` is the actual check function,
// injected so tests can supply a stub without needing a real pgxpool.
func checkOsmBoundariesExists(ctx context.Context, probe func(context.Context) (bool, error)) bool {
	// Fast path: last successful check is still within TTL.
	if osmBoundariesCheck.checked.Load() {
		osmBoundariesCheck.mu.Lock()
		fresh := time.Since(osmBoundariesCheck.lastChecked) < osmBoundariesTTL
		osmBoundariesCheck.mu.Unlock()
		if fresh {
			return osmBoundariesCheck.exists.Load()
		}
	}

	// Slow path: serialize re-checks so we don't stampede information_schema.
	osmBoundariesCheck.mu.Lock()
	defer osmBoundariesCheck.mu.Unlock()

	// Another goroutine may have refreshed while we waited for the lock.
	if osmBoundariesCheck.checked.Load() && time.Since(osmBoundariesCheck.lastChecked) < osmBoundariesTTL {
		return osmBoundariesCheck.exists.Load()
	}

	exists, err := probe(ctx)
	if err != nil {
		// Keep any prior cached value; do NOT advance lastChecked so the next
		// caller retries. This prevents a context-cancel in the very first
		// caller from pinning `false` forever (finding #3 / #5).
		slog.Warn("osm_boundaries existence probe failed", "error", err)
		return osmBoundariesCheck.exists.Load() // default false if never checked
	}
	osmBoundariesCheck.exists.Store(exists)
	osmBoundariesCheck.checked.Store(true)
	osmBoundariesCheck.lastChecked = time.Now()
	return exists
}

// GeoResult holds reverse geocoding results.
type GeoResult struct {
	City        string
	State       string
	Country     string
	CountryCode string
}

// Spot is the position ReverseGeocode looks up.
type Spot = geocoding.Spot

// ReverseGeocode finds city/state/country for a spot.
//
// Primary lookup: PostGIS ST_Contains against osm_boundaries. This requires
// the user to have imported OSM data for the region — if the table is absent,
// the query finds no city, or the country has no derivable ISO code, we fall
// back (optionally) to an external provider configured per user via
// user_enrichment_settings.geocode_fallback_provider.
//
// The fallback is strictly opt-in; default is "off". All external requests go
// out with 100 m coordinate rounding and through a system-wide cache
// (reverse_geocode_cache), separated by provider and endpoint. Nominatim
// additionally goes through a global 1-req/s rate limiter.
//
// The local lookup uses the position itself. The external provider gets only
// what geocoding.OutsideZones allows for it: nothing that lies in a privacy
// zone of the user, and for the end of a track the nearest recorded position
// outside instead.
//
// userID may be empty — the external fallback is simply skipped in that case.
//
// Callers that reverse-geocode in a tight loop (e.g. the geocoding backfill
// which iterates up to thousands of activities) should pre-load the user's
// enrichment settings once and call ReverseGeocodeWithSettings instead — this
// entry point re-reads settings on every invocation, which is fine for single
// enrichments but wastes O(N) DB queries in a batch job (finding #72).
func ReverseGeocode(ctx context.Context, db *database.DB, userID string, spot Spot) (*GeoResult, error) {
	return ReverseGeocodeWithSettings(ctx, db, userID, nil, spot)
}

// ReverseGeocodeWithSettings is identical to ReverseGeocode but accepts a
// pre-loaded *model.EnrichmentSettings to avoid re-reading from the DB on
// every call. Pass nil for single-shot usage (the function then loads settings
// itself via the external-fallback code path, matching ReverseGeocode).
//
// The pre-loaded settings snapshot is only consulted when PostGIS has no city
// or no country code and the external fallback fires. Stale settings (e.g. provider turned
// off by the user mid-run) are the caller's responsibility: the geocoding
// backfill handler re-reads + re-passes fresh settings every 25 iterations.
func ReverseGeocodeWithSettings(ctx context.Context, db *database.DB, userID string, settings *model.EnrichmentSettings, spot Spot) (*GeoResult, error) {
	result := postgisReverseGeocode(ctx, db, spot.Lat, spot.Lng)

	// Fallback only runs if PostGIS didn't produce a city or a country code.
	// State/country without a city is not useful for start_city enrichment,
	// and a country without a code cannot feed the country filters, so we
	// still invoke the fallback in those cases. A code is missing locally
	// only when osm_boundaries stores none for the country (imports from
	// before codes were stored, or countries that are not their import
	// region's main country); once the boundaries carry codes, a resolved
	// city and country never reach the external provider.
	if !needsExternalGeocode(result) {
		return result, nil
	}

	if userID == "" {
		return result, nil
	}

	fallback := externalReverseGeocode(ctx, db, userID, settings, spot)
	if fallback == nil {
		return result, nil
	}

	result = mergeGeoResults(result, fallback)
	if result.City == "" && result.State == "" && result.Country == "" && result.CountryCode == "" {
		return nil, nil
	}
	return result, nil
}

// needsExternalGeocode reports whether the local PostGIS result lacks a city
// or an ISO country code, so the opt-in external fallback should fill gaps.
func needsExternalGeocode(local *GeoResult) bool {
	return local == nil || local.City == "" || local.CountryCode == ""
}

// mergeGeoResults fills gaps in the local PostGIS result from the external
// fallback; local values win. The fallback can describe another position, near
// a privacy zone or within its coordinate grid, so places of two countries are
// never combined:
//   - if both countries are known, the fallback adds only to the same one
//     (sameCountry), otherwise the local result stays as it is;
//   - without a local country, a fallback with a city is taken as a whole. One
//     without adds its country, name and code from one source, to the local city.
func mergeGeoResults(local, fallback *GeoResult) *GeoResult {
	if local == nil {
		local = &GeoResult{}
	}
	merged := *local
	knowsCountry := local.Country != "" || local.CountryCode != ""
	switch {
	case !knowsCountry && fallback.City != "":
		merged = *fallback
		return &merged
	case !knowsCountry:
		merged.Country = fallback.Country
		merged.CountryCode = fallback.CountryCode
	case fallback.Country == "" && fallback.CountryCode == "":
	case !sameCountry(local, fallback):
		return &merged
	case merged.CountryCode == "":
		merged.CountryCode = strings.ToUpper(strings.TrimSpace(fallback.CountryCode))
	}
	if merged.City == "" {
		merged.City = fallback.City
	}
	if merged.State == "" {
		merged.State = fallback.State
	}
	return &merged
}

// sameCountry reports whether two results verifiably name the same country: by
// their codes if both have one, else by equal names or a name known for the
// code of the other.
func sameCountry(a, b *GeoResult) bool {
	codeA, codeB := strings.TrimSpace(a.CountryCode), strings.TrimSpace(b.CountryCode)
	if codeA != "" && codeB != "" {
		return strings.EqualFold(codeA, codeB)
	}
	return database.SameCountryName(a.Country, b.Country) ||
		database.CountryNameMatchesCode(a.Country, codeB) ||
		database.CountryNameMatchesCode(b.Country, codeA)
}

// postgisReverseGeocode runs the osm_boundaries ST_Contains query. Returns nil
// when the table is absent or the query returned nothing useful. Never errors
// upward — on query failure, returns nil and logs a warning (matches pre-
// existing behaviour so import pipelines never fail on geocoding).
func postgisReverseGeocode(ctx context.Context, db *database.DB, lat, lng float64) *GeoResult {
	pool := db.Pool
	// Check if osm_boundaries table exists — cached with a TTL (see
	// osmBoundariesTTL). `sync.Once` was previously used here but had two bugs:
	//   #3: a transient error on the very first probe (cancelled context, pool
	//       not ready at startup) pinned `false` for the process lifetime.
	//   #2: after a fresh OSM import that creates the table, the cached `false`
	//       never re-checks, so geocoding stays broken until the API restarts.
	// The TTL-based check below solves both: errors leave lastChecked untouched
	// so the next caller retries, and positive results expire after 60 s.
	exists := checkOsmBoundariesExists(ctx, func(c context.Context) (bool, error) {
		var ok bool
		err := pool.QueryRow(c, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_name = 'osm_boundaries'
			)`,
		).Scan(&ok)
		return ok, err
	})
	if !exists {
		return nil
	}

	result := &GeoResult{}

	// Query for city (admin_levels 6–8) and state (admin_levels 4/5) here; the
	// country (admin_level 2) and its ISO code come from
	// database.CountryAtPoint, which copes with imports whose osm_boundaries
	// table lacks the country_code column.
	//
	// TODO (i18n): `name` is the OSM primary-language label ("Ελλάς", "Roma",
	// "Αθήνα"), whatever the user's interface language. Only the external
	// fallback asks for German or English, and it fills only the gaps of this
	// lookup (no city or no country code). Localized local names would need
	// the name:* tags in osm_boundaries (skadia-osm.lua and a re-import).
	// admin_level 5 is included to stay consistent with enrichGeoTagsBorders
	// (which already accepts 5 for Greek Περιφέρεια borders, finding #61).
	// Without it, a Cretan activity would get a "Kreta" border crossing but
	// no state tag. The per-country handling of levels 4 to 8 lives in
	// database.FoldAdminLevels (finding #73), shared with the place search.
	areas, err := database.AdminAreasAt(ctx, pool, []float64{lat}, []float64{lng})
	if err != nil {
		slog.Warn("reverse geocode query failed", "error", err)
		return nil
	}
	result.City = areas[0].Municipality
	result.State = areas[0].State

	country, err := db.CountryAtPoint(ctx, lat, lng)
	if err != nil {
		slog.Warn("reverse geocode country query failed", "error", err)
	} else if country != nil {
		result.Country = country.Name
		result.CountryCode = country.Code
	}

	if result.City == "" && result.State == "" && result.Country == "" {
		return nil
	}
	return result
}

// externalReverseGeocode performs the opt-in external provider lookup. Returns
// nil when the user has the feature disabled ("off"), when nothing about the
// spot may be sent (geocoding.OutsideZones), when the cache/provider call
// fails, or when neither yields data. On success it also writes the
// result back to the cache (including negative results).
//
// `preloaded` may be nil — in that case the function loads enrichment settings
// itself (matches the single-shot path used by Stage-1). Callers that batch-
// process many activities should pass a pre-loaded snapshot to avoid O(N) DB
// queries against user_enrichment_settings (finding #72).
func externalReverseGeocode(ctx context.Context, db *database.DB, userID string, preloaded *model.EnrichmentSettings, spot Spot) *GeoResult {
	settings := preloaded
	if settings == nil {
		loaded, err := db.GetEnrichmentSettings(ctx, userID)
		if err != nil {
			slog.Warn("reverse geocode fallback: load settings failed", "user_id", userID, "error", err)
			return nil
		}
		settings = loaded
	}
	if settings == nil || settings.GeocodeFallbackProvider == "" || settings.GeocodeFallbackProvider == geocoding.ProviderOff {
		return nil
	}

	provider, err := buildProvider(settings)
	if err != nil {
		slog.Warn("reverse geocode fallback: build provider failed", "error", err, "provider", settings.GeocodeFallbackProvider)
		return nil
	}
	at, err := geocoding.OutsideZones(ctx, db.Pool, userID, spot)
	if err != nil {
		slog.Warn("reverse geocode fallback: privacy zones not checked, nothing sent", "user_id", userID, "error", err)
		return nil
	}
	return convertResult(geocoding.NewCache(db.Pool).Reverse(ctx, provider, at))
}

// ownGeocodeEndpoint returns the endpoint the user entered, "" for the public
// default of the provider.
func ownGeocodeEndpoint(s *model.EnrichmentSettings) string {
	if s.GeocodeFallbackURL == nil {
		return ""
	}
	return strings.TrimSpace(*s.GeocodeFallbackURL)
}

func buildProvider(s *model.EnrichmentSettings) (geocoding.Provider, error) {
	timeout := time.Duration(s.GeocodeFallbackTimeoutS) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	customURL := ownGeocodeEndpoint(s)

	switch s.GeocodeFallbackProvider {
	case geocoding.ProviderNominatim:
		return &geocoding.Nominatim{BaseURL: customURL, Timeout: timeout}, nil
	case geocoding.ProviderPhoton:
		return &geocoding.Photon{BaseURL: customURL, Timeout: timeout}, nil
	default:
		return nil, errProviderUnknown
	}
}

var errProviderUnknown = &providerUnknownError{}

type providerUnknownError struct{}

func (e *providerUnknownError) Error() string { return "unknown geocode fallback provider" }

func convertResult(r *geocoding.Result) *GeoResult {
	if r == nil {
		return nil
	}
	return &GeoResult{
		City:        r.City,
		State:       r.State,
		Country:     r.Country,
		CountryCode: r.CountryCode,
	}
}
