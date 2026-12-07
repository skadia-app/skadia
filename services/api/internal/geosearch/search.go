package geosearch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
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
	// streetCapped: a street name filled its segment budget
	// (streetSegmentsPerName), so it may have more streets than it returned.
	streetCapped := false

	// Exact and prefix matches come from the name btree indexes and are
	// cheap for any query length.
	if streets {
		query, args := buildStreetNameQuery(opts)
		found, capped, err := s.queryStreets(ctx, query, args, streetSegmentsPerName(opts.Limit))
		if err != nil {
			return nil, err
		}
		results = append(results, found...)
		streetCapped = capped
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
	// match and are the most expensive query (seconds for common names), so
	// they only run when those leave room in the result and the search found
	// neither an exact match nor a name with more segments than were read.
	// An exact match means the user typed a full name; a name that filled its
	// segment budget has more streets than the result shows. In both cases
	// typo candidates add little. Merging street segments leaves room in the
	// result more often than listing every segment did, so without this
	// check a full street name such as "Example Street" would search similar
	// names although it found its street.
	if streets && runes >= minStreetSimilarRunes && !streetCapped &&
		countRankedAbove(results, matchMajorPlace) == 0 &&
		countRankedAbove(results, matchSimilar) < opts.Limit {
		query, args := buildStreetSearchQuery(opts)
		found, _, err := s.queryStreets(ctx, query, args, streetSegmentsPerName(opts.Limit))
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

// streetSegment is one osm_ways row of a street result before
// collapseStreetSegments merges the segments of one street.
type streetSegment struct {
	result  Result
	osmID   int64
	lengthM float64
	// box is the segment's bounding box in degrees.
	box bbox
	// near lists the returned segments of the same name and a lower osm_id
	// within streetSegmentGapM.
	near []int64
}

// bbox is a bounding box in degrees.
type bbox struct {
	minLng, minLat, maxLng, maxLat float64
}

func (b bbox) union(o bbox) bbox {
	return bbox{min(b.minLng, o.minLng), min(b.minLat, o.minLat), max(b.maxLng, o.maxLng), max(b.maxLat, o.maxLat)}
}

// diagonalM is the box diagonal in metres, on a sphere; precise enough for
// the few kilometres of maxStreetExtentM.
func (b bbox) diagonalM() float64 {
	const mPerDeg = 111320.0
	dy := (b.maxLat - b.minLat) * mPerDeg
	dx := (b.maxLng - b.minLng) * mPerDeg * math.Cos((b.minLat+b.maxLat)/2*math.Pi/180)
	return math.Hypot(dx, dy)
}

// queryStreets runs a street query (streetSegmentsQuery) and merges the
// segments of each street. capped reports whether a name returned
// perName segments, the most the query reads for one name.
func (s *LocalDBSearcher) queryStreets(ctx context.Context, query string, args []any, perName int) (results []Result, capped bool, err error) {
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var segments []streetSegment
	perNameCount := map[string]int{}
	for rows.Next() {
		seg := streetSegment{result: Result{Type: "street", Source: SourceLocal}}
		r := &seg.result
		b := &seg.box
		if err := rows.Scan(&r.Name, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.DistanceM, &r.match,
			&seg.osmID, &seg.lengthM, &b.minLng, &b.minLat, &b.maxLng, &b.maxLat, &seg.near); err != nil {
			return nil, false, err
		}
		segments = append(segments, seg)
		perNameCount[r.Name]++
		if perNameCount[r.Name] >= perName {
			capped = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return collapseStreetSegments(segments), capped, nil
}

// collapseStreetSegments merges the segments of one street into one result.
// A street is mapped as several ways; segments of the same name belong to one
// street when they are connected by a chain of segments less than
// streetSegmentGapM apart, so the same name in another town stays a separate
// result. A chain stops growing where it would span more than
// maxStreetExtentM, so one long chain of same-named streets through
// neighbouring villages does not swallow all of them. The streets keep the
// order of their first segment. A street takes position (the middle of its
// longest segment, where the map shows its pin) and road type from its
// longest segment, and the distance of its nearest segment to the reference
// point; the pin can therefore lie farther away than the listed distance.
func collapseStreetSegments(segments []streetSegment) []Result {
	index := make(map[int64]int, len(segments))
	for i, seg := range segments {
		index[seg.osmID] = i
	}
	parent := make([]int, len(segments))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	// box[root] is the bounding box of the segments merged so far.
	box := make([]bbox, len(segments))
	for i, seg := range segments {
		box[i] = seg.box
	}
	for i, seg := range segments {
		for _, id := range seg.near {
			j, ok := index[id]
			if !ok {
				continue
			}
			a, b := find(i), find(j)
			if a == b {
				continue
			}
			merged := box[a].union(box[b])
			if merged.diagonalM() > maxStreetExtentM {
				continue
			}
			// The lower index becomes the root, so a street is the
			// component of its first segment.
			root := min(a, b)
			parent[max(a, b)] = root
			box[root] = merged
		}
	}

	slot := make(map[int]int, len(segments))
	var results []Result
	var longest []float64
	for i, seg := range segments {
		root := find(i)
		k, ok := slot[root]
		if !ok {
			slot[root] = len(results)
			results = append(results, seg.result)
			longest = append(longest, seg.lengthM)
			continue
		}
		r := &results[k]
		if seg.lengthM > longest[k] {
			longest[k] = seg.lengthM
			r.Subtype, r.Lat, r.Lng = seg.result.Subtype, seg.result.Lat, seg.result.Lng
		}
		if d := seg.result.DistanceM; d != nil && (r.DistanceM == nil || *d < *r.DistanceM) {
			r.DistanceM = d
		}
	}
	return results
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
	// matchMajorPlace: a city or town whose name starts with the query or
	// contains it as a whole word ("Bad Example" for "Example"). It ranks
	// before smaller places and streets that only start with the query.
	matchMajorPlace
	// matchPrefix: the name starts with the query, ignoring case, or (places
	// only) contains it as a whole word.
	matchPrefix
	// matchSimilar: the name is similar to the query (trigram similarity).
	matchSimilar
)

// sql returns the kind as an SQL literal, for the match_kind columns.
func (k matchKind) sql() string {
	return strconv.Itoa(int(k))
}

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

// A street is mapped as many ways (a single village street can be a dozen
// segments). Segments of one name less than streetSegmentGapM apart belong to
// the same street. In the map data, segments of one street lie within a few
// hundred metres of each other, while streets of the same name in
// neighbouring villages are usually more than a kilometre apart.
const streetSegmentGapM = 1000

// maxStreetExtentM bounds the bounding box diagonal of one merged street.
// Long streets through a town stay well below it; a chain of same-named
// streets through several villages stops merging at it.
const maxStreetExtentM = 5000

// streetSegmentsPerName bounds how many segments of one name a street query
// reads, so a common name (tens of thousands of segments) costs the same as a
// rare one. The merged streets are fewer than the segments: a name with
// many segments in one town (a long street, or a common name in a city) can
// return fewer separate streets than exist elsewhere, and segments of one
// street that are not all read can come back as two streets. With a
// reference point the budget goes to the nearest segments, which usually
// belong to the one or two nearest streets of that name; the farther streets
// of the name are then missing, which suits a search around a point. Reading
// further segments until limit streets are found would make the cost of a
// common name unbounded again.
func streetSegmentsPerName(limit int) int {
	return min(max(4*limit, 20), 40)
}

// rankLocalResults orders street and place matches and returns at most limit
// results. Exact name matches come first, then cities and towns that start
// with the query or contain it as a whole word, then the other prefix and
// whole-word matches, then similar names. Within each group a higher
// similarity ranks first; on equal similarity places come before streets,
// and of two streets the nearer one comes first when the search had a
// reference point (places carry no distance). The sort is stable, so equal
// results keep the query order (larger places first among places of the
// same name).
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

// majorPlace selects the places that rank as matchMajorPlace: cities and
// towns. Villages do not; a village that contains the query as a word
// ("Lower Example") is no better a match than a village that starts with it
// ("Exampleton").
const majorPlace = `category = 'settlement' AND subtype IN ('city', 'town')`

// exactOrPrefixKind is the match kind of a name in the prefix range of the
// query, from its lower-case form lname.
var exactOrPrefixKind = `CASE WHEN lname = lower($1) THEN ` + matchExact.sql() + ` ELSE ` + matchPrefix.sql() + ` END`

// buildStreetNameQuery returns the segments of the streets whose name equals
// or starts with the query. The distinct names come from an index-only scan
// and are ranked first (exact before prefix, then similarity, scored once
// per name); only the chosen names fetch their segments (see
// streetSegmentsQuery).
func buildStreetNameQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	return streetSegmentsQuery(opts, `
				SELECT lname, name,
				       `+exactOrPrefixKind+` AS match_kind,
				       similarity(name, $1) AS sim
				FROM (`+fmt.Sprintf(distinctPrefixNames, "osm_ways", "")+`) d
				ORDER BY match_kind, sim DESC, name
				LIMIT {limit}`)
}

// buildStreetSearchQuery returns the segments of the streets with a name
// similar to the query that does not start with it (buildStreetNameQuery
// covers those), the most similar names first. With a reference point the
// names are still chosen by similarity, and each name reads its segments
// nearest first; the final ranking also orders by similarity before
// distance, so a nearer but less similar name could not rank higher anyway.
func buildStreetSearchQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	return streetSegmentsQuery(opts, `
				SELECT lower(name) COLLATE "C" AS lname, name,
				       `+matchSimilar.sql()+` AS match_kind,
				       similarity(name, $1) AS sim
				FROM (SELECT DISTINCT name
				      FROM osm_ways
				      WHERE name % $1 AND name IS NOT NULL
				        AND NOT (`+namePrefixRange+`)) d
				ORDER BY sim DESC, name
				LIMIT {limit}`)
}

// streetSegmentsQuery completes a street query. names selects up to limit
// street names (columns lname, name, match_kind, sim) and contains {limit}
// for the limit parameter. Each name reads at most streetSegmentsPerName
// segments with the name index: in osm_id order, or the nearest ones when the
// search has a reference point. Every segment lists the segments of its name
// with a lower osm_id within streetSegmentGapM, for collapseStreetSegments
// (the pairs are joined within a name only); the bounding box test (the gap
// in degrees, wider in longitude away from the equator) skips the distance
// for segments far apart. The length comes from osm_ways.length_m, computed
// on import, and from the geometry where it is missing.
func streetSegmentsQuery(opts SearchOptions, names string) (string, []any) {
	limitParam, segmentsParam := "$2", "$3"
	order, dist := `osm_id`, `NULL::float8`
	args := []any{opts.Query, opts.Limit, streetSegmentsPerName(opts.Limit)}
	if opts.Near != nil {
		limitParam, segmentsParam = "$4", "$5"
		order = `geom <-> ST_SetSRID(ST_MakePoint($2,$3), 4326), osm_id`
		dist = `ST_Distance(w.geom::geography, ST_Point($2,$3)::geography)`
		args = []any{opts.Query, opts.Near.Lng, opts.Near.Lat, opts.Limit, streetSegmentsPerName(opts.Limit)}
	}
	gap := strconv.Itoa(streetSegmentGapM)
	return `
				WITH names AS (` + strings.ReplaceAll(names, "{limit}", limitParam) + `
				),
				segs AS MATERIALIZED (
				    SELECT n.lname, n.name, n.match_kind, n.sim,
				           w.osm_id, w.highway, w.geom, w.length_m,
				           w.geom::geography AS geog,
				           ST_Expand(w.geom,
				                     ` + gap + ` / (111320 * cos(radians(least(abs(ST_Y(ST_StartPoint(w.geom))), 80)))),
				                     ` + gap + ` / 111320.0) AS box,
				           ` + dist + ` AS dist_m
				    FROM names n
				    CROSS JOIN LATERAL (
				        SELECT osm_id, highway, geom, length_m
				        FROM osm_ways
				        WHERE name IS NOT NULL AND lower(name) COLLATE "C" = n.lname AND name = n.name
				        ORDER BY ` + order + `
				        LIMIT ` + segmentsParam + `
				    ) w
				),
				neighbours AS (
				    SELECT s.osm_id, array_agg(o.osm_id) AS ids
				    FROM segs s
				    JOIN segs o ON o.lname = s.lname AND o.name = s.name AND o.osm_id < s.osm_id
				    WHERE o.geom && s.box
				      AND ST_DWithin(o.geog, s.geog, ` + gap + `, false)
				    GROUP BY s.osm_id
				)
				SELECT s.name, s.highway,
				       ST_Y(ST_Centroid(s.geom)) AS lat, ST_X(ST_Centroid(s.geom)) AS lng,
				       s.sim, s.dist_m, s.match_kind, s.osm_id,
				       COALESCE(s.length_m, ST_Length(s.geog)) AS length_m,
				       ST_XMin(s.geom), ST_YMin(s.geom), ST_XMax(s.geom), ST_YMax(s.geom),
				       COALESCE(n.ids, '{}') AS near
				FROM segs s
				LEFT JOIN neighbours n ON n.osm_id = s.osm_id
				ORDER BY s.match_kind, s.sim DESC, s.name, s.dist_m, s.osm_id`, args
}

// buildPlaceNameQuery returns the places whose name equals or starts with
// the query, exact matches first, then cities and towns, then the best
// similarity. Places that share a name list cities, towns and villages
// before smaller places. The names come from two branches: the best names
// by similarity (an index-only scan), and the best names of cities and
// towns, which a broad query ("Saint") would otherwise cut behind many more
// similar village names before their size is known. The second branch reads
// the rows of the prefix range from the table to check their size; for a
// two-letter query that is a few thousand rows, tens of milliseconds.
func buildPlaceNameQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	return `
			WITH names AS (
			    (SELECT lname, name,
			            ` + exactOrPrefixKind + ` AS match_kind,
			            similarity(name, $1) AS sim
			     FROM (` + fmt.Sprintf(distinctPrefixNames, "osm_pois", placeCategories+" AND ") + `) d
			     ORDER BY match_kind, sim DESC, name
			     LIMIT $2)
			    UNION
			    (SELECT lname, name,
			            ` + exactOrPrefixKind + ` AS match_kind,
			            similarity(name, $1) AS sim
			     FROM (` + fmt.Sprintf(distinctPrefixNames, "osm_pois", placeCategories+" AND "+majorPlace+" AND ") + `) d
			     ORDER BY match_kind, sim DESC, name
			     LIMIT $2)
			)
			SELECT n.name, p.category, p.subtype, p.lat, p.lng, n.sim,
			       CASE WHEN n.match_kind = ` + matchPrefix.sql() + ` AND p.major
			            THEN ` + matchMajorPlace.sql() + ` ELSE n.match_kind END AS match_kind
			FROM names n
			CROSS JOIN LATERAL (
			    SELECT category, subtype,
			           ST_Y(ST_Centroid(geom)) AS lat, ST_X(ST_Centroid(geom)) AS lng,
			           ` + placeSizeRank + ` AS size_rank,
			           (` + majorPlace + `) AS major,
			           osm_id
			    FROM osm_pois
			    WHERE name IS NOT NULL AND ` + placeCategories + `
			      AND lower(name) COLLATE "C" = n.lname AND name = n.name
			    ORDER BY size_rank, osm_id
			    LIMIT $2
			) p
			ORDER BY match_kind, n.sim DESC, p.size_rank, n.name, p.osm_id
			LIMIT $2`, []any{opts.Query, opts.Limit}
}

// buildPlaceSearchQuery returns places with a name similar to the query
// that does not start with it (buildPlaceNameQuery covers those). A place
// whose name contains the query as a whole word (strict word similarity 1,
// "Bad Example" for "Example") ranks with the prefix matches, a city or town
// before them; the others are similar names.
func buildPlaceSearchQuery(opts SearchOptions) (string, []any) {
	opts = normalizeOptions(opts)
	return `
			SELECT name, category, subtype,
			       ST_Y(ST_Centroid(geom)) AS lat, ST_X(ST_Centroid(geom)) AS lng,
			       similarity(name, $1) AS sim,
			       CASE WHEN strict_word_similarity($1, name) < 1 THEN ` + matchSimilar.sql() + `
			            WHEN ` + majorPlace + ` THEN ` + matchMajorPlace.sql() + `
			            ELSE ` + matchPrefix.sql() + ` END AS match_kind
			FROM osm_pois
			WHERE name % $1 AND name IS NOT NULL
			  AND ` + placeCategories + `
			  AND NOT (` + namePrefixRange + `)
			ORDER BY match_kind, similarity(name, $1) DESC, ` + placeSizeRank + `, osm_id
			LIMIT $2`, []any{opts.Query, opts.Limit}
}
