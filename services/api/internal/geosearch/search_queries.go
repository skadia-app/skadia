package geosearch

import (
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
)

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

// segmentColumns are the columns of a street segment. The outline of a square
// has no length: it may be found by its name, but not next to a street of that
// name (withoutStreetSquares).
const segmentColumns = `osm_id, highway, geom, CASE WHEN ` + osmtables.SquareOutline + ` THEN 0 ELSE length_m END AS length_m`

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
	from := `SELECT ` + segmentColumns + `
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
		branches[i] = `(SELECT ` + segmentColumns + `
	             FROM osm_ways
	             WHERE ` + name + ` = n.name
	               AND name IS NOT NULL AND lower(name) COLLATE "C" = lower(` + name + `) AND name = ` + name + `
	               AND geom && ST_MakeEnvelope(` + a.add(g.box.minLng) + `::float8, ` + a.add(g.box.minLat) + `::float8, ` +
			a.add(g.box.maxLng) + `::float8, ` + a.add(g.box.maxLat) + `::float8, 4326)
	               AND osm_id <> ALL(` + known + `)` + area + `
	             ORDER BY osm_id
	             LIMIT ` + strconv.Itoa(maxConnectingSegments) + `)`
	}
	lateral := `SELECT ` + segmentColumns + `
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
// (category, subtype, lat, lng, dist_m, pop, prom, major, big, osm_id) and
// the kinds of the map object (object_kind, geometry_kind). A place imported
// with two overlapping regions is stored twice; it is read once.
func placeRowsSQL(pt, ref, cond string) string {
	return `SELECT name, category, subtype, lat, lng, dist_m, pop, osm_id, ref_dist_m, object_kind, geometry_kind,
	               ` + prominenceSQL("pop") + ` AS prom,
	               ` + majorPlaceSQL("pop") + ` AS major,
	               ` + bigCitySQL("pop") + ` AS big
	        FROM (SELECT DISTINCT ON (osm_type, osm_id) name, category, subtype, osm_id,
	                     ` + pois.CoordinatesSQL + `,
	                     ` + distanceSQL(pt) + ` AS dist_m,
	                     ` + distanceSQL(ref) + ` AS ref_dist_m,
	                     ` + populationSQL + ` AS pop,
	                     ` + ObjectKindSQL + ` AS object_kind,
	                     ` + GeometryKindSQL + ` AS geometry_kind
	              FROM osm_pois p
	              WHERE name IS NOT NULL AND ` + placeCategories + cond + `) rows`
}

// RankedPlacesSQL returns name, subtype, lat and lng of the places that meet
// cond, a condition on osm_pois with a leading AND, the most prominent first.
func RankedPlacesSQL(cond string) string {
	return `SELECT name, subtype, lat, lng FROM (` + placeRowsSQL("", "", cond) + `) places
	        ORDER BY big DESC, prom DESC, pop DESC, osm_id, object_kind`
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
	        FROM (SELECT lower(name) COLLATE "C" AS lname, name, match_kind, sim, big, pop, dist_m, osm_id, object_kind,
	                     ` + scoreSQL + ` AS score
	              FROM (SELECT name, big, pop, prom, dist_m, osm_id, object_kind,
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
			SELECT name, category, subtype, lat, lng, sim, dist_m, match_kind, pop, osm_id, ref_dist_m, object_kind, geometry_kind
			FROM (
			    SELECT n.name, p.category, p.subtype, p.lat, p.lng, p.sim, p.dist_m, p.match_kind,
			           p.pop, p.osm_id, p.ref_dist_m, p.object_kind, p.geometry_kind, p.big, p.score
			    FROM names n
			    CROSS JOIN LATERAL (
			        SELECT *, ` + scoreSQL + ` AS score
			        FROM (SELECT category, subtype, lat, lng, dist_m, pop, osm_id, ref_dist_m, object_kind, geometry_kind, prom, big,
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
			SELECT name, category, subtype, lat, lng, sim, dist_m, match_kind, pop, osm_id, ref_dist_m, object_kind, geometry_kind
			FROM (
			    SELECT *, ` + scoreSQL + ` AS score
			    FROM (SELECT name, category, subtype, lat, lng, dist_m, pop, osm_id, ref_dist_m, object_kind, geometry_kind, prom, big,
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
