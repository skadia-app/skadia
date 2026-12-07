package geosearch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"
)

type Source string

const (
	SourceLocal    Source = "local"
	SourceExternal Source = "external"
)

type ExternalPolicy string

const (
	ExternalPolicyDisabled      ExternalPolicy = "disabled"
	ExternalPolicyManualConfirm ExternalPolicy = "manual_confirm"
	ExternalPolicyAllowed       ExternalPolicy = "allowed"
)

type ExternalStatus string

const (
	ExternalStatusDisabled                 ExternalStatus = "disabled"
	ExternalStatusUnconfigured             ExternalStatus = "unconfigured"
	ExternalStatusAvailable                ExternalStatus = "available"
	ExternalStatusCached                   ExternalStatus = "cached"
	ExternalStatusUnreachable              ExternalStatus = "unreachable"
	ExternalStatusRateLimited              ExternalStatus = "rate_limited"
	ExternalStatusRequiresUserConfirmation ExternalStatus = "requires_user_confirmation"
	ExternalStatusSkippedByPrivacyPolicy   ExternalStatus = "skipped_by_privacy_policy"
	ExternalStatusSkipped                  ExternalStatus = "skipped"
)

type LocalStatus string

const (
	LocalStatusAvailable   LocalStatus = "available"
	LocalStatusUnavailable LocalStatus = "unavailable"
)

type QuotaStatus string

const (
	QuotaStatusAvailable   QuotaStatus = "available"
	QuotaStatusRateLimited QuotaStatus = "rate_limited"
	QuotaStatusUnlimited   QuotaStatus = "unlimited"
)

type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type SearchOptions struct {
	Query            string
	Type             string
	Limit            int
	Near             *Point
	UserID           string
	IncludeExternal  bool
	PrivateInput     bool
	ConsentToken     string
	ConsentConfirmed bool
}

type Result struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Subtype    string   `json:"subtype,omitempty"`
	Lat        float64  `json:"lat"`
	Lng        float64  `json:"lng"`
	Similarity float64  `json:"similarity,omitempty"`
	DistanceM  *float64 `json:"distance_m,omitempty"`
	Source     Source   `json:"source"`

	// match is how the name matches the query; it ranks local results
	// (rankLocalResults) and is not part of the response.
	match matchKind
}

type SearchResult struct {
	Results        []Result        `json:"results"`
	Count          int             `json:"count"`
	LocalStatus    LocalStatus     `json:"local_status"`
	ExternalStatus ExternalStatus  `json:"external_status"`
	Quota          *QuotaState     `json:"rate_limit,omitempty"`
	ConsentRequest *ConsentRequest `json:"consent_request,omitempty"`
}

type QuotaState struct {
	Status         QuotaStatus `json:"status"`
	LimitPerHour   int         `json:"limit_per_hour,omitempty"`
	Remaining      int         `json:"remaining,omitempty"`
	ResetAt        time.Time   `json:"reset_at,omitempty"`
	BlockingReason string      `json:"blocking_reason,omitempty"`
	Used           bool        `json:"-"`
}

type ConsentRequest struct {
	Reason string `json:"reason"`
}

type LocalSearcher interface {
	SearchLocal(context.Context, SearchOptions) ([]Result, error)
}

type ForwardSearcher interface {
	ForwardSearch(context.Context, SearchOptions) ([]Result, error)
}

// QuotaLimiter checks and consumes external geocoding quota.
type QuotaLimiter interface {
	Check(ctx context.Context, userID string) QuotaState
	Allow(ctx context.Context, userID string) QuotaState
}

type ServiceConfig struct {
	Local        LocalSearcher
	External     ForwardSearcher
	Policy       ExternalPolicy
	Cache        *Cache
	Quota        *Limiter
	QuotaLimiter QuotaLimiter
}

type Service struct {
	local    LocalSearcher
	external ForwardSearcher
	policy   ExternalPolicy
	cache    *Cache
	quota    QuotaLimiter
}

func NewService(cfg ServiceConfig) *Service {
	policy := cfg.Policy
	if policy == "" {
		policy = ExternalPolicyDisabled
	}
	quota := cfg.QuotaLimiter
	if quota == nil {
		quota = NewLimiterQuotaAdapter(cfg.Quota)
	}
	return &Service{
		local:    cfg.Local,
		external: cfg.External,
		policy:   policy,
		cache:    cfg.Cache,
		quota:    quota,
	}
}

func (s *Service) Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	opts = normalizeOptions(opts)
	out := SearchResult{
		LocalStatus:    LocalStatusAvailable,
		ExternalStatus: ExternalStatusSkipped,
	}

	if s.local != nil && opts.Type != "external" {
		results, err := s.local.SearchLocal(ctx, opts)
		if err != nil {
			out.LocalStatus = LocalStatusUnavailable
		} else {
			out.Results = append(out.Results, results...)
		}
	} else if opts.Type != "external" {
		out.LocalStatus = LocalStatusUnavailable
	}

	if opts.IncludeExternal && (opts.Type == "all" || opts.Type == "external" || opts.Type == "place") {
		external, status, quota, consent := s.searchExternal(ctx, opts)
		out.ExternalStatus = status
		out.Quota = quota
		out.ConsentRequest = consent
		out.Results = append(out.Results, external...)
	}

	if out.Results == nil {
		out.Results = []Result{}
	}
	out.Count = len(out.Results)
	return out, nil
}

func (s *Service) searchExternal(ctx context.Context, opts SearchOptions) ([]Result, ExternalStatus, *QuotaState, *ConsentRequest) {
	switch s.policy {
	case ExternalPolicyDisabled:
		if opts.PrivateInput {
			return nil, ExternalStatusSkippedByPrivacyPolicy, nil, nil
		}
		return nil, ExternalStatusDisabled, nil, nil
	case ExternalPolicyManualConfirm:
		if s.external == nil {
			return nil, ExternalStatusUnconfigured, quotaPtr(s.quota.Check(ctx, opts.UserID)), nil
		}
		if !opts.ConsentConfirmed {
			return nil, ExternalStatusRequiresUserConfirmation, quotaPtr(s.quota.Check(ctx, opts.UserID)), &ConsentRequest{Reason: "external_lookup"}
		}
	case ExternalPolicyAllowed:
	default:
		return nil, ExternalStatusDisabled, nil, nil
	}

	if s.external == nil {
		return nil, ExternalStatusUnconfigured, quotaPtr(s.quota.Check(ctx, opts.UserID)), nil
	}

	key := externalCacheKey(opts)
	if cached, ok := s.cache.get(key); ok {
		quota := s.quota.Check(ctx, opts.UserID)
		return cached, ExternalStatusCached, quotaPtr(quota), nil
	}

	quota := s.quota.Allow(ctx, opts.UserID)
	if quota.Status == QuotaStatusRateLimited {
		return nil, ExternalStatusRateLimited, &quota, nil
	}

	results, err := s.external.ForwardSearch(ctx, opts)
	if err != nil {
		return nil, ExternalStatusUnreachable, &quota, nil
	}
	for i := range results {
		if results[i].Source == "" {
			results[i].Source = SourceExternal
		}
	}
	s.cache.set(key, results)
	return results, ExternalStatusAvailable, &quota, nil
}

func quotaPtr(state QuotaState) *QuotaState {
	return &state
}

func normalizeOptions(opts SearchOptions) SearchOptions {
	// NFC, the form map data names use, so a decomposed "o" plus combining
	// diaeresis matches a stored precomposed letter.
	opts.Query = norm.NFC.String(strings.TrimSpace(opts.Query))
	if opts.Type == "" {
		opts.Type = "all"
	}
	switch opts.Type {
	case "all", "street", "place", "external":
	default:
		opts.Type = "all"
	}
	if opts.Limit <= 0 {
		opts.Limit = 20
	}
	if opts.Limit > 100 {
		opts.Limit = 100
	}
	return opts
}

func externalCacheKey(opts SearchOptions) string {
	scope := "global"
	if opts.UserID != "" {
		scope = "user:" + opts.UserID
	}
	near := ""
	if opts.Near != nil {
		near = fmt.Sprintf("%.5f,%.5f", opts.Near.Lat, opts.Near.Lng)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		scope,
		strings.ToLower(strings.TrimSpace(opts.Query)),
		opts.Type,
		near,
		fmt.Sprintf("%d", opts.Limit),
	}, "|")))
	return hex.EncodeToString(sum[:])
}

type Queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type LocalDBSearcher struct {
	DB Queryer
}

func NewLocalDBSearcher(db Queryer) *LocalDBSearcher {
	return &LocalDBSearcher{DB: db}
}

func (s *LocalDBSearcher) SearchLocal(ctx context.Context, opts SearchOptions) ([]Result, error) {
	if s == nil || s.DB == nil {
		return []Result{}, nil
	}
	opts = normalizeOptions(opts)
	streets := opts.Type == "all" || opts.Type == "street"
	places := opts.Type == "all" || opts.Type == "place"
	runes := utf8.RuneCountInString(opts.Query)
	var results []Result

	// Exact and prefix matches come from the name btree indexes and are
	// cheap for any query length.
	if streets {
		query, args := buildStreetNameQuery(opts)
		found, err := s.queryStreets(ctx, query, args)
		if err != nil {
			return nil, err
		}
		results = append(results, found...)
	}
	if places {
		query, args := buildPlaceNameQuery(opts)
		found, err := s.queryPlaces(ctx, query, args)
		if err != nil {
			return nil, err
		}
		results = append(results, found...)

		// Places that contain the query as a whole word ("Bad Example" for
		// "Example") rank with the prefix matches, so the place similarity
		// query runs even when prefix matches already fill the limit.
		if runes >= minPlaceSimilarRunes {
			query, args := buildPlaceSearchQuery(opts)
			found, err := s.queryPlaces(ctx, query, args)
			if err != nil {
				return nil, err
			}
			results = append(results, found...)
		}
	}

	// Similar street names rank behind every exact, prefix and whole-word
	// match, so they only run when those leave room in the result.
	if streets && runes >= minStreetSimilarRunes && countRankedAbove(results, matchSimilar) < opts.Limit {
		query, args := buildStreetSearchQuery(opts)
		found, err := s.queryStreets(ctx, query, args)
		if err != nil {
			return nil, err
		}
		results = append(results, found...)
	}

	// Each query returns up to Limit rows; merge them into one ranking so an
	// exact place is not listed behind street matches and the response
	// honours Limit.
	return rankLocalResults(results, opts.Limit), nil
}

func countRankedAbove(results []Result, kind matchKind) int {
	n := 0
	for _, r := range results {
		if r.match < kind {
			n++
		}
	}
	return n
}

func (s *LocalDBSearcher) queryStreets(ctx context.Context, query string, args []any) ([]Result, error) {
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []Result
	for rows.Next() {
		r := Result{Type: "street", Source: SourceLocal}
		if err := rows.Scan(&r.Name, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.DistanceM, &r.match); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

func (s *LocalDBSearcher) queryPlaces(ctx context.Context, query string, args []any) ([]Result, error) {
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []Result
	for rows.Next() {
		r := Result{Source: SourceLocal}
		if err := rows.Scan(&r.Name, &r.Type, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.match); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

// matchKind says how a local result's name matches the query. Lower kinds
// rank first.
type matchKind int

const (
	// matchExact: the name equals the query, ignoring case.
	matchExact matchKind = iota
	// matchPrefix: the name starts with the query, ignoring case, or (places
	// only) contains it as a whole word.
	matchPrefix
	// matchSimilar: the name is similar to the query (trigram similarity).
	matchSimilar
)

// Similar names come from the trigram indexes. A query of n characters has
// n+1 trigrams, and a name passes the default similarity threshold (0.3)
// with two shared trigrams up to five characters and three up to eight, so
// for short queries the index finds every name with a word that starts with
// the same two or three letters. On a large map extract that is hundreds of
// thousands of street names (seconds to tens of seconds without cache), but
// only tens of thousands of place names (well below a second).
const (
	// minPlaceSimilarRunes: from four characters the place similarity query
	// always runs; it finds the places that contain the query as a whole
	// word, and a typo in the last letter still matches.
	minPlaceSimilarRunes = 4
	// minStreetSimilarRunes: similar street names only from six characters,
	// and only when the result has room left.
	minStreetSimilarRunes = 6
)

// rankLocalResults orders street and place matches and returns at most limit
// results. Exact name matches come first, then prefix and whole-word matches,
// then similar names. Within each group a higher similarity ranks first; on
// equal similarity places come before streets, and of two streets the nearer
// one comes first when the search had a reference point (places carry no
// distance). The sort is stable, so equal results keep the query order
// (larger places first among places of the same name).
func rankLocalResults(results []Result, limit int) []Result {
	ranked := slices.Clone(results)
	slices.SortStableFunc(ranked, func(a, b Result) int {
		if c := cmp.Compare(a.match, b.match); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Similarity, a.Similarity); c != 0 {
			return c
		}
		if aStreet, bStreet := a.Type == "street", b.Type == "street"; aStreet != bStreet {
			if aStreet {
				return 1
			}
			return -1
		}
		if a.DistanceM != nil && b.DistanceM != nil {
			return cmp.Compare(*a.DistanceM, *b.DistanceM)
		}
		return 0
	})
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	if ranked == nil {
		ranked = []Result{}
	}
	return ranked
}

// Name conditions shared by the queries. $1 is the query. They compare
// lower(name) in the "C" collation, the leading column of the name btree
// indexes (idx_osm_ways_name_lower, idx_osm_pois_place_name_lower), so they
// work in every database collation and with prepared statements. Byte order
// in "C" is code point order for UTF-8, the encoding the map data needs, so
// every name that starts with the query sorts below the query followed by
// U+10FFFF (chr(1114111)), the highest code point.
const (
	namePrefixRange = `lower(name) COLLATE "C" >= lower($1) AND lower(name) COLLATE "C" < lower($1) || chr(1114111)`
	// distinctPrefixNames lists each distinct name in the prefix range once,
	// read from the index in key order.
	distinctPrefixNames = `SELECT DISTINCT lower(name) COLLATE "C" AS lname, name
	                       FROM %s
	                       WHERE name IS NOT NULL AND %s` + namePrefixRange
)

// placeCategories are the osm_pois categories the place search covers; the
// partial index idx_osm_pois_place_name_lower has the same filter.
const placeCategories = `category IN ('settlement', 'summit', 'pass')`

// placeSizeRank lists cities, towns and villages before smaller places.
const placeSizeRank = `CASE subtype WHEN 'city' THEN 0 WHEN 'town' THEN 1 WHEN 'village' THEN 2 ELSE 3 END`

// buildStreetNameQuery returns the streets whose name equals or starts with
// the query. The distinct names come from an index-only scan and are ranked
// first (exact before prefix, then similarity, scored once per name); only
// the chosen names fetch their ways: in osm_id order, or the nearest ones
// when the search has a reference point.
func buildStreetNameQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	names := `
				WITH names AS (
				    SELECT lname, name,
				           CASE WHEN lname = lower($1) THEN 0 ELSE 1 END AS match_kind,
				           similarity(name, $1) AS sim
				    FROM (` + fmt.Sprintf(distinctPrefixNames, "osm_ways", "") + `) d
				    ORDER BY match_kind, sim DESC, name
				    LIMIT %s
				)`
	if opts.Near != nil {
		return fmt.Sprintf(names, "$4") + `
				SELECT n.name, w.highway,
				       ST_Y(ST_Centroid(w.geom)) AS lat, ST_X(ST_Centroid(w.geom)) AS lng,
				       n.sim,
				       ST_Distance(w.geom::geography, ST_Point($2,$3)::geography) AS dist_m,
				       n.match_kind
				FROM names n
				CROSS JOIN LATERAL (
				    SELECT highway, geom, osm_id
				    FROM osm_ways
				    WHERE name IS NOT NULL AND lower(name) COLLATE "C" = n.lname AND name = n.name
				    ORDER BY geom <-> ST_SetSRID(ST_MakePoint($2,$3), 4326), osm_id
				    LIMIT $4
				) w
				ORDER BY n.match_kind, n.sim DESC, dist_m, n.name, w.osm_id
				LIMIT $4`, []any{opts.Query, opts.Near.Lng, opts.Near.Lat, opts.Limit}
	}
	return fmt.Sprintf(names, "$2") + `
				SELECT n.name, w.highway,
				       ST_Y(ST_Centroid(w.geom)) AS lat, ST_X(ST_Centroid(w.geom)) AS lng,
				       n.sim, NULL::float8 AS dist_m, n.match_kind
				FROM names n
				CROSS JOIN LATERAL (
				    SELECT highway, geom, osm_id
				    FROM osm_ways
				    WHERE name IS NOT NULL AND lower(name) COLLATE "C" = n.lname AND name = n.name
				    ORDER BY osm_id
				    LIMIT $2
				) w
				ORDER BY n.match_kind, n.sim DESC, n.name, w.osm_id
				LIMIT $2`, []any{opts.Query, opts.Limit}
}

// buildPlaceNameQuery returns the places whose name equals or starts with
// the query, exact matches first and the best similarity next. Places that
// share a name list cities, towns and villages before smaller places.
func buildPlaceNameQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	return `
			WITH names AS (
			    SELECT lname, name,
			           CASE WHEN lname = lower($1) THEN 0 ELSE 1 END AS match_kind,
			           similarity(name, $1) AS sim
			    FROM (` + fmt.Sprintf(distinctPrefixNames, "osm_pois", placeCategories+" AND ") + `) d
			    ORDER BY match_kind, sim DESC, name
			    LIMIT $2
			)
			SELECT n.name, p.category, p.subtype, p.lat, p.lng, n.sim, n.match_kind
			FROM names n
			CROSS JOIN LATERAL (
			    SELECT category, subtype,
			           ST_Y(ST_Centroid(geom)) AS lat, ST_X(ST_Centroid(geom)) AS lng,
			           ` + placeSizeRank + ` AS size_rank,
			           osm_id
			    FROM osm_pois
			    WHERE name IS NOT NULL AND ` + placeCategories + `
			      AND lower(name) COLLATE "C" = n.lname AND name = n.name
			    ORDER BY size_rank, osm_id
			    LIMIT $2
			) p
			ORDER BY n.match_kind, n.sim DESC, p.size_rank, n.name, p.osm_id
			LIMIT $2`, []any{opts.Query, opts.Limit}
}

// buildStreetSearchQuery returns streets with a name similar to the query
// that does not start with it (buildStreetNameQuery covers those).
func buildStreetSearchQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	if opts.Near != nil {
		return `
				SELECT name, highway,
				       ST_Y(ST_Centroid(geom)) AS lat, ST_X(ST_Centroid(geom)) AS lng,
				       similarity(name, $1) AS sim,
				       ST_Distance(geom::geography, ST_Point($2,$3)::geography) AS dist_m,
				       2 AS match_kind
				FROM osm_ways
				WHERE name % $1 AND name IS NOT NULL
				  AND NOT (` + namePrefixRange + `)
				ORDER BY geom::geography <-> ST_Point($2,$3)::geography, osm_id
				LIMIT $4`, []any{opts.Query, opts.Near.Lng, opts.Near.Lat, opts.Limit}
	}
	return `
				SELECT name, highway,
				       ST_Y(ST_Centroid(geom)) AS lat, ST_X(ST_Centroid(geom)) AS lng,
				       similarity(name, $1) AS sim,
				       NULL::float8 AS dist_m,
				       2 AS match_kind
				FROM osm_ways
				WHERE name % $1 AND name IS NOT NULL
				  AND NOT (` + namePrefixRange + `)
				ORDER BY similarity(name, $1) DESC, osm_id
				LIMIT $2`, []any{opts.Query, opts.Limit}
}

// buildPlaceSearchQuery returns places with a name similar to the query
// that does not start with it (buildPlaceNameQuery covers those). A place
// whose name contains the query as a whole word (strict word similarity 1,
// "Bad Example" for "Example") ranks with the prefix matches; the others
// are similar names.
func buildPlaceSearchQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	return `
			SELECT name, category, subtype,
			       ST_Y(ST_Centroid(geom)) AS lat, ST_X(ST_Centroid(geom)) AS lng,
			       similarity(name, $1) AS sim,
			       CASE WHEN strict_word_similarity($1, name) = 1 THEN 1 ELSE 2 END AS match_kind
			FROM osm_pois
			WHERE name % $1 AND name IS NOT NULL
			  AND ` + placeCategories + `
			  AND NOT (` + namePrefixRange + `)
			ORDER BY match_kind, similarity(name, $1) DESC, ` + placeSizeRank + `, osm_id
			LIMIT $2`, []any{opts.Query, opts.Limit}
}
