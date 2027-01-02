package geosearch

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// localSearchTestTx opens a transaction on the test database with a small
// set of synthetic streets and places. The rows are rolled back after the
// test, so other tests never see them.
func localSearchTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })

	line := func(lng, lat float64) string {
		return "ST_SetSRID(ST_MakeLine(ST_MakePoint(" + ftoa(lng) + "," + ftoa(lat) + "), ST_MakePoint(" + ftoa(lng+0.001) + "," + ftoa(lat) + ")), 4326)"
	}
	point := func(lng, lat float64) string {
		return "ST_SetSRID(ST_MakePoint(" + ftoa(lng) + "," + ftoa(lat) + "), 4326)"
	}
	stmts := []string{
		// Streets: two exact matches far apart, one prefix match.
		"INSERT INTO osm_ways (osm_id, name, highway, geom) VALUES (-910001, 'Vq', 'residential', " + line(10.0, 47.0) + ")",
		"INSERT INTO osm_ways (osm_id, name, highway, geom) VALUES (-910002, 'Vq', 'track', " + line(12.0, 48.0) + ")",
		"INSERT INTO osm_ways (osm_id, name, highway, geom) VALUES (-910003, 'Vqlane', 'residential', " + line(10.1, 47.1) + ")",
		// Places: two exact matches (the hamlet first in the table), two
		// prefix matches, one name that is only similar, one category the
		// place search does not cover.
		"INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES (-920001, 'Vq', 'settlement', 'place', 'hamlet', " + point(11.0, 47.0) + ", 'N')",
		"INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES (-920002, 'Vq', 'settlement', 'place', 'town', " + point(11.5, 47.5) + ", 'N')",
		"INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES (-920003, 'Vqrin', 'settlement', 'place', 'village', " + point(11.2, 47.2) + ", 'N')",
		"INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES (-920004, 'Vqwater', 'summit', 'natural', 'peak', " + point(11.3, 47.3) + ", 'N')",
		"INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES (-920005, 'Ober Vq', 'settlement', 'place', 'village', " + point(11.4, 47.4) + ", 'N')",
		"INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES (-920006, 'Vqcafe', 'gastronomy', 'amenity', 'cafe', " + point(11.6, 47.6) + ", 'N')",
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return tx
}

// searchLocal returns the results of a local search.
func searchLocal(s *LocalDBSearcher, ctx context.Context, opts SearchOptions) ([]Result, error) {
	res, err := s.SearchLocal(ctx, opts)
	return res.Results, err
}

func ftoa(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// countingQueryer records the SQL of every query.
type countingQueryer struct {
	inner   Queryer
	queries []string
}

func (q *countingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries = append(q.queries, sql)
	return q.inner.Query(ctx, sql, args...)
}

// Begin opens a transaction that records its queries too; the search runs
// every query in its own transaction.
func (q *countingQueryer) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.inner.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return countingTx{Tx: tx, q: q}, nil
}

type countingTx struct {
	pgx.Tx
	q *countingQueryer
}

func (t countingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.q.queries = append(t.q.queries, sql)
	return t.Tx.Query(ctx, sql, args...)
}

func (q *countingQueryer) similarQueries() int {
	return q.similarQueriesOn("osm_ways") + q.similarQueriesOn("osm_pois")
}

// similarQueriesOn counts the trigram similarity queries on table.
func (q *countingQueryer) similarQueriesOn(table string) int {
	n := 0
	for _, sql := range q.queries {
		if strings.Contains(sql, "name % $1") && strings.Contains(sql, "FROM "+table) {
			n++
		}
	}
	return n
}

func resultKeys(results []Result) []string {
	keys := make([]string, len(results))
	for i, r := range results {
		keys[i] = r.Name + "/" + r.Type + "/" + r.Subtype
	}
	return keys
}

func TestLocalSearchShortQueryRanksExactThenPrefixWithoutSimilar(t *testing.T) {
	tx := localSearchTestTx(t)
	for _, query := range []string{"Vq", "vq", "VQ"} {
		db := &countingQueryer{inner: tx}
		got, err := searchLocal(NewLocalDBSearcher(db), context.Background(), SearchOptions{Query: query, Type: "all", Limit: 10})
		if err != nil {
			t.Fatalf("%s: SearchLocal: %v", query, err)
		}
		want := []string{
			"Vq/settlement/town", // exact; places before streets, the larger place first
			"Vq/settlement/hamlet",
			"Vq/street/track", // streets of one name in osm_id order
			"Vq/street/residential",
			"Vqrin/settlement/village", // prefix: by score (similarity, prominence, distance)
			"Vqlane/street/residential",
			"Vqwater/summit/peak",
		}
		if keys := resultKeys(got); strings.Join(keys, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: results = %q, want %q", query, keys, want)
		}
		for i, r := range got {
			wantMatch := matchExact
			if i >= 4 {
				wantMatch = matchPrefix
			}
			if r.match != wantMatch {
				t.Errorf("%s: result %d (%s) match = %d, want %d", query, i, r.Name, r.match, wantMatch)
			}
			if r.Source != SourceLocal {
				t.Errorf("%s: result %d source = %q", query, i, r.Source)
			}
		}
		// "Ober Vq" is similar to "Vq" (trigram similarity above the
		// threshold) but a two-character query never searches similar names.
		if n := db.similarQueries(); n != 0 {
			t.Fatalf("%s: ran %d similarity queries, want none", query, n)
		}
	}
}

func TestLocalSearchSimilarNames(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()

	// A five-character typo: no exact or prefix match. Similar places are
	// searched from four characters, similar streets only from six.
	db := &countingQueryer{inner: tx}
	got, err := searchLocal(NewLocalDBSearcher(db), ctx, SearchOptions{Query: "Vqrim", Type: "all", Limit: 10})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 1 || got[0].Name != "Vqrin" || got[0].match != matchSimilar {
		t.Fatalf("typo results = %q, want Vqrin as similar match", resultKeys(got))
	}
	if ways, pois := db.similarQueriesOn("osm_ways"), db.similarQueriesOn("osm_pois"); ways != 0 || pois != 1 {
		t.Fatalf("typo ran %d street and %d place similarity queries, want 0 and 1", ways, pois)
	}

	// A six-character typo with room left also searches similar streets.
	db = &countingQueryer{inner: tx}
	got, err = searchLocal(NewLocalDBSearcher(db), ctx, SearchOptions{Query: "Vqlame", Type: "all", Limit: 10})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 1 || got[0].Name != "Vqlane" || got[0].Type != "street" || got[0].match != matchSimilar {
		t.Fatalf("street typo results = %q, want Vqlane as similar street", resultKeys(got))
	}
	if ways := db.similarQueriesOn("osm_ways"); ways != 1 {
		t.Fatalf("street typo ran %d street similarity queries, want 1", ways)
	}

	// Matches that fill the limit leave no room for similar streets.
	db = &countingQueryer{inner: tx}
	got, err = searchLocal(NewLocalDBSearcher(db), ctx, SearchOptions{Query: "Vqlane", Type: "all", Limit: 1})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 1 || got[0].Name != "Vqlane" || got[0].match != matchExact {
		t.Fatalf("filled results = %q, want the exact street", resultKeys(got))
	}
	if ways := db.similarQueriesOn("osm_ways"); ways != 0 {
		t.Fatalf("filled limit ran %d street similarity queries, want none", ways)
	}

	// A similar name never repeats a prefix match.
	got, err = searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{Query: "Vqri", Type: "place", Limit: 10})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	seen := map[string]int{}
	for _, r := range got {
		seen[r.Name]++
	}
	if seen["Vqrin"] != 1 || got[0].Name != "Vqrin" || got[0].match != matchPrefix {
		t.Fatalf("place results = %q, want Vqrin once, as the first prefix match", resultKeys(got))
	}
}

// A place that contains the query as a whole word ranks with the prefix
// matches, even when prefix streets alone would fill the limit.
func TestLocalSearchFindsPlaceWithQueryAsWord(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	const limit = 5
	// One street of the name in each of several towns, a degree apart.
	for i := range limit + 3 {
		if _, err := tx.Exec(ctx, `INSERT INTO osm_ways (osm_id, name, highway, geom)
			VALUES ($1, 'Vqxoer Str', 'residential', ST_SetSRID(ST_MakeLine(ST_MakePoint($2, 46), ST_MakePoint($2 + 0.001, 46)), 4326))`,
			-930000-i, 5.0+float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{
		// A village: ranks with the prefix matches by similarity.
		`INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type)
			VALUES (-940001, 'Bad Vqxo', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(13.5, 46.5), 4326), 'N')`,
		// Similar but not a whole word: stays behind the prefix matches.
		`INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type)
			VALUES (-940002, 'Vqxa', 'settlement', 'place', 'hamlet', ST_SetSRID(ST_MakePoint(13.6, 46.6), 4326), 'N')`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	db := &countingQueryer{inner: tx}
	got, err := searchLocal(NewLocalDBSearcher(db), ctx, SearchOptions{Query: "Vqxo", Type: "all", Limit: limit})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != limit {
		t.Fatalf("results = %q, want %d", resultKeys(got), limit)
	}
	if got[0].Name != "Bad Vqxo" || got[0].match != matchPrefix {
		t.Fatalf("results = %q, want Bad Vqxo first as a whole-word match", resultKeys(got))
	}
	for _, r := range got[1:] {
		if r.Name != "Vqxoer Str" {
			t.Fatalf("results = %q, want the prefix streets after Bad Vqxo", resultKeys(got))
		}
	}
	if ways := db.similarQueriesOn("osm_ways"); ways != 0 {
		t.Fatalf("four-character query ran %d street similarity queries, want none", ways)
	}

}

// The name queries must use the name btree indexes also as prepared
// statements with a generic plan; a sequential scan of the street table
// would take minutes on a large map extract.
func TestLocalSearchNameQueriesUseNameIndexes(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	for _, stmt := range []string{
		"SET LOCAL plan_cache_mode = force_generic_plan",
		"SET LOCAL enable_seqscan = off",
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	// EXPLAIN (GENERIC_PLAN) takes the statement with its $n placeholders;
	// send it as a plain simple-protocol query without arguments.
	explain := func(query string) string {
		results, err := tx.Conn().PgConn().Exec(ctx, "EXPLAIN (GENERIC_PLAN) "+query).ReadAll()
		if err != nil {
			t.Fatalf("explain: %v\n%s", err, query)
		}
		var sb strings.Builder
		for _, res := range results {
			for _, row := range res.Rows {
				sb.Write(row[0])
				sb.WriteByte('\n')
			}
		}
		return sb.String()
	}
	for _, tc := range []struct {
		name, index string
		query       string
	}{
		{"streets", "idx_osm_ways_name_lower", buildStreetNameQuery(queryInput{text: "x", limit: 8}).sql},
		{"streets near", "idx_osm_ways_name_lower", buildStreetNameQuery(queryInput{text: "x", limit: 8, near: &Point{Lat: 47, Lng: 11}}).sql},
		{"places", "idx_osm_pois_place_name_lower", buildPlaceNameQuery(queryInput{text: "x", limit: 8}).sql},
		{"places near", "idx_osm_pois_place_name_lower", buildPlaceNameQuery(queryInput{text: "x", limit: 8, near: &Point{Lat: 47, Lng: 11}}).sql},
	} {
		plan := explain(tc.query)
		if !strings.Contains(plan, "Index Only Scan using "+tc.index) {
			t.Errorf("%s: plan does not read the distinct names from %s with an index-only scan:\n%s", tc.name, tc.index, plan)
		}
	}
}

func TestLocalSearchTreatsQueryLiterally(t *testing.T) {
	tx := localSearchTestTx(t)
	for _, query := range []string{"V%", "V_", `V\`} {
		got, err := searchLocal(NewLocalDBSearcher(tx), context.Background(), SearchOptions{Query: query, Type: "all", Limit: 10})
		if err != nil {
			t.Fatalf("%q: SearchLocal: %v", query, err)
		}
		if len(got) != 0 {
			t.Fatalf("%q: results = %q, want none", query, resultKeys(got))
		}
	}
}

func TestLocalSearchNearOrdersEqualStreetsByDistance(t *testing.T) {
	tx := localSearchTestTx(t)
	got, err := searchLocal(NewLocalDBSearcher(tx), context.Background(), SearchOptions{
		Query: "Vq",
		Type:  "street",
		Limit: 10,
		Near:  &Point{Lat: 48.0, Lng: 12.0},
	})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	want := []string{"Vq/street/track", "Vq/street/residential", "Vqlane/street/residential"}
	if keys := resultKeys(got); strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("results = %q, want %q", keys, want)
	}
	for _, r := range got {
		if r.DistanceM == nil {
			t.Fatalf("result %s has no distance", r.Name)
		}
	}
	if *got[0].DistanceM >= *got[1].DistanceM {
		t.Fatalf("distances = %v, %v, want the nearer exact match first", *got[0].DistanceM, *got[1].DistanceM)
	}
}

// insertWays adds street segments as straight lines along latitude 47 from
// lng to lng+length (degrees).
func insertWays(t *testing.T, tx pgx.Tx, rows ...testWay) {
	t.Helper()
	for _, r := range rows {
		if _, err := tx.Exec(context.Background(), `INSERT INTO osm_ways (osm_id, name, highway, geom)
			VALUES ($1, $2, $3, ST_SetSRID(ST_MakeLine(ST_MakePoint($4, 47), ST_MakePoint($4 + $5, 47)), 4326))`,
			r.id, r.name, r.highway, r.lng, r.length); err != nil {
			t.Fatal(err)
		}
	}
}

// The segments of one street come back as one result; a street of the same
// name in another town stays a separate result.
func TestLocalSearchCollapsesStreetSegments(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	type way = testWay
	// At latitude 47 a degree of longitude is about 76 km: the first three
	// segments are a chain with gaps of about 80 and 300 m (the first and the
	// last are 1.4 km apart), the fourth is 38 km away.
	insertWays(t, tx,
		way{-950009, "Wzxroad", "residential", 10.000, 0.001},
		way{-950008, "Wzxroad", "secondary", 10.002, 0.014},
		way{-950007, "Wzxroad", "track", 10.020, 0.001},
		way{-950001, "Wzxroad", "service", 10.500, 0.001},
	)
	// The outline of a square is longer than every segment of the street.
	insertSquare(t, tx, -950010, "Wzxroad", 10.021)
	insertSquare(t, tx, -950011, "Wzxplaza", 10.021)

	got, err := searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{Query: "Wzxroad", Type: "all", Limit: 5})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if keys := resultKeys(got); strings.Join(keys, ",") != "Wzxroad/street/secondary,Wzxroad/street/service" {
		t.Fatalf("results = %q, want the merged street (road type of its longest segment), then the other town", keys)
	}
	// The merged street lies at the middle of its longest segment.
	if lng := got[0].Lng; lng < 10.008 || lng > 10.010 {
		t.Fatalf("merged street at lng %v, want the middle of the longest segment (10.009)", lng)
	}

	// With a reference point the nearer street comes first, and a merged
	// street is as far away as its nearest segment.
	got, err = searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{
		Query: "Wzxroad", Type: "street", Limit: 5, Near: &Point{Lat: 47, Lng: 10.0205},
	})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 2 || got[0].Subtype != "secondary" || got[1].Subtype != "service" {
		t.Fatalf("near results = %q, want the merged street, then the other town", resultKeys(got))
	}
	if d := got[0].DistanceM; d == nil || *d > 1 {
		t.Fatalf("merged street distance = %v, want 0 (the reference point is on its last segment)", d)
	}

	// A square without a street of its name can be found, too.
	got, err = searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{Query: "Wzxplaza", Type: "street", Limit: 1})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if keys := resultKeys(got); strings.Join(keys, ",") != "Wzxplaza/street/pedestrian" {
		t.Fatalf("results = %q, want the square", keys)
	}
}

// insertSquare adds the outline of a square, about 76 m wide, east of lng.
func insertSquare(t *testing.T, tx pgx.Tx, id int64, name string, lng float64) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `INSERT INTO osm_ways (osm_id, name, highway, geom, length_m, tags)
		VALUES ($1, $2, 'pedestrian', ST_Translate(ST_GeomFromText('LINESTRING(0 47, 0.001 47, 0.001 47.001, 0 47)', 4326), $3, 0), 9000, '{"area":"yes"}')`,
		id, name, lng); err != nil {
		t.Fatal(err)
	}
}

// A square between two streets of its name, 1.4 km apart, neither joins them
// nor brings them nearer, whether its id is lower or higher than theirs.
func TestLocalSearchKeepsStreetsAtASquareApart(t *testing.T) {
	seed := testdb.Open(t)
	remove := func() {
		if _, err := seed.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id BETWEEN -951005 AND -951003`); err != nil {
			t.Error(err)
		}
	}
	remove()
	t.Cleanup(remove)
	if err := pgx.BeginFunc(t.Context(), seed, func(tx pgx.Tx) error {
		insertWays(t, tx,
			testWay{-951005, "Wzyroad", "residential", 10.000, 0.001},
			testWay{-951003, "Wzyroad", "secondary", 10.020, 0.001},
		)
		insertSquare(t, tx, -951004, "Wzyroad", 10.010)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pool, _ := strict.Open(t)
	ctx := dbaccount.As(t.Context(), "00000000-0000-4000-8000-000000951000")
	got, err := searchLocal(NewLocalDBSearcher(pool), ctx, SearchOptions{
		Query: "Wzyroad", Type: "street", Limit: 5, Near: &Point{Lat: 47, Lng: 10.0108},
	})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if keys := resultKeys(got); strings.Join(keys, ",") != "Wzyroad/street/secondary,Wzyroad/street/residential" {
		t.Fatalf("results = %q, want both streets", keys)
	}
	if d := got[0].DistanceM; d == nil || *d < 600 {
		t.Fatalf("distance of the street = %v, want about 700 m, not that of the square", d)
	}
}

// Cities and towns that start with the query or contain it as a whole word
// rank before smaller places and streets that start with the query, even
// with a lower similarity; an exact match still comes first.
func TestLocalSearchRanksMajorPlacesBeforePrefixMatches(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	place := func(id int64, name, subtype string) string {
		return `INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type)
			VALUES (` + strconv.FormatInt(id, 10) + `, '` + name + `', 'settlement', 'place', '` + subtype + `', ST_SetSRID(ST_MakePoint(14, 47), 4326), 'N')`
	}
	for _, stmt := range []string{
		place(-960001, "Wzyq", "hamlet"),        // exact
		place(-960002, "Bad Wzyq", "city"),      // whole word
		place(-960003, "Wzyqa", "village"),      // prefix
		place(-960004, "Upper Wzyq", "village"), // whole word, but a village
		place(-960005, "Wzyqberg", "town"),      // prefix
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	insertWays(t, tx, testWay{-960101, "Wzyqb", "residential", 14, 0.001})

	got, err := searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{Query: "Wzyq", Type: "all", Limit: 10})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 6 {
		t.Fatalf("results = %q, want 6", resultKeys(got))
	}
	if got[0].Name != "Wzyq" || got[0].match != matchExact {
		t.Fatalf("results = %q, want the exact hamlet first", resultKeys(got))
	}
	major := map[string]bool{got[1].Name: true, got[2].Name: true}
	if !major["Bad Wzyq"] || !major["Wzyqberg"] || got[1].match != matchMajorPlace || got[2].match != matchMajorPlace {
		t.Fatalf("results = %q, want the city and the town after the exact match", resultKeys(got))
	}
	sim := map[string]float64{}
	for _, r := range got {
		sim[r.Name] = r.Similarity
		if i := slices.IndexFunc(got, func(o Result) bool { return o.Name == r.Name }); i >= 3 && r.match != matchPrefix {
			t.Fatalf("%s match = %d, want prefix", r.Name, r.match)
		}
	}
	// The ranking is not just similarity: the prefix village and the street
	// are more similar to the query than the city.
	if sim["Wzyqa"] <= sim["Bad Wzyq"] || sim["Wzyqb"] <= sim["Bad Wzyq"] {
		t.Fatalf("similarities = %v, want the village and the street above the city", sim)
	}
	// The whole-word village ranks with the prefix places by score, before
	// the prefix street.
	if got[4].Name != "Upper Wzyq" || got[5].Name != "Wzyqb" {
		t.Fatalf("results = %q, want Upper Wzyq last of the places (lowest similarity), then the street", resultKeys(got))
	}
}

type testWay = struct {
	id      int64
	name    string
	highway string
	lng     float64
	length  float64
}

// A street mapped as more segments than a name reads comes back as one
// result, and neither its exact name nor a name that filled its segment
// budget searches similar street names.
func TestLocalSearchLongStreetSkipsSimilarStreets(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	const segments = 30 // more than streetSegmentsPerName(5)
	var ways []testWay
	for i := range segments {
		// Contiguous segments of about 40 m, 1.1 km in all.
		ways = append(ways, testWay{int64(-970000 - i), "Wzqstreet", "residential", 11 + float64(i)*0.0005, 0.0005})
	}
	insertWays(t, tx, ways...)
	if segments <= streetSegmentsPerName(5) {
		t.Fatalf("test needs more than %d segments", streetSegmentsPerName(5))
	}

	for _, query := range []string{"Wzqstreet", "Wzqstree"} {
		db := &countingQueryer{inner: tx}
		got, err := searchLocal(NewLocalDBSearcher(db), ctx, SearchOptions{Query: query, Type: "all", Limit: 5})
		if err != nil {
			t.Fatalf("%s: SearchLocal: %v", query, err)
		}
		if keys := resultKeys(got); strings.Join(keys, ",") != "Wzqstreet/street/residential" {
			t.Fatalf("%s: results = %q, want the street once", query, keys)
		}
		if n := db.similarQueriesOn("osm_ways"); n != 0 {
			t.Fatalf("%s: ran %d street similarity queries, want none", query, n)
		}
	}
}

// insertCappedStreet stores a street of 40 contiguous segments of about 76 m,
// 3 km in all, east of 13 degrees. The first and the last ten have the lowest
// ids and fill the budget of the name in a search for five results. The
// longest segment, a secondary road, is one of those that query does not read.
func insertCappedStreet(t *testing.T, tx pgx.Tx, name string) {
	t.Helper()
	const segments = 40
	budget := streetSegmentsPerName(5)
	if budget != 20 {
		t.Fatalf("test needs a budget of 20 segments, have %d", budget)
	}
	var ways []testWay
	for i := range segments {
		id := int64(-980000 + i)
		if i >= budget/2 && i < segments-budget/2 {
			id += 1000
		}
		ways = append(ways, testWay{id, name, "residential", 13 + float64(i)*0.001, 0.001})
	}
	ways[segments/2].highway = "secondary"
	ways[segments/2].length = 0.0015
	insertWays(t, tx, ways...)
}

// A street whose middle segments exceed the segment budget of its name comes
// back once: a follow-up query reads the segments between its two parts. It
// runs after the place queries, so it never takes their time.
func TestLocalSearchConnectsPartsOfCappedStreet(t *testing.T) {
	tx := localSearchTestTx(t)
	insertCappedStreet(t, tx, "Wzkstreet")
	for kind, queries := range map[string]int{"street": 2, "all": 4} {
		db := &countingQueryer{inner: tx}
		got, err := searchLocal(NewLocalDBSearcher(db), context.Background(), SearchOptions{Query: "Wzkstreet", Type: kind, Limit: 5})
		if err != nil {
			t.Fatalf("SearchLocal: %v", err)
		}
		if keys := resultKeys(got); strings.Join(keys, ",") != "Wzkstreet/street/secondary" {
			t.Fatalf("%s: results = %q, want the street once, with the type of its longest segment", kind, keys)
		}
		if len(db.queries) != queries || !strings.Contains(db.queries[queries-1], "ST_MakeEnvelope") {
			t.Fatalf("%s: ran %d queries, want %d with the follow-up query last", kind, len(db.queries), queries)
		}
	}
}

// The follow-up query keeps to the area of the search, reports distances
// from the reference point, and is left out without enough time.
func TestConnectStreetsBounds(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	insertCappedStreet(t, tx, "Wzkstreet")
	areaTo := func(maxLng float64) (area []byte) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT ST_AsBinary(ST_MakeEnvelope(12.9, 46.9, $1::float8, 47.1, 4326))`, maxLng).Scan(&area); err != nil {
			t.Fatal(err)
		}
		return area
	}
	for _, tc := range []struct {
		name    string
		budget  time.Duration
		near    *Point
		area    []byte
		streets int
	}{
		{name: "whole street", budget: searchBudget, streets: 1},
		{name: "reference point", budget: searchBudget, near: &Point{Lat: 47, Lng: 13.02}, streets: 1},
		{name: "area with the street", budget: searchBudget, area: areaTo(13.1), streets: 1},
		{name: "area without the middle", budget: searchBudget, area: areaTo(13.009), streets: 2},
		{name: "too little time", budget: areaBudgetReserve + minSimilarQueryBudget/2, streets: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := queryInput{text: "Wzkstreet", limit: 5, streets: true}
			start := time.Now()
			l := &localSearch{s: NewLocalDBSearcher(tx), deadline: start.Add(searchBudget), hard: start.Add(hardSearchLimit)}
			found, err := l.queryStreets(ctx, buildStreetNameQuery(in), false)
			if err != nil {
				t.Fatal(err)
			}
			if got := collapseStreetSegments(found.segments); len(got) != 2 {
				t.Fatalf("the name query found %d streets, want the two parts", len(got))
			}
			in.near, in.area = tc.near, tc.area
			start = time.Now()
			l.deadline, l.hard = start.Add(tc.budget), start.Add(tc.budget)
			if err := l.connectStreets(ctx, in, &found); err != nil {
				t.Fatal(err)
			}
			got := collapseStreetSegments(found.segments)
			if len(got) != tc.streets {
				t.Fatalf("got %d streets, want %d", len(got), tc.streets)
			}
			if tc.near != nil && (got[0].DistanceM == nil || *got[0].DistanceM > 1) {
				t.Fatalf("distance = %v, want that of the segment at the reference point", got[0].DistanceM)
			}
		})
	}
}

// Parts farther apart than one street can span need no follow-up query.
func TestLocalSearchKeepsDistantStreetsOfCappedName(t *testing.T) {
	tx := localSearchTestTx(t)
	var ways []testWay
	for i := range 30 {
		lng := 14 + float64(i)*0.001
		if i >= 10 {
			lng += 0.2 // 15 km east
		}
		ways = append(ways, testWay{int64(-985000 + i), "Wzjstreet", "residential", lng, 0.001})
	}
	insertWays(t, tx, ways...)
	db := &countingQueryer{inner: tx}
	got, err := searchLocal(NewLocalDBSearcher(db), context.Background(), SearchOptions{Query: "Wzjstreet", Type: "street", Limit: 5})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 2 || len(db.queries) != 1 {
		t.Fatalf("results = %q with %d queries, want two streets with one query", resultKeys(got), len(db.queries))
	}
}

// A chain of same-named segments stops merging where it would span more than
// maxStreetExtentM.
func TestLocalSearchBoundsMergedStreetExtent(t *testing.T) {
	tx := localSearchTestTx(t)
	var ways []testWay
	for i := range 11 {
		// Contiguous segments of about 760 m, 8.4 km in all.
		ways = append(ways, testWay{int64(-975000 - i), "Wzpchain", "secondary", 12 + float64(i)*0.01, 0.01})
	}
	insertWays(t, tx, ways...)
	got, err := searchLocal(NewLocalDBSearcher(tx), context.Background(), SearchOptions{Query: "Wzpchain", Type: "street", Limit: 5})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("results = %q, want the 8.4 km chain as two streets", resultKeys(got))
	}
}

// A city or town that starts with the query is found even when more
// villages than the limit start with it and are more similar.
func TestLocalSearchFindsPrefixTownBehindSimilarVillages(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	for i, name := range []string{"Wzra", "Wzrb", "Wzrc", "Wzrd", "Wzre", "Wzrlongtownname"} {
		subtype := "village"
		if name == "Wzrlongtownname" {
			subtype = "town"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type)
			VALUES ($1, $2, 'settlement', 'place', $3, ST_SetSRID(ST_MakePoint(15, 47), 4326), 'N')`,
			int64(-980000-i), name, subtype); err != nil {
			t.Fatal(err)
		}
	}
	got, err := searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{Query: "Wzr", Type: "place", Limit: 3})
	if err != nil {
		t.Fatalf("SearchLocal: %v", err)
	}
	if len(got) != 3 || got[0].Name != "Wzrlongtownname" || got[0].match != matchMajorPlace {
		t.Fatalf("results = %q, want the town first", resultKeys(got))
	}
	if got[0].Similarity >= got[1].Similarity {
		t.Fatalf("similarities %v, %v: want the town less similar than the villages", got[0].Similarity, got[1].Similarity)
	}
}
