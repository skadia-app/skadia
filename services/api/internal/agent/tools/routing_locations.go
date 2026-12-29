package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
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
	BBox    *routeBBox  `json:"bbox,omitempty"`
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
	category := strings.TrimSpace(args.Category)
	if category == "" {
		category = "standort"
	}
	limit := clampIntPtr(args.Limit, 5, 1, maxRouteResolverCandidates)
	query := strings.TrimSpace(args.Query)

	sql, params := buildResolveUserLocationSQL(userID, query, category, limit)
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil {
		return nil, err
	}
	near, _ := resolveOptionalNearPointForUser(ctx, args.Near, userID)
	candidates := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		lat := numberValue(row["lat"])
		lng := numberValue(row["lng"])
		if near != nil {
			row["distance_m"] = geo.DistanceHaversine(near.Lat, near.Lng, lat, lng)
		}
		tagID := stringValue(row["source_id"])
		name := stringValue(row["name"])
		row["ref"] = encodeRouteResolverRef(userID, routeResolverRef{
			Kind:      "location_tag",
			Source:    routeRefSourceUserLocation,
			SourceID:  tagID,
			UserID:    userID,
			Name:      name,
			Lat:       lat,
			Lng:       lng,
			CreatedAt: time.Now(),
		})
		row["confidence"] = routeResolverConfidence(1, numberValue(row["distance_m"]))
		row["source"] = routeRefSourceUserLocation
		delete(row, "source_id")
		candidates = append(candidates, row)
	}
	sortRouteCandidateRows(candidates)
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	missing, err := countUserLocationMatchesMissingCoordinates(ctx, deps, userID, query, category)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"query":                       query,
		"category":                    category,
		"candidates":                  candidates,
		"count":                       len(candidates),
		"ambiguous":                   len(candidates) > 1,
		"skipped_missing_coordinates": missing,
		"not_found_reason":            notFoundReason(len(candidates), "no matching user location with coordinates"),
	}, nil
}

func GeocodePlaceTool() *Tool {
	return &Tool{
		Name:             "geocode_place",
		Description:      "Resolve user locations, imported map places, or optional external place names into route-point refs. Always check routing coverage before planning.",
		InputSchema:      json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":2},"sources":{"type":"string","enum":["user_locations","local_map","external","all"],"default":"all"},"near":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"limit":{"type":"integer","minimum":1,"maximum":10}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 60,
		Timeout:          5 * time.Second,
		IsUserOwned:      true,
		ExecuteRead:      executeGeocodePlace,
	}
}

func executeGeocodePlace(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args geocodePlaceArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode geocode_place args: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if len(query) < 2 {
		return nil, fmt.Errorf("geocode_place query must be at least 2 characters")
	}
	if args.BBox != nil {
		return nil, fmt.Errorf("geocode_place bbox is not supported yet; resolve a nearby point first")
	}
	sources := normalizeGeocodePlaceSources(args.Sources)
	limit := clampIntPtr(args.Limit, 5, 1, 10)
	near, err := resolveOptionalNearPointForUser(ctx, args.Near, userID)
	if err != nil {
		return nil, fmt.Errorf("invalid near point: %w", err)
	}

	candidates := []map[string]any{}
	if sources["user_locations"] && strings.TrimSpace(userID) != "" {
		userRaw, _ := json.Marshal(resolveUserLocationArgs{Query: query, Limit: &limit})
		userResult, err := executeResolveUserLocation(ctx, deps, userID, userRaw)
		if err != nil {
			return nil, err
		}
		if userMap, ok := userResult.(map[string]any); ok {
			if rows, ok := userMap["candidates"].([]map[string]any); ok {
				candidates = append(candidates, rows...)
			}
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
				Limit:  limit,
				Near:   geosearchPoint(near),
				UserID: userID,
			})
			if err != nil {
				return nil, err
			}
			searchResult.LocalStatus = localResult.LocalStatus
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
					Near:             geosearchPoint(near),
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
	// Saved user locations are ordered by distance; map search candidates
	// follow in the order of the search, which already weighs distance
	// against how well and how prominent a place matches. Sorting them by
	// distance again would put a near hamlet before a far city of the same
	// name.
	sortRouteCandidateRows(candidates)
	for _, result := range searchResult.Results {
		candidates = append(candidates, geocodePlaceCandidate(userID, result))
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	return map[string]any{
		"query":             query,
		"sources":           sourcesForGeocodeResult(sources),
		"candidates":        candidates,
		"count":             len(candidates),
		"ambiguous":         len(candidates) > 1,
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
	}, nil
}

func buildResolveUserLocationSQL(userID, query, category string, limit int) (string, []any) {
	params := []any{userID, category}
	where := []string{"user_id = $1", "category = $2", "lat IS NOT NULL", "lng IS NOT NULL"}
	if strings.TrimSpace(query) != "" {
		params = append(params, "%"+database.EscapeLike(query)+"%")
		where = append(where, fmt.Sprintf("name ILIKE $%d", len(params)))
	}
	params = append(params, limit)
	sql := fmt.Sprintf(`
SELECT id::text AS source_id, name, category, lat, lng
FROM tags
WHERE %s
ORDER BY name ASC
LIMIT $%d`, strings.Join(where, " AND "), len(params))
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

func resolveOptionalNearPointForUser(ctx context.Context, point *routePoint, userID string) (*routeResolverRef, error) {
	if point == nil {
		return nil, nil
	}
	resolved, err := resolveRoutePointForUser(ctx, *point, userID)
	if err != nil {
		return nil, err
	}
	return &resolved, nil
}

func sortRouteCandidateRows(rows []map[string]any) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && routeCandidateLess(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func routeCandidateLess(a, b map[string]any) bool {
	ad := numberValue(a["distance_m"])
	bd := numberValue(b["distance_m"])
	if ad > 0 || bd > 0 {
		if ad == 0 {
			return false
		}
		if bd == 0 {
			return true
		}
		return ad < bd
	}
	return strings.ToLower(stringValue(a["name"])) < strings.ToLower(stringValue(b["name"]))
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

func geosearchPoint(ref *routeResolverRef) *geosearch.Point {
	if ref == nil {
		return nil
	}
	return &geosearch.Point{Lat: ref.Lat, Lng: ref.Lng}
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

func geosearchPlaceType(sources map[string]bool) string {
	if sources["external"] && !sources["local_map"] {
		return "external"
	}
	return "place"
}

func geocodePlaceCandidate(userID string, result geosearch.Result) map[string]any {
	row := map[string]any{
		"ref": encodeRouteResolverRef(userID, routeResolverRef{
			Kind:      result.Type,
			Source:    string(result.Source),
			Name:      result.Name,
			Lat:       result.Lat,
			Lng:       result.Lng,
			CreatedAt: time.Now(),
		}),
		"name":            result.Name,
		"kind":            result.Type,
		"subtype":         result.Subtype,
		"lat":             result.Lat,
		"lng":             result.Lng,
		"source":          string(result.Source),
		"confidence":      routeResolverConfidence(result.Similarity, optionalDistance(result.DistanceM)),
		"coverage_hint":   "check_get_routing_coverage",
		"external_result": result.Source == geosearch.SourceExternal,
	}
	if result.DistanceM != nil {
		row["distance_m"] = *result.DistanceM
	}
	if result.Area != nil {
		// Where the place lies, to tell places of the same name apart.
		row["area"] = result.Area
	}
	return row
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
