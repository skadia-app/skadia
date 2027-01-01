package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/geosearch/geoareas"
)

type resolveUserLocationArgs struct {
	Query    string      `json:"query,omitempty"`
	Category string      `json:"category,omitempty"`
	Near     *routePoint `json:"near,omitempty"`
	Limit    *int        `json:"limit,omitempty"`
}

type geocodePlaceArgs struct {
	Query   string      `json:"query"`
	Sources string      `json:"sources,omitempty"`
	Near    *routePoint `json:"near,omitempty"`
	Limit   *int        `json:"limit,omitempty"`
}

var (
	defaultGeocodePlaceMu    sync.Mutex
	defaultGeocodePlaceCache *geosearch.Cache
	defaultGeocodePlaceQuota *geosearch.Limiter
)

func executeResolveUserLocation(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("resolve_user_location requires user_id")
	}
	var args resolveUserLocationArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode resolve_user_location args: %w", err)
	}
	near, err := resolveNear(ctx, deps, args.Near)
	if err != nil {
		return nil, err
	}
	search := userLocationSearch{
		query:    strings.TrimSpace(args.Query),
		category: defaultString(strings.TrimSpace(args.Category), "standort"),
		near:     near,
		limit:    clampIntPtr(args.Limit, 5, 1, maxRouteResolverCandidates),
	}
	candidates, more, err := findUserLocations(ctx, deps, userID, search)
	if err != nil {
		return nil, err
	}
	missing, err := countUserLocationMatchesMissingCoordinates(ctx, deps, userID, search.query, search.category)
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"query":                       search.query,
		"category":                    search.category,
		"ambiguous":                   more || len(candidates) > 1,
		"skipped_missing_coordinates": missing,
		"not_found_reason":            notFoundReason(len(candidates), "no matching user location with coordinates"),
	}
	if more {
		result["more_matches"] = true
	}
	handOutPlaces(deps, result, candidates)
	return result, nil
}

type userLocationSearch struct {
	query    string
	category string
	near     *geosearch.Point
	limit    int
}

// findUserLocations returns the best matches among the saved places and
// whether there are more than the limit.
func findUserLocations(ctx context.Context, deps *Deps, userID string, s userLocationSearch) ([]placeCandidate, bool, error) {
	limit := s.limit
	s.limit++
	sql, params := buildResolveUserLocationSQL(userID, s)
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > limit
	rows = rows[:min(len(rows), limit)]
	candidates := make([]placeCandidate, len(rows))
	for i, row := range rows {
		candidates[i] = placeCandidate{row, routeResolverRef{
			Kind:         "location_tag",
			Source:       routeRefSourceUserLocation,
			SourceID:     stringValue(row["source_id"]),
			GeometryKind: geosearch.GeometryPoint,
			Name:         stringValue(row["name"]),
			Lat:          numberValue(row["lat"]),
			Lng:          numberValue(row["lng"]),
		}}
		row["confidence"] = routeResolverConfidence(1, numberValue(row["distance_m"]))
		row["source"] = routeRefSourceUserLocation
		delete(row, "source_id")
		if row["distance_m"] == nil {
			delete(row, "distance_m")
		}
	}
	return candidates, more, nil
}

func GeocodePlaceTool() *Tool {
	return &Tool{
		Name:  "geocode_place",
		Group: GroupRouting,
		// Also searches the user's saved places.
		Rights: rightsIn(agent.ScopeRoutes),
		// Can call an external service on demand.
		ForeignText:         ForeignTextExternal,
		Requires:            []string{"get_agent_service_status"},
		Input:               InputHelp{Explain: true, Correct: retiredInputs("bbox")},
		Description:         "Resolve user locations, imported map places, or optional external place names into route-point refs. Always check routing coverage before planning. A candidate with orientation_only is one point on a street or area: ask for an access point before planning.",
		ExternalDescription: "Find saved places of the user, imported map places, or optional external place names with their coordinates. route_point of a match says whether its lat and lng can be used directly as a route point. Always check routing coverage before planning.",
		InputSchema:         json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":2},"sources":{"type":"string","enum":["user_locations","local_map","external","all"],"default":"all"},"near":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"limit":{"type":"integer","minimum":1,"maximum":10}},"additionalProperties":false}`),
		Permission:          PermissionRead,
		RateLimitPerHour:    60,
		Timeout:             5 * time.Second,
		IsUserOwned:         true,
		ExecuteRead:         executeGeocodePlace,
	}
}

func executeGeocodePlace(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args geocodePlaceArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode geocode_place args: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if len(query) < 2 {
		return nil, agent.ToolInputError("query must be at least 2 characters")
	}
	sources := normalizeGeocodePlaceSources(args.Sources)
	limit := clampIntPtr(args.Limit, 5, 1, 10)
	near, err := resolveNear(ctx, deps, args.Near)
	if err != nil {
		return nil, err
	}

	candidates := []placeCandidate{}
	more := false
	if sources["user_locations"] && strings.TrimSpace(userID) != "" {
		candidates, more, err = findUserLocations(ctx, deps, userID, userLocationSearch{query: query, category: "standort", near: near, limit: limit})
		if err != nil {
			return nil, err
		}
	}

	searchResult := geosearch.SearchResult{
		Results:        []geosearch.Result{},
		LocalStatus:    geosearch.LocalStatusUnavailable,
		ExternalStatus: geosearch.ExternalStatusSkipped,
	}
	if sources["local_map"] || sources["external"] {
		service := geocodePlaceService(deps)
		if sources["local_map"] {
			localResult, err := service.Search(ctx, geosearch.SearchOptions{
				Query:  query,
				Type:   "place",
				Limit:  limit + 1,
				Near:   near,
				UserID: userID,
			})
			if err != nil {
				return nil, err
			}
			searchResult.LocalStatus = localResult.LocalStatus
			searchResult.Online = localResult.Online
			searchResult.AddressDetected = localResult.AddressDetected
			searchResult.ReferenceCountryCode = localResult.ReferenceCountryCode
			searchResult.Results = append(searchResult.Results, localResult.Results...)
		}
		if sources["external"] && len(candidates) == 0 && len(searchResult.Results) == 0 {
			approved := hasExternalReadApproval(ctx, "geocode_place", "external_geocoding")
			if geocodePlacePolicy(deps) == geosearch.ExternalPolicyManualConfirm && geocodePlaceExternal(deps) != nil && !approved {
				quota := geocodePlaceQuota(deps).Check(ctx, userID)
				if quota.Status == geosearch.QuotaStatusRateLimited {
					searchResult.ExternalStatus = geosearch.ExternalStatusRateLimited
					searchResult.Quota = &quota
				} else if hasInteractiveExternalConfirm(ctx) {
					preview := map[string]any{
						"kind":    "external_read",
						"purpose": "external_geocoding",
						"query":   query,
					}
					if near != nil {
						preview["near"] = map[string]any{"lat": near.Lat, "lng": near.Lng}
					}
					return nil, &errExternalReadConfirmNeeded{
						ToolName: "geocode_place",
						Purpose:  "external_geocoding",
						Summary:  "Search the place with an external service?",
						Preview:  preview,
					}
				}
			}
			if searchResult.ExternalStatus != geosearch.ExternalStatusRateLimited {
				externalResult, err := service.Search(ctx, geosearch.SearchOptions{
					Query:            query,
					Type:             "external",
					Limit:            limit,
					Near:             near,
					UserID:           userID,
					IncludeExternal:  true,
					ConsentConfirmed: approved,
				})
				if err != nil {
					return nil, err
				}
				searchResult.ExternalStatus = externalResult.ExternalStatus
				searchResult.Quota = externalResult.Quota
				searchResult.ConsentRequest = externalResult.ConsentRequest
				searchResult.Results = append(searchResult.Results, externalResult.Results...)
			}
		}
		searchResult.Count = len(searchResult.Results)
	}
	// Saved places come first, ordered by distance. The map results follow in
	// the order of the search, which already weighs distance against how well
	// and how prominent a place matches. Sorting them by distance again would
	// put a near hamlet before a far city of the same name.
	for _, result := range searchResult.Results {
		candidates = append(candidates, geocodePlaceCandidate(result))
	}
	if len(candidates) > limit {
		candidates, more = candidates[:limit], true
	}

	out := map[string]any{
		"query":             query,
		"sources":           sourcesForGeocodeResult(sources),
		"ambiguous":         more || len(candidates) > 1,
		"status":            geocodePlaceStatus(len(candidates), sources, searchResult),
		"not_found_reason":  notFoundReason(len(candidates), "no matching place"),
		"local_status":      searchResult.LocalStatus,
		"external_status":   searchResult.ExternalStatus,
		"rate_limit":        searchResult.Quota,
		"consent_request":   searchResult.ConsentRequest,
		"coverage_required": true,
		"lookup_order":      []string{"user_locations", "local_map", "external"},
		"lookup_exhausted":  geocodeLookupExhausted(sources, searchResult),
		"needs":             geocodePlaceNeeds(len(candidates), sources, searchResult),
		"next_action":       geocodePlaceNextAction(len(candidates), sources, searchResult),
	}
	if more {
		out["more_matches"] = true
	}
	if len(candidates) == 1 && !more {
		// The sources rank and cut their matches themselves, and later ones
		// are not asked once an earlier one has a match.
		out["uniqueness"] = "open"
	}
	if sources["local_map"] && searchResult.LocalStatus == geosearch.LocalStatusAvailable {
		out["address_detected"] = searchResult.AddressDetected
	}
	if searchResult.Online != nil {
		out["online"] = searchResult.Online
	}
	if searchResult.ReferenceCountryCode != "" {
		out["reference_country_code"] = searchResult.ReferenceCountryCode
	}
	if searchResult.ExternalStatus == geosearch.ExternalStatusRequiresUserConfirmation && calledFromOutside(ctx) {
		delete(out, "consent_request")
		out["next_action"], out["user_message"] = consentNotPossibleNext, consentNotPossibleText
	}
	handOutPlaces(deps, out, candidates)
	return out, nil
}

func buildResolveUserLocationSQL(userID string, s userLocationSearch) (string, []any) {
	params := []any{userID, s.category}
	where := []string{"user_id = $1", "category = $2", "lat IS NOT NULL", "lng IS NOT NULL"}
	if s.query != "" {
		params = append(params, "%"+database.EscapeLike(s.query)+"%")
		where = append(where, fmt.Sprintf("name ILIKE $%d", len(params)))
	}
	distance := "NULL::float8"
	if s.near != nil {
		params = append(params, s.near.Lng, s.near.Lat)
		distance = fmt.Sprintf("ST_Distance(ST_SetSRID(ST_Point(lng,lat),4326)::geography, ST_SetSRID(ST_Point($%d,$%d),4326)::geography)", len(params)-1, len(params))
	}
	params = append(params, s.limit)
	sql := fmt.Sprintf(`
SELECT id::text AS source_id, name, category, lat, lng, %s AS distance_m
FROM tags
WHERE %s
ORDER BY distance_m NULLS LAST, name, id
LIMIT $%d`, distance, strings.Join(where, " AND "), len(params))
	return sql, params
}

func countUserLocationMatchesMissingCoordinates(ctx context.Context, deps *Deps, userID, query, category string) (int, error) {
	params := []any{userID, category}
	where := []string{"user_id = $1", "category = $2", "(lat IS NULL OR lng IS NULL)"}
	if strings.TrimSpace(query) != "" {
		params = append(params, "%"+database.EscapeLike(query)+"%")
		where = append(where, fmt.Sprintf("name ILIKE $%d", len(params)))
	}
	rows, err := queryRowsForUser(ctx, deps, userID, "SELECT count(*) AS count FROM tags WHERE "+strings.Join(where, " AND "), params...)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return int(numberValue(rows[0]["count"])), nil
}

func normalizeGeocodePlaceSources(raw string) map[string]bool {
	switch strings.TrimSpace(raw) {
	case "user_locations":
		return map[string]bool{"user_locations": true}
	case "local_map":
		return map[string]bool{"local_map": true}
	case "external":
		return map[string]bool{"external": true}
	case "all", "":
		return map[string]bool{"user_locations": true, "local_map": true, "external": true}
	default:
		return map[string]bool{"user_locations": true, "local_map": true, "external": true}
	}
}

func geocodePlaceService(deps *Deps) *geosearch.Service {
	var local geosearch.LocalSearcher
	if queryer := geocodePlaceQueryer(deps); queryer != nil {
		searcher := geosearch.NewLocalDBSearcher(queryer)
		// Areas read the boundary data, which the read-only role of the
		// search queries may not read; they run on the main pool.
		if deps.DB != nil && deps.DB.Pool != nil {
			searcher.Areas = geoareas.New(deps.DB)
		}
		local = searcher
	}
	return geosearch.NewService(geosearch.ServiceConfig{
		Local:        local,
		External:     geocodePlaceExternal(deps),
		Policy:       geocodePlacePolicy(deps),
		Cache:        geocodePlaceCache(deps),
		QuotaLimiter: geocodePlaceQuota(deps),
	})
}

func geocodePlaceQueryer(deps *Deps) geosearch.Queryer {
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil
	}
	return pool
}

func geocodePlaceExternal(deps *Deps) geosearch.ForwardSearcher {
	if deps == nil {
		return nil
	}
	return deps.GeoSearchExternal
}

func geocodePlacePolicy(deps *Deps) geosearch.ExternalPolicy {
	if deps == nil || deps.GeoSearchPolicy == "" {
		return geosearch.ExternalPolicyDisabled
	}
	return deps.GeoSearchPolicy
}

func geocodePlaceCache(deps *Deps) *geosearch.Cache {
	if deps != nil && deps.GeoSearchCache != nil {
		return deps.GeoSearchCache
	}
	defaultGeocodePlaceMu.Lock()
	defer defaultGeocodePlaceMu.Unlock()
	if defaultGeocodePlaceCache == nil {
		defaultGeocodePlaceCache = geosearch.NewCache(10 * time.Minute)
	}
	return defaultGeocodePlaceCache
}

func geocodePlaceQuota(deps *Deps) geosearch.QuotaLimiter {
	if deps != nil && deps.services != nil {
		return deps.services.places
	}
	if deps != nil && deps.GeoSearchQuota != nil {
		return geosearch.NewLimiterQuotaAdapter(deps.GeoSearchQuota)
	}
	if deps != nil && deps.DB != nil && deps.DB.Pool != nil {
		return dbGeosearchQuotaLimiter{db: deps.DB, limit: 60, window: time.Hour}
	}
	return geosearch.NewLimiterQuotaAdapter(defaultGeocodePlaceInMemoryQuota())
}

func defaultGeocodePlaceInMemoryQuota() *geosearch.Limiter {
	defaultGeocodePlaceMu.Lock()
	defer defaultGeocodePlaceMu.Unlock()
	if defaultGeocodePlaceQuota == nil {
		defaultGeocodePlaceQuota = geosearch.NewLimiter(60, time.Hour, time.Now)
	}
	return defaultGeocodePlaceQuota
}

type dbGeosearchQuotaLimiter struct {
	db     *database.DB
	limit  int
	window time.Duration
}

func (l dbGeosearchQuotaLimiter) Check(ctx context.Context, userID string) geosearch.QuotaState {
	if l.limit <= 0 || l.window <= 0 {
		return geosearch.QuotaState{Status: geosearch.QuotaStatusUnlimited}
	}
	if l.db != nil && l.db.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := l.db.PeekAgentRateLimit(ctx, userID, "geosearch:external", l.window, l.limit)
			if err == nil {
				return geosearchQuotaFromRateLimit(res, false)
			}
			slog.Warn("geosearch quota peek DB failed; falling back to in-memory limiter", "error", err)
		}
	}
	return defaultGeocodePlaceInMemoryQuota().Check(userID)
}

func (l dbGeosearchQuotaLimiter) Allow(ctx context.Context, userID string) geosearch.QuotaState {
	if l.limit <= 0 || l.window <= 0 {
		return geosearch.QuotaState{Status: geosearch.QuotaStatusUnlimited, Used: true}
	}
	if ctx != nil && ctx.Err() != nil {
		return geosearch.QuotaState{
			Status:         geosearch.QuotaStatusRateLimited,
			LimitPerHour:   l.limit,
			Remaining:      0,
			BlockingReason: "cancelled",
		}
	}
	if l.db != nil && l.db.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := l.db.AllowAgentRateLimit(ctx, userID, "geosearch:external", l.window, l.limit)
			if err == nil {
				return geosearchQuotaFromRateLimit(res, res.Allowed)
			}
			if ctx != nil && ctx.Err() != nil {
				return geosearch.QuotaState{
					Status:         geosearch.QuotaStatusRateLimited,
					LimitPerHour:   l.limit,
					Remaining:      0,
					BlockingReason: "cancelled",
				}
			}
			slog.Warn("geosearch quota allow DB failed; falling back to in-memory limiter", "error", err)
		}
	}
	return defaultGeocodePlaceInMemoryQuota().Allow(userID)
}

func geosearchQuotaFromRateLimit(res database.RateLimitResult, used bool) geosearch.QuotaState {
	state := geosearch.QuotaState{
		Status:       geosearch.QuotaStatusAvailable,
		LimitPerHour: res.Limit,
		Remaining:    res.Remaining,
		ResetAt:      res.ResetAt,
		Used:         used,
	}
	if !res.Allowed {
		state.Status = geosearch.QuotaStatusRateLimited
		state.BlockingReason = "rate_limited"
	}
	return state
}

func geocodePlaceCandidate(result geosearch.Result) placeCandidate {
	ref := routeResolverRef{
		Kind:         result.Type,
		Source:       string(result.Source),
		ObjectKind:   result.Object.Kind,
		GeometryKind: result.Object.Geometry,
		Name:         result.Name,
		Lat:          result.Lat,
		Lng:          result.Lng,
	}
	if result.Object.OsmID != 0 {
		ref.SourceOSMID = strconv.FormatInt(result.Object.OsmID, 10)
	}
	if result.Source == geosearch.SourceExternal && ref.GeometryKind == "" {
		// A generic place can be a whole region, not a precise destination.
		switch result.Type {
		case "address":
			ref.GeometryKind = geosearch.GeometryPoint
		case "street":
			ref.GeometryKind = geosearch.GeometryLine
		}
	}
	row := map[string]any{
		"name":            result.Name,
		"kind":            result.Type,
		"subtype":         result.Subtype,
		"lat":             result.Lat,
		"lng":             result.Lng,
		"source":          string(result.Source),
		"object_kind":     defaultString(ref.ObjectKind, "unknown"),
		"geometry_kind":   defaultString(ref.GeometryKind, "unknown"),
		"confidence":      routeResolverConfidence(result.Similarity, optionalDistance(result.DistanceM)),
		"coverage_hint":   "check_get_routing_coverage",
		"external_result": result.Source == geosearch.SourceExternal,
	}
	markOrientation(row, ref)
	if result.DistanceM != nil {
		row["distance_m"] = *result.DistanceM
	}
	if result.Area != nil {
		// Where the place lies, to tell places of the same name apart.
		row["area"] = result.Area
	}
	return placeCandidate{row, ref}
}

func optionalDistance(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

func sourcesForGeocodeResult(sources map[string]bool) []string {
	out := []string{}
	for _, source := range []string{"user_locations", "local_map", "external"} {
		if sources[source] {
			out = append(out, source)
		}
	}
	return out
}

func geocodePlaceStatus(count int, sources map[string]bool, result geosearch.SearchResult) string {
	if count > 0 {
		return "ok"
	}
	if result.ExternalStatus == geosearch.ExternalStatusRateLimited {
		return "rate_limited"
	}
	localCanSearch := sources["local_map"] && result.LocalStatus == geosearch.LocalStatusAvailable
	externalCanSearch := sources["external"] &&
		(result.ExternalStatus == geosearch.ExternalStatusAvailable ||
			result.ExternalStatus == geosearch.ExternalStatusCached)
	if (sources["local_map"] || sources["external"]) && !localCanSearch && !externalCanSearch {
		return "unavailable"
	}
	return "not_found"
}

func geocodeLookupExhausted(sources map[string]bool, result geosearch.SearchResult) bool {
	if sources["external"] {
		return result.ExternalStatus != geosearch.ExternalStatusSkipped
	}
	return true
}

func geocodePlaceNeeds(count int, sources map[string]bool, result geosearch.SearchResult) []string {
	if count > 0 {
		return []string{}
	}
	needs := []string{}
	if sources["local_map"] && result.LocalStatus == geosearch.LocalStatusUnavailable {
		needs = append(needs, "local_place_search")
	}
	switch result.ExternalStatus {
	case geosearch.ExternalStatusDisabled:
		needs = append(needs, "external_geocoding_enabled")
	case geosearch.ExternalStatusUnconfigured:
		needs = append(needs, "external_geocoding_provider")
	case geosearch.ExternalStatusRateLimited:
		needs = append(needs, "external_geocoding_rate_limit")
	case geosearch.ExternalStatusRequiresUserConfirmation:
		needs = append(needs, "external_geocoding_consent")
	}
	return needs
}

func geocodePlaceNextAction(count int, sources map[string]bool, result geosearch.SearchResult) string {
	if count > 0 {
		return "use_candidate_ref_then_check_routing_coverage"
	}
	if !geocodeLookupExhausted(sources, result) {
		return "try_remaining_place_lookup_sources_before_asking_for_coordinates"
	}
	switch result.ExternalStatus {
	case geosearch.ExternalStatusRateLimited:
		return "report_external_place_search_rate_limit"
	case geosearch.ExternalStatusDisabled, geosearch.ExternalStatusUnconfigured, geosearch.ExternalStatusRequiresUserConfirmation:
		return "report_place_search_capability_limit"
	default:
		return "ask_for_more_specific_place_name_or_coordinates"
	}
}
