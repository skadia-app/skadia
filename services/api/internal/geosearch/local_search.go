package geosearch

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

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
			Object: c.Object,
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
	// Only now: a square counts for the budget of its name, too.
	found.segments = withoutStreetSquares(segments)
	return found, nil
}

// readSegments runs a query of streetSegmentsSQL.
func (l *localSearch) readSegments(ctx context.Context, q builtQuery, optional bool) (segments []streetSegment, ran bool, err error) {
	ran, err = l.query(ctx, q, optional, func(rows pgx.Rows) error {
		seg := streetSegment{result: Result{Type: "street", Source: SourceLocal}}
		r := &seg.result
		r.Object = MapObject{Kind: "way", Geometry: GeometryLine}
		b := &seg.box
		if err := rows.Scan(&r.Name, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.DistanceM, &r.match,
			&seg.osmID, &seg.lengthM, &b.minLng, &b.minLat, &b.maxLng, &b.maxLat, &seg.near); err != nil {
			return err
		}
		r.Object.OsmID = seg.osmID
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
	found.segments = withoutStreetSquares(found.segments)
	return nil
}

func (l *localSearch) queryPlaces(ctx context.Context, q builtQuery, similar bool) ([]Result, error) {
	var results []Result
	ran, err := l.query(ctx, q, similar, func(rows pgx.Rows) error {
		r := Result{Source: SourceLocal}
		if err := rows.Scan(&r.Name, &r.Type, &r.Subtype, &r.Lat, &r.Lng, &r.Similarity, &r.DistanceM,
			&r.match, &r.population, &r.osmID, &r.referenceDistanceM, &r.Object.Kind, &r.Object.Geometry); err != nil {
			return err
		}
		r.Object.OsmID = r.osmID
		results = append(results, r)
		return nil
	})
	if err != nil || !ran {
		return nil, err
	}
	return results, nil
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
