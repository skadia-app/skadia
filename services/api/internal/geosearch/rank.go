package geosearch

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
)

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

// Ranking of local results. Results first group by how their name matches
// the query (matchKind). Within a group:
//
//  1. Big cities (bigCity) come first, whatever their distance: the most
//     populous first, then the nearest.
//  2. The higher score (rankScore) comes first: similarity of the name,
//     prominence of the place, and distance to the reference point.
//  3. On a tie places come before streets, then the lower osm_id, then the
//     object kind (a node and a way can share a number), so the order is
//     deterministic.
//
// Then a place moves before the first street of the same name in its group
// (promoteSameNamedPlaces): a typed name that is both a place and a street
// most likely means the place. Places of other names do not move, so a far
// place whose name only starts with the query stays behind a near street.
//
// rankLocalResults applies the order in Go; the place queries preselect and
// order their rows with SQL expressions built from the same constants
// (placeOrderSQL), and a test checks both against the same cases.

const (
	// majorPlacePopulation: a settlement with at least this population
	// ranks with the cities and towns (matchMajorPlace), whatever its OSM
	// place type.
	majorPlacePopulation = 10000
	// bigCityPopulation: a settlement with at least this population ranks
	// as a big city.
	bigCityPopulation = 100000
	// similarityWeight weighs name similarity (0..1) against prominence and
	// distance.
	similarityWeight = 3.0
	// populationOffset turns a population into a prominence:
	// log10(population) - populationOffset, so 10 000 inhabitants count
	// like a town (2.5) and 1 000 like a village (1.5).
	populationOffset = 1.5
	// defaultProminence is the prominence of streets, summits, passes and
	// place types without their own value.
	defaultProminence = 1.0
)

// settlementProminence is the prominence of a settlement by OSM place type.
var settlementProminence = []struct {
	subtype    string
	prominence float64
}{
	{"city", 3.5},
	{"town", 2.5},
	{"village", 1.5},
	{"suburb", 1.2},
	{"hamlet", 0.8},
	{"neighbourhood", 0.8},
	{"isolated_dwelling", 0.5},
}

// prominence returns how prominent a place is, from its category, OSM place
// type and population (0 when unknown).
func prominence(category, subtype string, population int64) float64 {
	p := defaultProminence
	if category == "settlement" {
		for _, s := range settlementProminence {
			if s.subtype == subtype {
				p = s.prominence
				break
			}
		}
	}
	if population > 0 {
		p = max(p, math.Log10(float64(population))-populationOffset)
	}
	return p
}

// isBigCity reports whether a result is a big city: a settlement of place
// type city or with at least bigCityPopulation inhabitants.
func isBigCity(r Result) bool {
	return r.Type == "settlement" && (r.Subtype == "city" || r.population >= bigCityPopulation)
}

// rankScore is the score of a result within its group and kind (place or
// street). Without a distance (the search had no reference point) the
// distance term is 0.
func rankScore(r Result) float64 {
	p := defaultProminence
	if r.Type != "street" {
		p = prominence(r.Type, r.Subtype, r.population)
	}
	s := similarityWeight*r.Similarity + p
	if r.DistanceM != nil {
		s -= math.Log10(1 + *r.DistanceM/1000)
	}
	return s
}

// compareResults orders two local results (see the ranking above).
func compareResults(a, b Result) int {
	if c := cmp.Compare(a.match, b.match); c != 0 {
		return c
	}
	aBig, bBig := isBigCity(a), isBigCity(b)
	if aBig != bBig {
		if aBig {
			return -1
		}
		return 1
	}
	if aBig {
		if c := cmp.Compare(b.population, a.population); c != 0 {
			return c
		}
		if c := compareDistance(a.DistanceM, b.DistanceM); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(rankScore(b), rankScore(a)); c != 0 {
		return c
	}
	if aStreet, bStreet := a.Type == "street", b.Type == "street"; aStreet != bStreet {
		if aStreet {
			return 1
		}
		return -1
	}
	if c := cmp.Compare(a.osmID, b.osmID); c != 0 {
		return c
	}
	return cmp.Compare(a.Object.Kind, b.Object.Kind)
}

// compareDistance orders known distances nearest first, unknown last.
func compareDistance(a, b *float64) int {
	switch {
	case a != nil && b != nil:
		return cmp.Compare(*a, *b)
	case a != nil:
		return -1
	case b != nil:
		return 1
	}
	return 0
}

// rankLocalResults orders street and place matches (see the ranking above)
// and returns at most limit results.
func rankLocalResults(results []Result, limit int) []Result {
	ranked := slices.Clone(results)
	slices.SortStableFunc(ranked, compareResults)
	ranked = promoteSameNamedPlaces(ranked)
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	if ranked == nil {
		ranked = []Result{}
	}
	return ranked
}

func sqlFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// populationSQL is the population of an osm_pois row as bigint, 0 when the
// tag is missing or not a number. Thousands separators (space, dot, comma,
// apostrophe) are dropped; the cast only runs on digit strings, so invalid
// values never fail the query.
const populationSQL = `CASE WHEN regexp_replace(tags->>'population', '[[:space:].,'']', '', 'g') ~ '^[0-9]{1,15}$'
		THEN regexp_replace(tags->>'population', '[[:space:].,'']', '', 'g')::bigint ELSE 0 END`

// prominenceSQL is prominence() for an osm_pois row, given its population
// expression.
func prominenceSQL(population string) string {
	var sb strings.Builder
	sb.WriteString("GREATEST(CASE WHEN category = 'settlement' THEN CASE subtype")
	for _, s := range settlementProminence {
		sb.WriteString(" WHEN '" + s.subtype + "' THEN " + sqlFloat(s.prominence))
	}
	sb.WriteString(" ELSE " + sqlFloat(defaultProminence) + " END ELSE " + sqlFloat(defaultProminence) + " END, ")
	sb.WriteString("CASE WHEN (" + population + ") > 0 THEN log((" + population + ")::float8) - " + sqlFloat(populationOffset) + " ELSE 0 END)")
	return sb.String()
}

// majorPlaceSQL selects the places that rank as matchMajorPlace: cities,
// towns, and settlements with at least majorPlacePopulation inhabitants.
// Villages without a population do not; a village that contains the query
// as a word ("Lower Example") is no better a match than a village that
// starts with it ("Exampleton").
func majorPlaceSQL(population string) string {
	return `(category = 'settlement' AND (subtype IN ('city', 'town') OR (` + population + `) >= ` +
		strconv.Itoa(majorPlacePopulation) + `))`
}

// bigCitySQL is isBigCity for an osm_pois row.
func bigCitySQL(population string) string {
	return `(category = 'settlement' AND (subtype = 'city' OR (` + population + `) >= ` +
		strconv.Itoa(bigCityPopulation) + `))`
}

// scoreSQL is rankScore for a place, from the columns sim, prom and dist_m;
// similarity() returns real, computed here in float8 like in Go.
var scoreSQL = sqlFloat(similarityWeight) + ` * sim::float8 + prom - COALESCE(log(1 + dist_m / 1000), 0)`

// placeOrderSQL orders place rows within one match kind: the columns big,
// pop, dist_m, score, osm_id and object_kind as compareResults orders places.
const placeOrderSQL = `big DESC, CASE WHEN big THEN pop END DESC NULLS LAST,
	CASE WHEN big THEN dist_m END NULLS LAST, score DESC, osm_id, object_kind`

// PopulationSQL is the population of an osm_pois row (see populationSQL),
// for other queries over places.
const PopulationSQL = populationSQL

// ObjectKindSQL is the kind of the map object of an osm_pois row (see
// MapObject).
const ObjectKindSQL = `CASE osm_type WHEN 'N' THEN 'node' WHEN 'W' THEN 'way' WHEN 'R' THEN 'relation' ELSE '' END`

// GeometryKindSQL is the geometry kind of a row with a geom column, empty for
// another geometry type.
const GeometryKindSQL = `CASE WHEN GeometryType(geom) = 'POINT' THEN '` + GeometryPoint + `'
		WHEN GeometryType(geom) IN ('LINESTRING', 'MULTILINESTRING') THEN '` + GeometryLine + `'
		WHEN GeometryType(geom) IN ('POLYGON', 'MULTIPOLYGON') THEN '` + GeometryPolygon + `' ELSE '' END`

// PlaceCategoriesSQL is the condition on the place categories of the search
// (see placeCategories), the predicate of its partial name indexes.
const PlaceCategoriesSQL = placeCategories

// promoteSameNamedPlaces moves each place before the first street of the same
// name (ignoring case) and match kind that precedes it; the other results
// keep their order.
func promoteSameNamedPlaces(ranked []Result) []Result {
	type key struct {
		name  string
		match matchKind
	}
	firstStreet := map[key]int{}
	for i, r := range ranked {
		if r.Type == "street" {
			k := key{strings.ToLower(r.Name), r.match}
			if _, ok := firstStreet[k]; !ok {
				firstStreet[k] = i
			}
		}
	}
	if len(firstStreet) == 0 {
		return ranked
	}
	// before[i] lists the places that move in front of position i.
	before := map[int][]Result{}
	moved := make([]bool, len(ranked))
	for i, r := range ranked {
		if r.Type == "street" {
			continue
		}
		if j, ok := firstStreet[key{strings.ToLower(r.Name), r.match}]; ok && j < i {
			before[j] = append(before[j], r)
			moved[i] = true
		}
	}
	if len(before) == 0 {
		return ranked
	}
	out := make([]Result, 0, len(ranked))
	for i, r := range ranked {
		out = append(out, before[i]...)
		if !moved[i] {
			out = append(out, r)
		}
	}
	return out
}
