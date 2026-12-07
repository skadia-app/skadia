package geosearch

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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
		got, err := NewLocalDBSearcher(db).SearchLocal(context.Background(), SearchOptions{Query: query, Type: "all", Limit: 10})
		if err != nil {
			t.Fatalf("%s: SearchLocal: %v", query, err)
		}
		want := []string{
			"Vq/settlement/town", // exact; places before streets, the larger place first
			"Vq/settlement/hamlet",
			"Vq/street/track", // streets of one name in osm_id order
			"Vq/street/residential",
			"Vqrin/settlement/village", // prefix, by similarity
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
	got, err := NewLocalDBSearcher(db).SearchLocal(ctx, SearchOptions{Query: "Vqrim", Type: "all", Limit: 10})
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
	got, err = NewLocalDBSearcher(db).SearchLocal(ctx, SearchOptions{Query: "Vqlame", Type: "all", Limit: 10})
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
	got, err = NewLocalDBSearcher(db).SearchLocal(ctx, SearchOptions{Query: "Vqlane", Type: "all", Limit: 1})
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
	got, err = NewLocalDBSearcher(tx).SearchLocal(ctx, SearchOptions{Query: "Vqri", Type: "place", Limit: 10})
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
	for i := range limit + 3 {
		if _, err := tx.Exec(ctx, `INSERT INTO osm_ways (osm_id, name, highway, geom)
			VALUES ($1, 'Vqxoer Str', 'residential', ST_SetSRID(ST_MakeLine(ST_MakePoint(13, 46), ST_MakePoint(13.001, 46)), 4326))`,
			-930000-i); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type)
			VALUES (-940001, 'Bad Vqxo', 'settlement', 'place', 'town', ST_SetSRID(ST_MakePoint(13.5, 46.5), 4326), 'N')`,
		// Similar but not a whole word: stays behind the prefix matches.
		`INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type)
			VALUES (-940002, 'Vqxa', 'settlement', 'place', 'hamlet', ST_SetSRID(ST_MakePoint(13.6, 46.6), 4326), 'N')`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	db := &countingQueryer{inner: tx}
	got, err := NewLocalDBSearcher(db).SearchLocal(ctx, SearchOptions{Query: "Vqxo", Type: "all", Limit: limit})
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
		{"streets", "idx_osm_ways_name_lower", func() string { q, _ := buildStreetNameQuery(SearchOptions{Query: "x", Limit: 8}); return q }()},
		{"streets near", "idx_osm_ways_name_lower", func() string {
			q, _ := buildStreetNameQuery(SearchOptions{Query: "x", Limit: 8, Near: &Point{Lat: 47, Lng: 11}})
			return q
		}()},
		{"places", "idx_osm_pois_place_name_lower", func() string { q, _ := buildPlaceNameQuery(SearchOptions{Query: "x", Limit: 8}); return q }()},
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
		got, err := NewLocalDBSearcher(tx).SearchLocal(context.Background(), SearchOptions{Query: query, Type: "all", Limit: 10})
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
	got, err := NewLocalDBSearcher(tx).SearchLocal(context.Background(), SearchOptions{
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
