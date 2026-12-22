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

// ReverseGeocode finds city/state/country for a point.
//
// Primary lookup: PostGIS ST_Contains against osm_boundaries. This requires
// the user to have imported OSM data for the region — if the table is absent,
// the query finds no city, or the country has no derivable ISO code, we fall
// back (optionally) to an external provider configured per user via
// user_enrichment_settings.geocode_fallback_provider.
//
// The fallback is strictly opt-in; default is "off". All external requests go
// out with 100 m coordinate rounding and, unless the user entered an endpoint of
// their own, through a system-wide cache (reverse_geocode_cache). Nominatim
// additionally goes through a global 1-req/s rate limiter.
//
// userID may be empty — the external fallback is simply skipped in that case.
//
// Callers that reverse-geocode in a tight loop (e.g. the geocoding backfill
// which iterates up to thousands of activities) should pre-load the user's
// enrichment settings once and call ReverseGeocodeWithSettings instead — this
// entry point re-reads settings on every invocation, which is fine for single
// enrichments but wastes O(N) DB queries in a batch job (finding #72).
func ReverseGeocode(ctx context.Context, db *database.DB, userID string, lat, lng float64) (*GeoResult, error) {
	return ReverseGeocodeWithSettings(ctx, db, userID, nil, lat, lng)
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
func ReverseGeocodeWithSettings(ctx context.Context, db *database.DB, userID string, settings *model.EnrichmentSettings, lat, lng float64) (*GeoResult, error) {
	result := postgisReverseGeocode(ctx, db, lat, lng)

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

	fallback := externalReverseGeocode(ctx, db, userID, settings, lat, lng)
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
// fallback; local values always win. Country name and code stay a pair from
// one source: without a local country both come from the fallback, and a
// fallback code completes a local country name only when it is verifiably the
// same country — the local name is a known name of that code, or both
// sources report the same name. Otherwise the local country keeps no code
// rather than combining a local name with another country's code (e.g. near
// a border, where the fallback's coordinate cache can resolve the neighbour).
func mergeGeoResults(local, fallback *GeoResult) *GeoResult {
	if local == nil {
		merged := *fallback
		return &merged
	}
	merged := *local
	if merged.City == "" {
		merged.City = fallback.City
	}
	if merged.State == "" {
		merged.State = fallback.State
	}
	switch {
	case merged.Country == "" && merged.CountryCode == "":
		merged.Country = fallback.Country
		merged.CountryCode = fallback.CountryCode
	case merged.CountryCode == "" && fallback.CountryCode != "":
		if database.CountryNameMatchesCode(merged.Country, fallback.CountryCode) ||
			database.SameCountryName(merged.Country, fallback.Country) {
			merged.CountryCode = strings.ToUpper(strings.TrimSpace(fallback.CountryCode))
		}
	}
	return &merged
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
	// TODO (i18n): `name` is the OSM primary-language label ("Ελλάς", "Roma", "Αθήνα").
	// Localization is NOT yet implemented on either path of ReverseGeocode:
	//   - PostGIS (this function): always returns the primary-language OSM name.
	//   - External fallback (externalReverseGeocode): forwards Accept-Language
	//     "de,en" but that only fires when PostGIS found nothing (the "Option B
	//     gap fill" case). No language-aware lookup exists when PostGIS matched.
	//
	// When the UI gains a per-user language setting, two paths are possible.
	// Neither exists yet:
	//
	//   (A) Server-side — extend skadia-osm.lua to also store `tags` JSONB (or
	//       explicit name:de / name:en columns) on osm_boundaries; change this
	//       query to COALESCE(tags->>'name:'||$lang, name). Requires full OSM
	//       re-import. Best for large self-host instances (fast, private, offline).
	//
	//   (B) Client-side — route a request with Accept-Language through the
	//       external Nominatim/Photon fallback even when PostGIS already has a
	//       match. Cheap to implement, works today, but adds external requests
	//       for data we technically already hold. Best for small instances.
	//
	// Both are non-trivial changes. Pick one when i18n work starts.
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
// nil when the user has the feature disabled ("off"), when the cache/provider
// call fails, or when neither yields data. On success it also writes the
// result back to the cache (including negative results).
//
// `preloaded` may be nil — in that case the function loads enrichment settings
// itself (matches the single-shot path used by Stage-1). Callers that batch-
// process many activities should pass a pre-loaded snapshot to avoid O(N) DB
// queries against user_enrichment_settings (finding #72).
func externalReverseGeocode(ctx context.Context, db *database.DB, userID string, preloaded *model.EnrichmentSettings, lat, lng float64) *GeoResult {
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
	return convertResult(reverseThroughCache(ctx, geocoding.NewCache(db.Pool), provider, lat, lng))
}

// ownGeocodeEndpoint returns the endpoint the user entered, "" for the public
// default of the provider.
func ownGeocodeEndpoint(s *model.EnrichmentSettings) string {
	if s.GeocodeFallbackURL == nil {
		return ""
	}
	return strings.TrimSpace(*s.GeocodeFallbackURL)
}

// reverseThroughCache asks provider unless cache knows the answer. It returns
// nil if there is no place or the request failed.
func reverseThroughCache(ctx context.Context, cache *geocoding.Cache, provider geocoding.Provider, lat, lng float64) *geocoding.Result {
	// Cache hit → return early (including cached negative results).
	if cached, found, err := cache.Lookup(ctx, lat, lng, provider); err != nil {
		slog.Warn("reverse geocode cache lookup failed", "error", err)
	} else if found {
		if cached.Empty() {
			return nil
		}
		return cached
	}

	// Outbound request (rate-limited inside the provider for Nominatim).
	result, err := provider.Reverse(ctx, lat, lng, "de,en")
	if err != nil {
		slog.Warn("reverse geocode fallback request failed",
			"provider", provider.Name(), "error", err, "lat", geocoding.RoundCoord(lat), "lng", geocoding.RoundCoord(lng))
		return nil
	}

	// Cache BOTH positive and negative results.
	if storeErr := cache.Store(ctx, lat, lng, provider, result); storeErr != nil {
		slog.Warn("reverse geocode cache store failed", "error", storeErr)
	}
	if result == nil || result.Empty() {
		return nil
	}
	return result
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
