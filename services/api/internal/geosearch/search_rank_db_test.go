package geosearch

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// kmEast returns the longitude km east of lng at latitude lat.
func kmEast(lng, lat, km float64) float64 {
	return lng + km/(111.32*math.Cos(lat*math.Pi/180))
}

// kmNorth returns the latitude km north of lat.
func kmNorth(lat, km float64) float64 {
	return lat + km/111.32
}

type testPlace struct {
	id                      int64
	name, category, subtype string
	lng, lat                float64
	population              string // "" for none
}

func insertPlaces(t *testing.T, tx pgx.Tx, places ...testPlace) {
	t.Helper()
	for _, p := range places {
		category := p.category
		if category == "" {
			category = "settlement"
		}
		var tags any
		if p.population != "" {
			tags = `{"population": "` + p.population + `"}`
		}
		if _, err := tx.Exec(context.Background(), `INSERT INTO osm_pois (osm_id, name, category, type, subtype, tags, geom, osm_type)
			VALUES ($1, $2, $3, 'place', $4, $5::jsonb, ST_SetSRID(ST_MakePoint($6, $7), 4326), 'N')`,
			p.id, p.name, category, p.subtype, tags, p.lng, p.lat); err != nil {
			t.Fatal(err)
		}
	}
}

func searchNames(t *testing.T, tx pgx.Tx, opts SearchOptions) []Result {
	t.Helper()
	got, err := searchLocal(NewLocalDBSearcher(tx), context.Background(), opts)
	if err != nil {
		t.Fatalf("%q: SearchLocal: %v", opts.Query, err)
	}
	return got
}

func names(results []Result) []string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.Name + "/" + r.Subtype
	}
	return out
}

const refLng, refLat = 10.0, 47.0

var ref = &Point{Lat: refLat, Lng: refLng}

// R1: a hamlet 10 km away ranks before a village of the same name 300 km
// away, also when more such villages than the limit exist.
func TestLocalSearchRanksNearHamletBeforeFarVillages(t *testing.T) {
	tx := localSearchTestTx(t)
	const limit = 5
	places := []testPlace{{id: -1100001, name: "Wzrone", subtype: "hamlet", lng: kmEast(refLng, refLat, 10), lat: refLat}}
	for i := range limit + 1 {
		places = append(places, testPlace{id: -1100010 - int64(i), name: "Wzrone", subtype: "village",
			lng: refLng + float64(i)*0.01, lat: kmNorth(refLat, 300)})
	}
	insertPlaces(t, tx, places...)
	got := searchNames(t, tx, SearchOptions{Query: "Wzrone", Type: "place", Limit: limit, Near: ref})
	if len(got) != limit || got[0].Subtype != "hamlet" {
		t.Fatalf("results = %q, want the near hamlet first", names(got))
	}
	if d := got[0].DistanceM; d == nil || math.Abs(*d-10000) > 200 {
		t.Fatalf("hamlet distance = %v, want about 10 km", d)
	}
}

// R2: a city 800 km away ranks before a hamlet of the same name 5 km away.
func TestLocalSearchRanksFarCityBeforeNearHamlet(t *testing.T) {
	tx := localSearchTestTx(t)
	insertPlaces(t, tx,
		testPlace{id: -1100101, name: "Wzrtwo", subtype: "hamlet", lng: kmEast(refLng, refLat, 5), lat: refLat},
		testPlace{id: -1100102, name: "Wzrtwo", subtype: "city", lng: refLng, lat: kmNorth(refLat, 800)},
	)
	got := searchNames(t, tx, SearchOptions{Query: "Wzrtwo", Type: "all", Limit: 5, Near: ref})
	if strings.Join(names(got), ",") != "Wzrtwo/city,Wzrtwo/hamlet" {
		t.Fatalf("results = %q, want the city first", names(got))
	}
}

// R3: an exact match 400 km away ranks before a prefix match 1 km away.
func TestLocalSearchRanksFarExactBeforeNearPrefix(t *testing.T) {
	tx := localSearchTestTx(t)
	insertPlaces(t, tx,
		testPlace{id: -1100201, name: "Wzrthree", subtype: "hamlet", lng: refLng, lat: kmNorth(refLat, 400)},
		testPlace{id: -1100202, name: "Wzrthreeby", subtype: "village", lng: kmEast(refLng, refLat, 1), lat: refLat},
	)
	got := searchNames(t, tx, SearchOptions{Query: "Wzrthree", Type: "all", Limit: 5, Near: ref})
	if len(got) != 2 || got[0].Name != "Wzrthree" {
		t.Fatalf("results = %q, want the exact match first", names(got))
	}
}

// R4: without a reference point: city, village, hamlet, then osm_id.
func TestLocalSearchRanksBySizeWithoutReferencePoint(t *testing.T) {
	tx := localSearchTestTx(t)
	insertPlaces(t, tx,
		testPlace{id: -1100301, name: "Wzrfour", subtype: "hamlet", lng: 10, lat: 47},
		testPlace{id: -1100302, name: "Wzrfour", subtype: "hamlet", lng: 11, lat: 47},
		testPlace{id: -1100303, name: "Wzrfour", subtype: "village", lng: 12, lat: 47},
		testPlace{id: -1100304, name: "Wzrfour", subtype: "city", lng: 13, lat: 47},
	)
	got := searchNames(t, tx, SearchOptions{Query: "Wzrfour", Type: "place", Limit: 5})
	if strings.Join(names(got), ",") != "Wzrfour/city,Wzrfour/village,Wzrfour/hamlet,Wzrfour/hamlet" {
		t.Fatalf("results = %q", names(got))
	}
	if got[2].osmID != -1100302 || got[3].osmID != -1100301 {
		t.Fatalf("hamlets in osm_id order: %d, %d", got[2].osmID, got[3].osmID)
	}
}

// R5: a village with 50 000 inhabitants ranks before a town without
// population, for an exact and for a prefix query (major places).
func TestLocalSearchRanksPopulousVillageBeforeTown(t *testing.T) {
	tx := localSearchTestTx(t)
	insertPlaces(t, tx,
		testPlace{id: -1100401, name: "Wzrfive", subtype: "town", lng: kmEast(refLng, refLat, 20), lat: refLat},
		testPlace{id: -1100402, name: "Wzrfive", subtype: "village", lng: kmEast(refLng, refLat, -20), lat: refLat, population: "50000"},
		testPlace{id: -1100403, name: "Wzrfivea", subtype: "village", lng: kmEast(refLng, refLat, -20), lat: refLat},
	)
	for _, query := range []string{"Wzrfive", "Wzrfiv"} {
		got := searchNames(t, tx, SearchOptions{Query: query, Type: "place", Limit: 5, Near: ref})
		if len(got) < 2 || got[0].osmID != -1100402 || got[1].osmID != -1100401 {
			t.Fatalf("%s: results = %q, want the populous village, then the town", query, names(got))
		}
		if query == "Wzrfiv" && (got[0].match != matchMajorPlace || got[1].match != matchMajorPlace) {
			t.Fatalf("%s: match kinds %d, %d, want major places", query, got[0].match, got[1].match)
		}
	}
}

// R6: a place ranks before a street of the same name, even when the street
// is near and the place far.
func TestLocalSearchRanksPlaceBeforeSameNamedStreet(t *testing.T) {
	tx := localSearchTestTx(t)
	insertPlaces(t, tx, testPlace{id: -1100501, name: "Wzrsix", subtype: "village", lng: kmEast(refLng, refLat, 50), lat: refLat})
	if _, err := tx.Exec(context.Background(), `INSERT INTO osm_ways (osm_id, name, highway, geom)
		VALUES (-1100502, 'Wzrsix', 'residential', ST_SetSRID(ST_MakeLine(ST_MakePoint($1, $2), ST_MakePoint($1 + 0.001, $2)), 4326))`,
		kmEast(refLng, refLat, 1), refLat); err != nil {
		t.Fatal(err)
	}
	got := searchNames(t, tx, SearchOptions{Query: "Wzrsix", Type: "all", Limit: 5, Near: ref})
	if len(got) != 2 || got[0].Type != "settlement" || got[1].Type != "street" {
		t.Fatalf("results = %q, want the place first", resultKeys(got))
	}
}

// R7: population values that are not plain numbers do not fail the query
// and count as documented.
func TestLocalSearchParsesPopulation(t *testing.T) {
	tx := localSearchTestTx(t)
	insertPlaces(t, tx,
		testPlace{id: -1100601, name: "Wzrseven", subtype: "village", lng: 10, lat: 47, population: "1 735"},
		testPlace{id: -1100602, name: "Wzrseven", subtype: "village", lng: 11, lat: 47, population: "1.990"},
		testPlace{id: -1100603, name: "Wzrseven", subtype: "village", lng: 12, lat: 47, population: "about 300"},
		testPlace{id: -1100604, name: "Wzrseven", subtype: "village", lng: 13, lat: 47, population: "0"},
		testPlace{id: -1100605, name: "Wzrseven", subtype: "village", lng: 14, lat: 47, population: "12'000"},
	)
	got := searchNames(t, tx, SearchOptions{Query: "Wzrseven", Type: "place", Limit: 10})
	pop := map[int64]int64{}
	for _, r := range got {
		pop[r.osmID] = r.population
	}
	want := map[int64]int64{-1100601: 1735, -1100602: 1990, -1100603: 0, -1100604: 0, -1100605: 12000}
	for id, p := range want {
		if pop[id] != p {
			t.Errorf("osm_id %d: population %d, want %d", id, pop[id], p)
		}
	}
	// 12 000 inhabitants make a major place: first, before the villages.
	if got[0].osmID != -1100605 {
		t.Fatalf("results = %q, want the populous village first", names(got))
	}
}

// The SQL ranking of the place queries orders like rankLocalResults, and
// the prominence expression computes like prominence().
func TestPlaceRankingSQLMatchesGo(t *testing.T) {
	tx := localSearchTestTx(t)
	var places []testPlace
	subtypes := []string{"city", "town", "village", "suburb", "hamlet", "neighbourhood", "isolated_dwelling", "locality"}
	pops := []string{"", "", "800", "15000", "", "250000", "", "3 000"}
	for i := range 24 {
		places = append(places, testPlace{
			id: -1100700 - int64(i), name: "Wzrcmp", subtype: subtypes[i%len(subtypes)],
			lng: kmEast(refLng, refLat, float64((i*37)%400)), lat: kmNorth(refLat, float64((i*53)%300)),
			population: pops[(i*3)%len(pops)],
		})
	}
	places = append(places, testPlace{id: -1100799, name: "Wzrcmp", category: "summit", subtype: "peak", lng: 10.2, lat: 47.1})
	insertPlaces(t, tx, places...)
	for _, near := range []*Point{nil, ref} {
		got := searchNames(t, tx, SearchOptions{Query: "Wzrcmp", Type: "place", Limit: 25, Near: near})
		if len(got) != len(places) {
			t.Fatalf("results = %d, want %d", len(got), len(places))
		}
		ranked := rankLocalResults(got, 0)
		for i := range got {
			if got[i].osmID != ranked[i].osmID {
				t.Fatalf("near %v: SQL order %v differs from Go order %v at %d", near != nil, ids(got), ids(ranked), i)
			}
		}
	}

	for _, tc := range []struct {
		category, subtype, pop string
		popValue               int64
	}{
		{"settlement", "town", "", 0}, {"settlement", "village", "50000", 50000}, {"settlement", "hamlet", "", 0},
		{"summit", "peak", "", 0}, {"settlement", "locality", "20", 20}, {"settlement", "city", "2000000", 2000000},
	} {
		var got float64
		if err := tx.QueryRow(context.Background(),
			`SELECT `+prominenceSQL("$3::bigint")+` FROM (SELECT $1::text AS category, $2::text AS subtype) v`,
			tc.category, tc.subtype, tc.popValue).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := prominence(tc.category, tc.subtype, tc.popValue); math.Abs(got-want) > 1e-9 {
			t.Errorf("%s/%s/%d: SQL prominence %v, Go %v", tc.category, tc.subtype, tc.popValue, got, want)
		}
	}
}

func ids(results []Result) []int64 {
	out := make([]int64, len(results))
	for i, r := range results {
		out[i] = r.osmID
	}
	return out
}

// R8: with a reference point a common street name reads the same segments
// as one sort of all its segments by distance would, across the rings.
func TestLocalSearchNearReadsNearestSegments(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	var ways []testWay
	id := int64(-1100800)
	add := func(n int, fromDeg, stepDeg float64) {
		for i := range n {
			// Segments far apart (more than streetSegmentGapM), so each is
			// its own street.
			ways = append(ways, testWay{id, "Wzreight", "residential", refLng + fromDeg + float64(i)*stepDeg, 0.001})
			id--
		}
	}
	add(5, 0.05, 0.05) // inside the first ring
	add(10, 0.35, 0.1) // second ring
	add(15, 1.6, 0.1)  // beyond
	insertWays(t, tx, ways...)
	in := queryInput{text: "Wzreight", limit: 5, near: &Point{Lat: 47, Lng: refLng}, streets: true}
	k := streetSegmentsPerName(in.limit)
	q := buildStreetNameQuery(in)
	rows, err := tx.Query(ctx, q.sql, q.args...)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, vals[7].(int64))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	wantRows, err := tx.Query(ctx, `SELECT osm_id FROM osm_ways WHERE name = 'Wzreight'
		ORDER BY geom <-> ST_SetSRID(ST_MakePoint(10, 47), 4326), osm_id LIMIT $1`, k)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(wantRows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(got) != k {
		t.Fatalf("segments %v, want the %d nearest %v", got, k, want)
	}
}

// P1: a house number is split off, the street found by prefix, and no
// similarity query runs.
func TestLocalSearchSplitsHouseNumber(t *testing.T) {
	tx := localSearchTestTx(t)
	insertWays(t, tx,
		testWay{-1100901, "Wzhauptstraße", "residential", 10, 0.001},
		testWay{-1100902, "Wzvia Esempio", "residential", 11, 0.001},
		testWay{-1100903, "Wzrue Exemple", "residential", 12, 0.001},
	)
	for query, want := range map[string]string{
		"Wzhauptstraße 4":   "Wzhauptstraße",
		"Wzhauptstraße 12a": "Wzhauptstraße",
		"Wzhauptstr. 4":     "Wzhauptstraße",
		"Wzhauptstr.4":      "Wzhauptstraße",
		"Wzvia Esempio 3/5": "Wzvia Esempio",
		"Wzvia Esempio, 3":  "Wzvia Esempio",
		"12 Wzrue Exemple":  "Wzrue Exemple",
	} {
		db := &countingQueryer{inner: tx}
		res, err := NewLocalDBSearcher(db).SearchLocal(context.Background(), SearchOptions{Query: query, Type: "all", Limit: 5})
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if len(res.Results) != 1 || res.Results[0].Name != want || !res.AddressDetected || !res.HasStrongMatch {
			t.Errorf("%s: results %q address %v, want %s", query, resultKeys(res.Results), res.AddressDetected, want)
		}
		if n := db.similarQueries(); n != 0 {
			t.Errorf("%s: ran %d similarity queries, want none", query, n)
		}
	}
}

// P3: a postcode alone finds nothing locally and reports the address; P4: a
// street name that ends in a number is found whole.
func TestLocalSearchPostcodeAndNumberedNames(t *testing.T) {
	tx := localSearchTestTx(t)
	insertWays(t, tx, testWay{-1101001, "Wzroute 66", "secondary", 10, 0.001})

	res, err := NewLocalDBSearcher(tx).SearchLocal(context.Background(), SearchOptions{Query: "12345", Type: "all", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 0 || !res.AddressDetected || res.HasStrongMatch {
		t.Fatalf("postcode: %+v", res)
	}

	res, err = NewLocalDBSearcher(tx).SearchLocal(context.Background(), SearchOptions{Query: "Wzroute 66", Type: "all", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].Name != "Wzroute 66" || res.Results[0].match != matchExact || res.AddressDetected {
		t.Fatalf("numbered name: %q address %v", resultKeys(res.Results), res.AddressDetected)
	}
}

// A search leaves the caller's transaction as it was: the read-only mode
// and statement timeout of each query end with its savepoint.
func TestLocalSearchRestoresTransactionSettings(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	if _, err := searchLocal(NewLocalDBSearcher(tx), ctx, SearchOptions{Query: "Vq", Type: "all", Limit: 5}); err != nil {
		t.Fatal(err)
	}
	var timeout, readOnly string
	if err := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout'), current_setting('transaction_read_only')`).Scan(&timeout, &readOnly); err != nil {
		t.Fatal(err)
	}
	if readOnly != "off" {
		t.Fatalf("transaction_read_only = %s after the search", readOnly)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO osm_ways (osm_id, name, highway, geom)
		VALUES (-1101101, 'Wzafter', 'residential', ST_SetSRID(ST_MakeLine(ST_MakePoint(1, 1), ST_MakePoint(1.001, 1)), 4326))`); err != nil {
		t.Fatalf("write after search: %v", err)
	}
	var before string
	if err := tx.QueryRow(ctx, `SELECT reset_val FROM pg_settings WHERE name = 'statement_timeout'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if timeout != before && !(timeout == "0" && before == "0") {
		t.Fatalf("statement_timeout = %s after the search, want %s", timeout, before)
	}
}

// Each query runs read-only with custom plans and a statement timeout.
func TestLocalQuerySettings(t *testing.T) {
	tx := localSearchTestTx(t)
	start := time.Now()
	l := &localSearch{s: NewLocalDBSearcher(tx), deadline: start.Add(searchBudget), hard: start.Add(hardSearchLimit)}
	var mode, readOnly, timeout string
	ran, err := l.query(context.Background(), builtQuery{sql: `SELECT current_setting('plan_cache_mode'),
		current_setting('transaction_read_only'), current_setting('statement_timeout')`}, false,
		func(rows pgx.Rows) error { return rows.Scan(&mode, &readOnly, &timeout) })
	if err != nil || !ran {
		t.Fatalf("query ran %v: %v", ran, err)
	}
	if mode != "force_custom_plan" || readOnly != "on" || timeout == "0" {
		t.Fatalf("plan_cache_mode %s, read only %s, statement_timeout %s", mode, readOnly, timeout)
	}
}

// A statement timeout drops the query; a cancellation by the caller is an
// error.
func TestTimeoutOrErr(t *testing.T) {
	tx := localSearchTestTx(t)
	ctx := context.Background()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sp.Rollback(ctx) }()
	if _, err := sp.Exec(ctx, "SET LOCAL statement_timeout = 10"); err != nil {
		t.Fatal(err)
	}
	_, err = sp.Exec(ctx, "SELECT pg_sleep(1)")
	if err == nil {
		t.Fatal("no timeout")
	}
	if got := timeoutOrErr(ctx, err); got != nil {
		t.Fatalf("statement timeout = %v, want dropped", got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got := timeoutOrErr(cancelled, err); !errors.Is(got, err) {
		t.Fatalf("cancelled = %v, want the error", got)
	}
}

// The hard limit of the search ends a query without error; a cancellation
// by the caller stays an error.
func TestOwnTimeoutOrErr(t *testing.T) {
	err := errors.New("query failed")
	ctx := context.Background()
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if got := ownTimeoutOrErr(ctx, expired, err); got != nil {
		t.Errorf("hard limit: %v, want nil", got)
	}
	caller, cancelCaller := context.WithCancel(ctx)
	cancelCaller()
	inner, cancelInner := context.WithDeadline(caller, time.Now().Add(time.Second))
	defer cancelInner()
	if got := ownTimeoutOrErr(caller, inner, err); got != err {
		t.Errorf("caller cancelled: %v, want the error", got)
	}
	if got := ownTimeoutOrErr(ctx, ctx, err); got != err {
		t.Errorf("other error: %v, want the error", got)
	}
}
