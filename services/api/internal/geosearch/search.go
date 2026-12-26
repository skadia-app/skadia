package geosearch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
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
	// Lang is the language for online results (de, en, fr, it or es); ""
	// leaves the choice to the online service.
	Lang string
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
	Area       *Area    `json:"area,omitempty"`

	// match is how the name matches the query; it ranks local results
	// (rankLocalResults) and is not part of the response, like population
	// (of a place, 0 when unknown) and osmID (of a place, or the lowest of
	// the segments of a street), which also rank them.
	match              matchKind
	population         int64
	osmID              int64
	referenceDistanceM *float64 // distance to the original reference while ranking by locality
}

type SearchResult struct {
	Results        []Result        `json:"results"`
	Count          int             `json:"count"`
	LocalStatus    LocalStatus     `json:"local_status"`
	ExternalStatus ExternalStatus  `json:"external_status"`
	Quota          *QuotaState     `json:"rate_limit,omitempty"`
	ConsentRequest *ConsentRequest `json:"consent_request,omitempty"`
	// Online reports whether online search is on for the user and whether
	// this local search suggests it (local requests only).
	Online *OnlineState `json:"online,omitempty"`
	// AddressDetected reports a house number or postcode in the query; the
	// local map data has neither.
	AddressDetected bool `json:"address_detected"`
	// ReferenceCountryCode is the country of the reference point, so a list
	// can leave out the country of results in the same country.
	ReferenceCountryCode string `json:"reference_country_code,omitempty"`
}

// OnlineState says whether online search is available to the user (Enabled)
// and whether the local results call for it (Suggested): the query holds an
// address part, its locality was not found, or no name matched well.
type OnlineState struct {
	Enabled   bool `json:"enabled"`
	Suggested bool `json:"suggested"`
}

type QuotaState struct {
	Status         QuotaStatus `json:"status"`
	LimitPerHour   int         `json:"limit_per_hour,omitempty"`
	Remaining      int         `json:"remaining,omitempty"`
	ResetAt        time.Time   `json:"reset_at"`
	BlockingReason string      `json:"blocking_reason,omitempty"`
	Used           bool        `json:"-"`
}

type ConsentRequest struct {
	Reason string `json:"reason"`
}

type LocalSearcher interface {
	SearchLocal(context.Context, SearchOptions) (LocalResult, error)
}

// LocalResult is the outcome of a local search.
type LocalResult struct {
	Results []Result
	// AddressDetected: the query holds a house number or postcode.
	AddressDetected bool
	// LocalityUnresolved: the query names a locality ("Street, Town") that
	// was not found or is ambiguous, so the results are not limited to it.
	LocalityUnresolved bool
	// ReferenceCountryCode is the country of the reference point.
	ReferenceCountryCode string
	// HasStrongMatch: a result matches exactly, by prefix or as a whole
	// word.
	HasStrongMatch bool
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
	// OnlineEnabled: online search is available on the instance and on for
	// the user; reported to the client with the local results.
	OnlineEnabled bool
}

type Service struct {
	local         LocalSearcher
	external      ForwardSearcher
	policy        ExternalPolicy
	cache         *Cache
	quota         QuotaLimiter
	onlineEnabled bool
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
		local:         cfg.Local,
		external:      cfg.External,
		policy:        policy,
		cache:         cfg.Cache,
		quota:         quota,
		onlineEnabled: cfg.OnlineEnabled,
	}
}

func (s *Service) Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	opts = normalizeOptions(opts)
	out := SearchResult{
		LocalStatus:    LocalStatusAvailable,
		ExternalStatus: ExternalStatusSkipped,
	}

	if opts.Type != "external" {
		var local LocalResult
		if s.local == nil {
			out.LocalStatus = LocalStatusUnavailable
		} else if res, err := s.local.SearchLocal(ctx, opts); err != nil {
			out.LocalStatus = LocalStatusUnavailable
		} else {
			local = res
			out.Results = append(out.Results, res.Results...)
			out.AddressDetected = res.AddressDetected
			out.ReferenceCountryCode = res.ReferenceCountryCode
		}
		out.Online = &OnlineState{
			Enabled: s.onlineEnabled,
			Suggested: s.onlineEnabled &&
				(local.AddressDetected || local.LocalityUnresolved || !local.HasStrongMatch),
		}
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
			return nil, ExternalStatusUnconfigured, new(s.quota.Check(ctx, opts.UserID)), nil
		}
		if !opts.ConsentConfirmed {
			return nil, ExternalStatusRequiresUserConfirmation, new(s.quota.Check(ctx, opts.UserID)), &ConsentRequest{Reason: "external_lookup"}
		}
	case ExternalPolicyAllowed:
	default:
		return nil, ExternalStatusDisabled, nil, nil
	}

	if s.external == nil {
		return nil, ExternalStatusUnconfigured, new(s.quota.Check(ctx, opts.UserID)), nil
	}

	key := externalCacheKey(opts)
	if cached, ok := s.cache.get(key); ok {
		quota := s.quota.Check(ctx, opts.UserID)
		return cached, ExternalStatusCached, new(quota), nil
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

// externalCacheKey identifies an online search. The reference point is
// rounded as the online searcher sends it (RoundOnlinePoint), so nearby
// reference points share an entry.
func externalCacheKey(opts SearchOptions) string {
	scope := "global"
	if opts.UserID != "" {
		scope = "user:" + opts.UserID
	}
	near := ""
	if opts.Near != nil {
		p := RoundOnlinePoint(*opts.Near)
		near = fmt.Sprintf("%.1f,%.1f", p.Lat, p.Lng)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		scope,
		strings.ToLower(strings.TrimSpace(opts.Query)),
		opts.Type,
		near,
		fmt.Sprintf("%d", opts.Limit),
		opts.Lang,
	}, "|")))
	return hex.EncodeToString(sum[:])
}

// RoundOnlinePoint rounds a reference point to one decimal (about 11 km)
// before it is sent to an online service: it only weighs results there, and
// the exact map position stays on the server.
func RoundOnlinePoint(p Point) Point {
	return Point{Lat: math.Round(p.Lat*10) / 10, Lng: math.Round(p.Lng*10) / 10}
}

// Queryer runs the search queries. Each query runs in its own read-only
// transaction (Begin) so it gets its own statement timeout; a pool begins a
// transaction, a transaction a savepoint.
type Queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Begin(context.Context) (pgx.Tx, error)
}

type LocalDBSearcher struct {
	DB Queryer
	// Areas describes the results and resolves localities; optional.
	Areas AreaResolver
}

func NewLocalDBSearcher(db Queryer) *LocalDBSearcher {
	return &LocalDBSearcher{DB: db}
}

// Time budget of one local search. Typing sends a search per pause, so a
// search must answer quickly even when a query is slow (a cold cache, a
// common name): every query gets what is left of searchBudget as statement
// timeout, and a query that runs out is dropped with its results while the
// others are kept. Exact and prefix queries use the name indexes and always
// run, with at least minIndexQueryBudget. Similarity queries and the query
// that connects the parts of a street (connectStreets) leave
// areaBudgetReserve for the areas of the results and only start with at
// least minSimilarQueryBudget; the place similarity query is cheap on its
// index and gets at most maxPlaceSimilarQueryBudget, so the search stays
// fast while the index is still being built after an upgrade.
const (
	searchBudget               = 1800 * time.Millisecond
	hardSearchLimit            = 2000 * time.Millisecond
	minQueryTimeout            = 50 * time.Millisecond
	minIndexQueryBudget        = 300 * time.Millisecond
	minSimilarQueryBudget      = 400 * time.Millisecond
	maxPlaceSimilarQueryBudget = 600 * time.Millisecond
	areaBudgetReserve          = 200 * time.Millisecond
)

// queryInput is the text one round of queries searches for.
type queryInput struct {
	text  string
	limit int
	// near is the reference point, nil for none.
	near      *Point
	reference *Point // original reference when near is a resolved locality
	// area restricts the results to a geometry (WKB, EPSG:4326), nil for
	// none.
	area []byte
	// streets and places select the kinds of results.
	streets, places bool
}

// localSearch is one SearchLocal call.
type localSearch struct {
	s *LocalDBSearcher
	// deadline ends the search budget (searchBudget); hard is the limit no
	// query or lookup runs past (hardSearchLimit).
	deadline, hard time.Time
}

func (l *localSearch) remaining() time.Duration {
	return time.Until(l.deadline)
}

func (l *localSearch) hardRemaining() time.Duration {
	return time.Until(l.hard)
}

// SearchLocal searches the street and place names of the local map data:
//
//  1. The whole query as a name, exact and prefix matches only (name
//     indexes). A name that itself ends in a number is found here.
//  2. Without a match, the query split into its address parts (parseQuery):
//     the name, limited to the area of a locality typed after a comma or a
//     postcode. A house number or postcode cannot be matched locally and is
//     reported as AddressDetected.
//  3. Similar names (trigram indexes) when nothing matched well and the
//     query holds no address parts.
//
// The results are ranked (rankLocalResults), cut to the limit and described
// with their area.
func (s *LocalDBSearcher) SearchLocal(ctx context.Context, opts SearchOptions) (LocalResult, error) {
	out := LocalResult{Results: []Result{}}
	if s == nil || s.DB == nil {
		return out, nil
	}
	opts = normalizeOptions(opts)
	start := time.Now()
	l := &localSearch{s: s, deadline: start.Add(searchBudget), hard: start.Add(hardSearchLimit)}
	in := queryInput{
		text:    opts.Query,
		limit:   opts.Limit,
		near:    opts.Near,
		streets: opts.Type == "all" || opts.Type == "street",
		places:  opts.Type == "all" || opts.Type == "place",
	}

	streets, places, err := l.nameQueries(ctx, in)
	if err != nil {
		return out, err
	}
	// localityResolved: the queries ranked by distance from the locality,
	// not from the reference point.
	localityResolved := false
	if len(streets.segments) == 0 && len(places) == 0 {
		if parsed := parseQuery(opts.Query); parsed != (parsedQuery{name: opts.Query}) {
			out.AddressDetected = parsed.addressDetected()
			in.text = parsed.name
			var localityPlaces []Result
			if parsed.locality != "" {
				found, area, ok := l.resolveLocality(ctx, parsed.locality, opts.Near)
				if ok {
					localityPlaces, in.area, localityResolved = found, area, true
					in.reference = opts.Near
					in.near = &Point{Lat: found[0].Lat, Lng: found[0].Lng}
				} else {
					out.LocalityUnresolved = true
				}
			}
			switch in.text {
			case "":
				// Only a locality (and postcode): the locality is the result.
				places = localityPlaces
			default:
				streets, places, err = l.nameQueries(ctx, in)
				if err != nil {
					return out, err
				}
			}
		}
	}

	if !out.AddressDetected && in.text != "" {
		runes := utf8.RuneCountInString(in.text)
		// Places that contain the query as a whole word ("Bad Example" for
		// "Example") rank with the prefix matches, so the place similarity
		// query runs even when prefix matches already fill the limit. On the
		// place name trigram index it takes milliseconds.
		if in.places && runes >= minPlaceSimilarRunes {
			found, err := l.queryPlaces(ctx, buildPlaceSearchQuery(in), true)
			if err != nil {
				return out, err
			}
			places = append(places, found...)
		}
		// Similar street names are the most expensive query (seconds for
		// common names), so they only run when nothing matched exactly, by
		// prefix or as a whole word. A street found by its name is such a
		// match.
		if in.streets && runes >= minStreetSimilarRunes && len(streets.segments) == 0 && !hasStrongMatch(places) {
			if streets, err = l.queryStreets(ctx, buildStreetSearchQuery(in), true); err != nil {
				return out, err
			}
		}
	}

	// After all other queries, so that it never takes their time.
	if err := l.connectStreets(ctx, in, &streets); err != nil {
		return out, err
	}
	results := append(collapseStreetSegments(streets.segments), places...)
	out.HasStrongMatch = hasStrongMatch(results)
	// Each query returns up to Limit rows; merge them into one ranking so an
	// exact place is not listed behind street matches and the response
	// honours Limit.
	out.Results = rankLocalResults(results, opts.Limit)
	if localityResolved {
		// The response reports the distance from the reference point, as
		// for every other search.
		for i := range out.Results {
			out.Results[i].DistanceM = out.Results[i].referenceDistanceM
			if opts.Near != nil && out.Results[i].Type == "street" {
				d := haversineM(*opts.Near, Point{Lat: out.Results[i].Lat, Lng: out.Results[i].Lng})
				out.Results[i].DistanceM = &d
			}
		}
	}
	l.describe(ctx, out.Results)
	if opts.Near != nil && s.Areas != nil {
		if actx, cancel, ok := l.areaContext(ctx); ok {
			if code, err := s.Areas.CountryCode(actx, *opts.Near); err == nil {
				out.ReferenceCountryCode = code
			}
			cancel()
		}
	}
	return out, nil
}

// hasStrongMatch reports a result that matches exactly, by prefix or as a
// whole word.
func hasStrongMatch(results []Result) bool {
	for _, r := range results {
		if r.match < matchSimilar {
			return true
		}
	}
	return false
}

// nameQueries runs the exact and prefix queries.
func (l *localSearch) nameQueries(ctx context.Context, in queryInput) (streets foundStreets, places []Result, err error) {
	if in.text == "" {
		return streets, nil, nil
	}
	if in.streets {
		if streets, err = l.queryStreets(ctx, buildStreetNameQuery(in), false); err != nil {
			return streets, nil, err
		}
	}
	if in.places {
		if places, err = l.queryPlaces(ctx, buildPlaceNameQuery(in), false); err != nil {
			return streets, nil, err
		}
	}
	return streets, places, nil
}

// maxLocalityPlaces is how many settlements of a locality name restrict the
// search: of several places of the same name the meant one is usually among
// the most prominent or the nearest.
const maxLocalityPlaces = 3

// resolveLocality finds the settlements a locality name means and the area
// they cover. ok is false when the locality is unknown, ambiguous (several
// names start with it), or cannot be resolved (no resolver, an error, no
// budget).
func (l *localSearch) resolveLocality(ctx context.Context, name string, near *Point) (places []Result, area []byte, ok bool) {
	if l.s.Areas == nil {
		return nil, nil, false
	}
	timeout := min(max(l.remaining(), minIndexQueryBudget), l.hardRemaining())
	if timeout < minQueryTimeout {
		return nil, nil, false
	}
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	found, err := l.s.Areas.LocalityCandidates(actx, name, near)
	if err != nil || found.Ambiguous || len(found.Places) == 0 {
		return nil, nil, false
	}
	match := matchExact
	if !found.Exact {
		match = matchPrefix
	}
	for _, c := range found.Places {
		r := Result{
			Name: c.Name, Type: "settlement", Subtype: c.Subtype, Lat: c.Lat, Lng: c.Lng,
			Similarity: 1, Source: SourceLocal, match: match, population: c.Population, osmID: c.OsmID,
		}
		r.DistanceM, r.referenceDistanceM = c.DistanceM, c.DistanceM
		places = append(places, r)
	}
	places = rankLocalResults(places, maxLocalityPlaces)
	chosen := make([]LocalityCandidate, len(places))
	for i, p := range places {
		chosen[i] = LocalityCandidate{Name: p.Name, Subtype: p.Subtype, Lat: p.Lat, Lng: p.Lng, Population: p.population, OsmID: p.osmID}
	}
	area, err = l.s.Areas.LocalityArea(actx, chosen)
	if err != nil || len(area) == 0 {
		return nil, nil, false
	}
	return places, area, true
}

// areaContext bounds an area lookup by the rest of the search budget; ok is
// false when nothing is left.
func (l *localSearch) areaContext(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	rem := l.remaining()
	if rem <= 0 {
		return nil, nil, false
	}
	actx, cancel := context.WithTimeout(ctx, rem)
	return actx, cancel, true
}

// describe sets the area of each result. Without resolver or budget, or when
// the lookup fails, the results stay without area.
func (l *localSearch) describe(ctx context.Context, results []Result) {
	if l.s.Areas == nil || len(results) == 0 {
		return
	}
	actx, cancel, ok := l.areaContext(ctx)
	if !ok {
		return
	}
	defer cancel()
	points := make([]AreaPoint, len(results))
	for i, r := range results {
		points[i] = AreaPoint{Lat: r.Lat, Lng: r.Lng, Street: r.Type == "street"}
	}
	areas, err := l.s.Areas.Areas(actx, points)
	if err != nil || len(areas) != len(results) {
		return
	}
	for i := range results {
		results[i].Area = areas[i]
	}
}

// haversineM is the great-circle distance in metres.
func haversineM(a, b Point) float64 {
	const r = 6371008.8
	la1, la2 := a.Lat*math.Pi/180, b.Lat*math.Pi/180
	dLat, dLng := la2-la1, (b.Lng-a.Lng)*math.Pi/180
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(la1)*math.Cos(la2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(h)))
}

// query runs one search query in a read-only transaction whose statement
// timeout is the rest of the search budget, and calls scan for each row.
// optional marks a query whose results the search can do without (similar
// names, connectStreets). ran is false when such a query was skipped for
// lack of budget or when a query ran out of time; its rows must then be
// dropped. The transaction is always rolled back, which also ends the
// statement timeout when Begin opened a savepoint.
func (l *localSearch) query(ctx context.Context, q builtQuery, optional bool, scan func(pgx.Rows) error) (ran bool, err error) {
	rem := l.remaining()
	if optional {
		rem -= areaBudgetReserve
		if q.maxTimeout > 0 {
			rem = min(rem, q.maxTimeout)
		}
		if rem < minSimilarQueryBudget {
			return false, nil
		}
	} else {
		rem = max(rem, minIndexQueryBudget)
	}
	// No query runs past the hard limit, the connection wait included.
	rem = min(rem, l.hardRemaining())
	if rem < minQueryTimeout {
		return false, nil
	}
	qctx, cancel := context.WithDeadline(ctx, l.hard)
	defer cancel()
	tx, err := l.s.DB.Begin(qctx)
	if err != nil {
		return false, ownTimeoutOrErr(ctx, qctx, err)
	}
	// Rolled back on the caller's context: the query context may be done.
	defer func() { _ = tx.Rollback(ctx) }()
	// Custom plans only: the connection caches the prepared statements of
	// the search, and a generic plan does not know the area or reference
	// point a parameter holds (a locality search fell from 0.2 s to its
	// timeout once the server switched to a generic plan).
	if _, err := tx.Exec(qctx, fmt.Sprintf("SET TRANSACTION READ ONLY; SET LOCAL statement_timeout = %d; SET LOCAL plan_cache_mode = force_custom_plan", rem.Milliseconds())); err != nil {
		return false, ownTimeoutOrErr(ctx, qctx, err)
	}
	rows, err := tx.Query(qctx, q.sql, q.args...)
	if err != nil {
		return false, ownTimeoutOrErr(ctx, qctx, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return false, err
		}
	}
	if err := rows.Err(); err != nil {
		return false, ownTimeoutOrErr(ctx, qctx, err)
	}
	return true, nil
}

// timeoutOrErr returns nil for a statement timeout (the query ran out of
// budget) and err otherwise. A cancellation by the caller also ends in
// SQLSTATE 57014, but then the context is done and the error is returned.
func timeoutOrErr(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" && ctx.Err() == nil {
		return nil
	}
	return err
}

// ownTimeoutOrErr is timeoutOrErr for a query on qctx, a context derived
// from ctx with the hard limit of the search: when the hard limit, not the
// caller, ended the query, the query only drops its results.
func ownTimeoutOrErr(ctx, qctx context.Context, err error) error {
	if ctx.Err() == nil && qctx.Err() != nil {
		return nil
	}
	return timeoutOrErr(ctx, err)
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
	// connecting marks a segment read by the follow-up query
	// (connectStreets). It only joins and completes streets that were found
	// before and is no result of its own.
	connecting bool
}

// bbox is a bounding box in degrees.
type bbox struct {
	minLng, minLat, maxLng, maxLat float64
}

func (b bbox) union(o bbox) bbox {
	return bbox{min(b.minLng, o.minLng), min(b.minLat, o.minLat), max(b.maxLng, o.maxLng), max(b.maxLat, o.maxLat)}
}

func (b bbox) overlaps(o bbox) bool {
	return b.minLng <= o.maxLng && o.minLng <= b.maxLng && b.minLat <= o.maxLat && o.minLat <= b.maxLat
}

// expand grows the box by m metres on every side.
func (b bbox) expand(m float64) bbox {
	dy := m / mPerDeg
	dx := dy / math.Cos((b.minLat+b.maxLat)/2*math.Pi/180)
	return bbox{b.minLng - dx, b.minLat - dy, b.maxLng + dx, b.maxLat + dy}
}

// mPerDeg is the length of one degree of latitude in metres.
const mPerDeg = 111320.0

// diagonalM is the box diagonal in metres, on a sphere; precise enough for
// the few kilometres of maxStreetExtentM.
func (b bbox) diagonalM() float64 {
	dy := (b.maxLat - b.minLat) * mPerDeg
	dx := (b.maxLng - b.minLng) * mPerDeg * math.Cos((b.minLat+b.maxLat)/2*math.Pi/180)
	return math.Hypot(dx, dy)
}

// foundStreets are the segments a street query returned. The streets they
// form are the result of collapseStreetSegments.
type foundStreets struct {
	segments []streetSegment
	// capped holds the names that returned streetSegmentsPerName segments,
	// the most the query reads for one name.
	capped map[string]bool
}

// queryStreets runs a street query (streetSegmentsQuery).
func (l *localSearch) queryStreets(ctx context.Context, q builtQuery, similar bool) (foundStreets, error) {
	segments, ran, err := l.readSegments(ctx, q, similar)
	if err != nil || !ran {
		return foundStreets{}, err
	}
	found := foundStreets{segments: segments, capped: map[string]bool{}}
	perName := map[string]int{}
	for _, seg := range segments {
		perName[seg.result.Name]++
		if perName[seg.result.Name] >= q.perName {
			found.capped[seg.result.Name] = true
		}
	}
	return found, nil
}

// readSegments runs a query of streetSegmentsSQL.
func (l *localSearch) readSegments(ctx context.Context, q builtQuery, optional bool) (segments []streetSegment, ran bool, err error) {
	ran, err = l.query(ctx, q, optional, func(rows pgx.Rows) error {
		seg := streetSegment{result: Result{Type: "street", Source: SourceLocal}}
		r := &seg.result
		b := &seg.box
		if err := rows.Scan(&r.Name, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.DistanceM, &r.match,
			&seg.osmID, &seg.lengthM, &b.minLng, &b.minLat, &b.maxLng, &b.maxLat, &seg.near); err != nil {
			return err
		}
		segments = append(segments, seg)
		return nil
	})
	return segments, ran, err
}

// connectStreets reads the segments that may connect streets of one name and
// adds them to found. Of a name that filled its segment budget not all
// segments were read, so one street can fall into several parts. Where two
// parts lie so close that they could be one street (within
// maxStreetExtentM), one follow-up query reads the segments of the name
// around them. It is bounded in area, rows and time; without budget the
// streets stay as they are.
func (l *localSearch) connectStreets(ctx context.Context, in queryInput, found *foundStreets) error {
	gaps := streetGaps(found.segments, found.capped)
	if len(gaps) == 0 {
		return nil
	}
	read, ran, err := l.readSegments(ctx, buildStreetGapQuery(in, found.segments, gaps), true)
	if err != nil || !ran {
		return err
	}
	index := make(map[int64]int, len(found.segments))
	for i, seg := range found.segments {
		index[seg.osmID] = i
	}
	for _, seg := range read {
		if i, ok := index[seg.osmID]; ok {
			found.segments[i].near = seg.near
			continue
		}
		seg.connecting = true
		found.segments = append(found.segments, seg)
	}
	return nil
}

// streetGap is an area that may hold unread segments of the street name.
type streetGap struct {
	name string
	box  bbox
}

// addStreetGap adds gap to gaps: joined with an overlapping area of the name
// up to maxStreetGapExtentM, otherwise as its own area up to maxStreetGaps.
func addStreetGap(gaps []streetGap, gap streetGap) []streetGap {
	for i, g := range gaps {
		if g.name != gap.name || !g.box.overlaps(gap.box) {
			continue
		}
		if joined := g.box.union(gap.box); joined.diagonalM() <= maxStreetGapExtentM {
			gaps[i].box = joined
			return gaps
		}
	}
	if len(gaps) < maxStreetGaps {
		gaps = append(gaps, gap)
	}
	return gaps
}

// streetGaps returns the areas around the streets of one of names that could
// be parts of one street, in the order of the results and at most
// maxStreetGaps.
func streetGaps(segments []streetSegment, names map[string]bool) []streetGap {
	if len(names) == 0 {
		return nil
	}
	groups := groupStreetSegments(segments)
	var roots []int
	for i, seg := range segments {
		if groups.root[i] == i && names[seg.result.Name] {
			roots = append(roots, i)
		}
	}
	var gaps []streetGap
	for i, a := range roots {
		for _, b := range roots[i+1:] {
			name := segments[a].result.Name
			if name != segments[b].result.Name {
				continue
			}
			if box := groups.box[a].union(groups.box[b]); box.diagonalM() <= maxStreetExtentM {
				gaps = addStreetGap(gaps, streetGap{name: name, box: box.expand(streetSegmentGapM / 2)})
			}
		}
	}
	return gaps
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
	groups := groupStreetSegments(segments)
	slot := make(map[int]int, len(segments))
	var results []Result
	var longest []float64
	for i, seg := range segments {
		root := groups.root[i]
		// Connecting segments follow all others, so the first segment of a
		// street is one only if the street was not found before.
		if segments[root].connecting {
			continue
		}
		k, ok := slot[root]
		if !ok {
			slot[root] = len(results)
			r := seg.result
			r.osmID = seg.osmID
			results = append(results, r)
			longest = append(longest, seg.lengthM)
			continue
		}
		r := &results[k]
		r.osmID = min(r.osmID, seg.osmID)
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

// streetGroups assigns segments to streets.
type streetGroups struct {
	// root is the index of the first segment of the street of each segment.
	root []int
	// box is the bounding box of a street, at the index of its first segment.
	box []bbox
}

// groupStreetSegments joins the segments of each street by the rules of
// collapseStreetSegments.
func groupStreetSegments(segments []streetSegment) streetGroups {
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

	for i := range parent {
		parent[i] = find(i)
	}
	return streetGroups{root: parent, box: box}
}

func (l *localSearch) queryPlaces(ctx context.Context, q builtQuery, similar bool) ([]Result, error) {
	var results []Result
	ran, err := l.query(ctx, q, similar, func(rows pgx.Rows) error {
		r := Result{Source: SourceLocal}
		if err := rows.Scan(&r.Name, &r.Type, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.DistanceM,
			&r.match, &r.population, &r.osmID, &r.referenceDistanceM); err != nil {
			return err
		}
		results = append(results, r)
		return nil
	})
	if err != nil || !ran {
		return nil, err
	}
	return results, nil
}

// matchKind says how a local result's name matches the query. Lower kinds
// rank first.
type matchKind int

const (
	// matchExact: the name equals the query, ignoring case.
	matchExact matchKind = iota
	// matchMajorPlace: a major place (majorPlaceSQL) whose name starts with
	// the query or contains it as a whole word ("Bad Example" for
	// "Example"). It ranks before smaller places and streets that only
	// start with the query.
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
// only tens of thousands of place names (milliseconds on the place name
// trigram index idx_osm_pois_place_name_trgm).
const (
	// minPlaceSimilarRunes: from four characters the place similarity query
	// runs; it finds the places that contain the query as a whole word, and
	// a typo in the last letter still matches.
	minPlaceSimilarRunes = 4
	// minStreetSimilarRunes: similar street names only from six characters,
	// and only when nothing matched well.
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
// street that are not all read can come back as two streets (connectStreets
// joins parts that lie close to each other). With a
// reference point the budget goes to the nearest segments, which usually
// belong to the one or two nearest streets of that name; the farther streets
// of the name are then missing, which suits a search around a point. Reading
// further segments until limit streets are found would make the cost of a
// common name unbounded again.
func streetSegmentsPerName(limit int) int {
	return min(max(4*limit, 20), 40)
}

// Bounds of the follow-up query that connects the parts of a street
// (connectStreets).
const (
	// maxStreetGaps is the number of areas it reads, over all names.
	maxStreetGaps = 8
	// maxStreetGapExtentM bounds the diagonal of one area.
	maxStreetGapExtentM = 2 * maxStreetExtentM
	// maxConnectingSegments is the number of segments it reads per area.
	maxConnectingSegments = 100
	// maxStreetGapQueryBudget bounds its statement timeout.
	maxStreetGapQueryBudget = 600 * time.Millisecond
)

// nearRingsDeg are the distances (degrees, planar) of the rings in which a
// street name reads its nearest segments (streetSegmentsQuery): the nearest
// ring that holds enough segments ends the search, so a common name does not
// sort all its segments by distance. Distances in degrees order like the
// geometry distance operator, so the segments read are the same as with one
// sort over all segments.
var nearRingsDeg = []float64{0.3, 1.5}

// Name conditions shared by the queries. $1 is the query. They compare
// lower(name) in the "C" collation, the leading column of the name btree
// indexes (idx_osm_ways_name_lower, idx_osm_pois_place_name_lower), so they
// work in every database collation and with prepared statements. Byte order
// in "C" is code point order for UTF-8, the encoding the map data needs, so
// every name that starts with the query sorts below the query followed by
// U+10FFFF (chr(1114111)), the highest code point.
const namePrefixRange = `lower(name) COLLATE "C" >= lower($1) AND lower(name) COLLATE "C" < lower($1) || chr(1114111)`

// distinctPrefixNames lists each distinct name of table in the prefix range
// once, read from the index in key order. cond is an extra condition ("" for
// none).
func distinctPrefixNames(table, cond string) string {
	return `SELECT DISTINCT lower(name) COLLATE "C" AS lname, name
	        FROM ` + table + `
	        WHERE name IS NOT NULL AND ` + namePrefixRange + cond
}

// placeCategories are the osm_pois categories the place search covers; the
// partial indexes idx_osm_pois_place_name_lower and
// idx_osm_pois_place_name_trgm have the same filter.
const placeCategories = `category IN ('settlement', 'summit', 'pass')`

// exactOrPrefixKind is the match kind of a name in the prefix range of the
// query, from its lower-case form lname.
var exactOrPrefixKind = `CASE WHEN lname = lower($1) THEN ` + matchExact.sql() + ` ELSE ` + matchPrefix.sql() + ` END`

// builtQuery is an SQL statement with its arguments.
type builtQuery struct {
	sql  string
	args []any
	// perName is the segment budget of a street query
	// (streetSegmentsPerName).
	perName int
	// maxTimeout bounds the statement timeout of the query; 0 for the rest
	// of the search budget.
	maxTimeout time.Duration
}

// queryArgs collects the arguments of a query; $1 is the search text and $2
// the limit.
type queryArgs struct {
	args []any
}

func newQueryArgs(in queryInput) *queryArgs {
	return &queryArgs{args: []any{in.text, in.limit}}
}

// add appends an argument and returns its placeholder.
func (a *queryArgs) add(v any) string {
	a.args = append(a.args, v)
	return "$" + strconv.Itoa(len(a.args))
}

// point returns the reference point as geometry, "" without one.
func (a *queryArgs) point(near *Point) string {
	if near == nil {
		return ""
	}
	return `ST_SetSRID(ST_MakePoint(` + a.add(near.Lng) + `::float8, ` + a.add(near.Lat) + `::float8), 4326)`
}

// areaCond restricts streets by any intersecting segment and places
// by the same marker that the search returns.
func (a *queryArgs) areaCond(in queryInput, places bool) string {
	if in.area == nil {
		return ""
	}
	area := "ST_GeomFromWKB(" + a.add(in.area) + "::bytea, 4326)"
	if places {
		return " AND " + pois.InAreaSQL(area)
	}
	return " AND ST_Intersects(geom, " + area + ")"
}

// distanceSQL is the distance in metres from geom to the reference point
// pt, NULL without one.
func distanceSQL(pt string) string {
	if pt == "" {
		return `NULL::float8`
	}
	return `ST_Distance(geom::geography, ` + pt + `::geography)`
}

// buildStreetNameQuery returns the segments of the streets whose name equals
// or starts with the query. The distinct names come from an index-only scan
// (without locality area) and are ranked first (exact before prefix, then
// similarity, scored once per name); only the chosen names fetch their
// segments (see streetSegmentsQuery).
func buildStreetNameQuery(in queryInput) builtQuery {
	a := newQueryArgs(in)
	area := a.areaCond(in, false)
	return streetSegmentsQuery(in, a, area, `
				SELECT lname, name,
				       `+exactOrPrefixKind+` AS match_kind,
				       similarity(name, $1) AS sim
				FROM (`+distinctPrefixNames("osm_ways", area)+`) d
				ORDER BY match_kind, sim DESC, name
				LIMIT $2`)
}

// buildStreetSearchQuery returns the segments of the streets with a name
// similar to the query that does not start with it (buildStreetNameQuery
// covers those), the most similar names first.
func buildStreetSearchQuery(in queryInput) builtQuery {
	a := newQueryArgs(in)
	area := a.areaCond(in, false)
	return streetSegmentsQuery(in, a, area, `
				SELECT lower(name) COLLATE "C" AS lname, name,
				       `+matchSimilar.sql()+` AS match_kind,
				       similarity(name, $1) AS sim
				FROM (SELECT DISTINCT name
				      FROM osm_ways
				      WHERE name % $1 AND name IS NOT NULL
				        AND NOT (`+namePrefixRange+`)`+area+`) d
				ORDER BY sim DESC, name
				LIMIT $2`)
}

// streetSegmentsQuery completes a street query. names selects up to limit
// street names (columns lname, name, match_kind, sim). Each name reads at
// most streetSegmentsPerName segments with the name index: in osm_id order,
// or the nearest ones when the search has a reference point, ring by ring
// (nearRingsDeg). Every segment lists the segments of its name with a lower
// osm_id within streetSegmentGapM, for collapseStreetSegments (the pairs are
// joined within a name only); the bounding box test (the gap in degrees,
// wider in longitude away from the equator) skips the distance for segments
// far apart. The length comes from osm_ways.length_m, computed on import,
// and from the geometry where it is missing.
func streetSegmentsQuery(in queryInput, a *queryArgs, area, names string) builtQuery {
	perName := streetSegmentsPerName(in.limit)
	segments := a.add(perName)
	pt := a.point(in.near)
	from := `SELECT osm_id, highway, geom, length_m
	         FROM osm_ways
	         WHERE name IS NOT NULL AND lower(name) COLLATE "C" = n.lname AND name = n.name` + area
	lateral := from + ` ORDER BY osm_id LIMIT ` + segments
	if pt != "" {
		ring := func(cond string) string {
			return `(` + from + ` AND ` + cond + ` ORDER BY geom <-> ` + pt + `, osm_id LIMIT ` + segments + `)`
		}
		var parts []string
		inner := ""
		for _, d := range nearRingsDeg {
			// The box test uses the spatial index; the distance test keeps the
			// ring exact (the box corners lie farther than d).
			cond := `geom && ST_Expand(` + pt + `, ` + sqlFloat(d) + `) AND (geom <-> ` + pt + `) <= ` + sqlFloat(d)
			if inner != "" {
				cond += ` AND NOT ` + inner
			}
			parts = append(parts, ring(cond))
			inner = `(geom <-> ` + pt + `) <= ` + sqlFloat(d)
		}
		parts = append(parts, ring(`NOT `+inner))
		lateral = `SELECT * FROM (` + strings.Join(parts, "\n UNION ALL ") + `) rings LIMIT ` + segments
	}
	return builtQuery{sql: streetSegmentsSQL(names, lateral, pt), args: a.args, perName: perName}
}

// buildStreetGapQuery returns the segments already read for the names of
// gaps together with up to maxConnectingSegments further segments of each
// gap, so every segment lists all its neighbours.
func buildStreetGapQuery(in queryInput, segments []streetSegment, gaps []streetGap) builtQuery {
	a := &queryArgs{}
	area := a.areaCond(in, false)
	pt := a.point(in.near)

	wanted := map[string]bool{}
	for _, g := range gaps {
		wanted[g.name] = true
	}
	var names []string
	var kinds []int32
	var sims []float64
	var ids []int64
	for _, seg := range segments {
		name := seg.result.Name
		if _, ok := wanted[name]; !ok {
			continue
		}
		ids = append(ids, seg.osmID)
		if wanted[name] {
			wanted[name] = false
			names = append(names, name)
			kinds = append(kinds, int32(seg.result.match))
			sims = append(sims, seg.result.Similarity)
		}
	}
	known := a.add(ids) + `::bigint[]`
	// One branch per gap with its values as parameters: only then does the
	// planner combine the name index with the spatial index. Joined to a list
	// of areas it reads every segment of the name.
	branches := make([]string, len(gaps))
	for i, g := range gaps {
		name := a.add(g.name) + `::text`
		branches[i] = `(SELECT osm_id, highway, geom, length_m
	             FROM osm_ways
	             WHERE ` + name + ` = n.name
	               AND name IS NOT NULL AND lower(name) COLLATE "C" = lower(` + name + `) AND name = ` + name + `
	               AND geom && ST_MakeEnvelope(` + a.add(g.box.minLng) + `::float8, ` + a.add(g.box.minLat) + `::float8, ` +
			a.add(g.box.maxLng) + `::float8, ` + a.add(g.box.maxLat) + `::float8, 4326)
	               AND osm_id <> ALL(` + known + `)` + area + `
	             ORDER BY osm_id
	             LIMIT ` + strconv.Itoa(maxConnectingSegments) + `)`
	}
	lateral := `SELECT osm_id, highway, geom, length_m
	            FROM osm_ways
	            WHERE osm_id = ANY(` + known + `) AND name = n.name
	            UNION ALL
	            (SELECT DISTINCT ON (osm_id) osm_id, highway, geom, length_m
	             FROM (` + strings.Join(branches, "\n UNION ALL ") + `) gaps
	             ORDER BY osm_id)`
	namesSQL := `SELECT lower(name) COLLATE "C" AS lname, name, match_kind, sim
	             FROM unnest(` + a.add(names) + `::text[], ` + a.add(kinds) + `::int[], ` + a.add(sims) + `::float8[]) AS t(name, match_kind, sim)`
	return builtQuery{sql: streetSegmentsSQL(namesSQL, lateral, pt), args: a.args, maxTimeout: maxStreetGapQueryBudget}
}

// streetSegmentsSQL is the statement of the street queries: the segments
// that lateral (columns osm_id, highway, geom, length_m) returns for each
// name n of names, with their distance to pt and their neighbours.
func streetSegmentsSQL(names, lateral, pt string) string {
	gap := strconv.Itoa(streetSegmentGapM)
	return `
				WITH names AS (` + names + `
				),
				segs AS MATERIALIZED (
				    SELECT n.lname, n.name, n.match_kind, n.sim,
				           w.osm_id, w.highway, w.geom, w.length_m,
				           w.geom::geography AS geog,
				           ST_Expand(w.geom,
				                     ` + gap + ` / (111320 * cos(radians(least(abs(ST_Y(ST_StartPoint(w.geom))), 80)))),
				                     ` + gap + ` / 111320.0) AS box,
				           ` + strings.ReplaceAll(distanceSQL(pt), "geom::", "w.geom::") + ` AS dist_m
				    FROM names n
				    CROSS JOIN LATERAL (
				        ` + lateral + `
				    ) w
				),
				neighbours AS (
				    SELECT s.osm_id, array_agg(o.osm_id ORDER BY o.osm_id) AS ids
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
				ORDER BY s.match_kind, s.sim DESC, s.name, s.dist_m, s.osm_id`
}

// placeRowsSQL selects the place rows of cond with the ranking columns
// (category, subtype, lat, lng, dist_m, pop, prom, major, big, osm_id). A
// place imported with two overlapping regions is stored twice; it is read
// once.
func placeRowsSQL(pt, ref, cond string) string {
	return `SELECT name, category, subtype, lat, lng, dist_m, pop, osm_id, ref_dist_m,
	               ` + prominenceSQL("pop") + ` AS prom,
	               ` + majorPlaceSQL("pop") + ` AS major,
	               ` + bigCitySQL("pop") + ` AS big
	        FROM (SELECT DISTINCT ON (osm_type, osm_id) name, category, subtype, osm_id,
	                     ` + pois.CoordinatesSQL + `,
	                     ` + distanceSQL(pt) + ` AS dist_m,
	                     ` + distanceSQL(ref) + ` AS ref_dist_m,
	                     ` + populationSQL + ` AS pop
	              FROM osm_pois p
	              WHERE name IS NOT NULL AND ` + placeCategories + cond + `) rows`
}

// buildPlaceNameQuery returns the places whose name equals or starts with
// the query, ranked like rankLocalResults ranks places. The names come from
// two branches: the best names by similarity (an index-only scan without
// locality area), and the names of the best major places by rank (with
// distance), which a broad query ("Saint") would otherwise cut behind many
// more similar village names before their size and distance are known. The second branch reads the rows of the
// prefix range from the table to check their size; for a two-letter query
// that is a few thousand rows, tens of milliseconds. Each name then ranks
// all its places (at most a few hundred) and keeps the best limit, so a
// near hamlet is not cut behind distant villages of the same name.
func buildPlaceNameQuery(in queryInput) builtQuery {
	a := newQueryArgs(in)
	area := a.areaCond(in, true)
	pt, ref := a.point(in.near), a.point(in.reference)
	names := func(cond string) string {
		return `(SELECT lname, name,
		                ` + exactOrPrefixKind + ` AS match_kind,
		                similarity(name, $1) AS sim
		         FROM (` + distinctPrefixNames("osm_pois p", " AND "+placeCategories+cond+area) + `) d
		         ORDER BY match_kind, sim DESC, name
		         LIMIT $2)`
	}
	// The names of the best major places by rank (big cities, then score
	// with distance), read from their rows in the prefix range.
	majorNames := `(SELECT lname, name, match_kind, sim
	        FROM (SELECT lower(name) COLLATE "C" AS lname, name, match_kind, sim, big, pop, dist_m, osm_id,
	                     ` + scoreSQL + ` AS score
	              FROM (SELECT name, big, pop, prom, dist_m, osm_id,
	                           similarity(name, $1) AS sim,
	                           CASE WHEN lower(name) = lower($1) THEN ` + matchExact.sql() + ` ELSE ` + matchPrefix.sql() + ` END AS match_kind
	                    FROM (` + placeRowsSQL(pt, "", ` AND `+namePrefixRange+` AND `+majorPlaceSQL(populationSQL)+area) + `) r
	                   ) scored
	             ) ranked
	        ORDER BY match_kind, ` + placeOrderSQL + `
	        LIMIT $2)`
	return builtQuery{sql: `
			WITH names AS (
			    ` + names("") + `
			    UNION
			    ` + majorNames + `
			)
			SELECT name, category, subtype, lat, lng, sim, dist_m, match_kind, pop, osm_id, ref_dist_m
			FROM (
			    SELECT n.name, p.category, p.subtype, p.lat, p.lng, p.sim, p.dist_m, p.match_kind,
			           p.pop, p.osm_id, p.ref_dist_m, p.big, p.score
			    FROM names n
			    CROSS JOIN LATERAL (
			        SELECT *, ` + scoreSQL + ` AS score
			        FROM (SELECT category, subtype, lat, lng, dist_m, pop, osm_id, ref_dist_m, prom, big,
			                     n.sim AS sim,
			                     CASE WHEN n.match_kind = ` + matchPrefix.sql() + ` AND major
			                          THEN ` + matchMajorPlace.sql() + ` ELSE n.match_kind END AS match_kind
			              FROM (` + placeRowsSQL(pt, ref, ` AND lower(name) COLLATE "C" = n.lname AND name = n.name`+area) + `) r
			             ) ranked
			        ORDER BY match_kind, ` + placeOrderSQL + `
			        LIMIT $2
			    ) p
			) c
			ORDER BY match_kind, ` + placeOrderSQL + `, name
			LIMIT $2`, args: a.args}
}

// buildPlaceSearchQuery returns places with a name similar to the query
// that does not start with it (buildPlaceNameQuery covers those). A place
// whose name contains the query as a whole word (strict word similarity 1,
// "Bad Example" for "Example") ranks with the prefix matches, a major place
// before them; the others are similar names. The conditions imply the
// predicate of the place name trigram index.
func buildPlaceSearchQuery(in queryInput) builtQuery {
	a := newQueryArgs(in)
	area := a.areaCond(in, true)
	pt, ref := a.point(in.near), a.point(in.reference)
	return builtQuery{sql: `
			SELECT name, category, subtype, lat, lng, sim, dist_m, match_kind, pop, osm_id, ref_dist_m
			FROM (
			    SELECT *, ` + scoreSQL + ` AS score
			    FROM (SELECT name, category, subtype, lat, lng, dist_m, pop, osm_id, ref_dist_m, prom, big,
			                 similarity(name, $1) AS sim,
			                 CASE WHEN strict_word_similarity($1, name) < 1 THEN ` + matchSimilar.sql() + `
			                      WHEN major THEN ` + matchMajorPlace.sql() + `
			                      ELSE ` + matchPrefix.sql() + ` END AS match_kind
			          FROM (` + placeRowsSQL(pt, ref, ` AND name % $1 AND NOT (`+namePrefixRange+`)`+area) + `) r
			         ) ranked
			) c
			ORDER BY match_kind, ` + placeOrderSQL + `, name
			LIMIT $2`, args: a.args, maxTimeout: maxPlaceSimilarQueryBudget}
}
