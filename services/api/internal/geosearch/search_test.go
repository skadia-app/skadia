package geosearch

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSearchServiceBuildsLocalQueriesWithProximity(t *testing.T) {
	in := queryInput{text: "Example", limit: 7, near: &Point{Lat: 1.2, Lng: 3.4}, streets: true, places: true}

	street := buildStreetSearchQuery(in)
	if len(street.args) != 5 {
		t.Fatalf("street args len = %d, want 5", len(street.args))
	}
	if street.args[0] != "Example" || street.args[1] != 7 || street.args[2] != streetSegmentsPerName(7) || street.args[3] != 3.4 || street.args[4] != 1.2 {
		t.Fatalf("street args = %#v", street.args)
	}
	pt := "ST_SetSRID(ST_MakePoint($4::float8, $5::float8), 4326)"
	if !containsAll(street.sql, []string{
		"FROM osm_ways",
		"WHERE name % $1",
		"LIMIT $2",
		"ST_Distance(w.geom::geography, " + pt + "::geography) AS dist_m",
		"ORDER BY geom <-> " + pt + ", osm_id LIMIT $3",
		"(geom <-> " + pt + ") <= 0.3",
		"NOT (geom <-> " + pt + ") <= 1.5",
	}) {
		t.Fatalf("street SQL missing expected proximity clauses:\n%s", street.sql)
	}

	place := buildPlaceSearchQuery(in)
	if len(place.args) != 4 || place.args[0] != "Example" || place.args[1] != 7 {
		t.Fatalf("place args = %#v", place.args)
	}
	if !containsAll(place.sql, []string{
		"FROM osm_pois",
		"category IN ('settlement', 'summit', 'pass')",
		"similarity(name, $1) AS sim",
		"ST_Distance(geom::geography, ST_SetSRID(ST_MakePoint($3::float8, $4::float8), 4326)::geography) AS dist_m",
	}) {
		t.Fatalf("place SQL missing expected clauses:\n%s", place.sql)
	}

	// A locality area is one more argument, applied to the names and rows.
	in.area = []byte{1}
	in.near = nil
	names := buildPlaceNameQuery(in)
	if len(names.args) != 3 || strings.Count(names.sql, "ST_Intersects(ST_PointOnSurface(p.geom), ST_GeomFromWKB($3::bytea, 4326))") != 3 {
		t.Fatalf("place name query with area: args %#v\n%s", names.args, names.sql)
	}
}

func TestSearchServiceExternalDisabledDoesNotCallProvider(t *testing.T) {
	provider := &recordingForwardProvider{}
	svc := NewService(ServiceConfig{
		Local:    emptyLocalSearcher{},
		External: provider,
		Policy:   ExternalPolicyDisabled,
		Cache:    NewCache(time.Minute),
		Quota:    NewLimiter(10, time.Hour, fixedClock()),
	})

	res, err := svc.Search(context.Background(), SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	})
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if res.ExternalStatus != ExternalStatusDisabled {
		t.Fatalf("ExternalStatus = %q, want %q", res.ExternalStatus, ExternalStatusDisabled)
	}
	if provider.calls != 0 {
		t.Fatalf("provider calls = %d, want 0", provider.calls)
	}
}

func TestSearchServiceManualConfirmDoesNotCallProvider(t *testing.T) {
	provider := &recordingForwardProvider{}
	svc := NewService(ServiceConfig{
		Local:    emptyLocalSearcher{},
		External: provider,
		Policy:   ExternalPolicyManualConfirm,
		Cache:    NewCache(time.Minute),
		Quota:    NewLimiter(10, time.Hour, fixedClock()),
	})

	res, err := svc.Search(context.Background(), SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	})
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if res.ExternalStatus != ExternalStatusRequiresUserConfirmation {
		t.Fatalf("ExternalStatus = %q, want %q", res.ExternalStatus, ExternalStatusRequiresUserConfirmation)
	}
	if provider.calls != 0 {
		t.Fatalf("provider calls = %d, want 0", provider.calls)
	}
	if res.Quota != nil && res.Quota.Used {
		t.Fatalf("quota used on manual-confirm response: %#v", res.Quota)
	}
}

func TestSearchServiceExternalUnconfiguredReportsStatus(t *testing.T) {
	svc := NewService(ServiceConfig{
		Local:  emptyLocalSearcher{},
		Policy: ExternalPolicyAllowed,
		Cache:  NewCache(time.Minute),
		Quota:  NewLimiter(10, time.Hour, fixedClock()),
	})

	res, err := svc.Search(context.Background(), SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	})
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if res.ExternalStatus != ExternalStatusUnconfigured {
		t.Fatalf("ExternalStatus = %q, want %q", res.ExternalStatus, ExternalStatusUnconfigured)
	}
	if res.Quota == nil || res.Quota.Used {
		t.Fatalf("quota = %#v, want visible state without quota use", res.Quota)
	}
}

func TestSearchServiceExternalRateLimitBlocksBeforeProvider(t *testing.T) {
	provider := &recordingForwardProvider{}
	clock := fixedClock()
	svc := NewService(ServiceConfig{
		Local:    emptyLocalSearcher{},
		External: provider,
		Policy:   ExternalPolicyAllowed,
		Cache:    NewCache(time.Minute),
		Quota:    NewLimiter(1, time.Hour, clock),
	})

	opts := SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	}
	if _, err := svc.Search(context.Background(), opts); err != nil {
		t.Fatalf("first Search returned error: %v", err)
	}
	res, err := svc.Search(context.Background(), SearchOptions{
		Query:           "different query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	})
	if err != nil {
		t.Fatalf("second Search returned error: %v", err)
	}
	if res.ExternalStatus != ExternalStatusRateLimited {
		t.Fatalf("ExternalStatus = %q, want %q", res.ExternalStatus, ExternalStatusRateLimited)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.calls)
	}
	if res.Quota == nil || res.Quota.Remaining != 0 || res.Quota.BlockingReason != "rate_limited" {
		t.Fatalf("quota = %#v, want blocked remaining=0", res.Quota)
	}
}

func TestSearchServiceExternalCacheAvoidsQuotaBurn(t *testing.T) {
	provider := &recordingForwardProvider{results: []Result{{
		Name:   "Generic Result",
		Type:   "place",
		Lat:    1.3,
		Lng:    3.5,
		Source: SourceExternal,
	}}}
	svc := NewService(ServiceConfig{
		Local:    emptyLocalSearcher{},
		External: provider,
		Policy:   ExternalPolicyAllowed,
		Cache:    NewCache(time.Minute),
		Quota:    NewLimiter(1, time.Hour, fixedClock()),
	})
	opts := SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	}

	first, err := svc.Search(context.Background(), opts)
	if err != nil {
		t.Fatalf("first Search returned error: %v", err)
	}
	second, err := svc.Search(context.Background(), opts)
	if err != nil {
		t.Fatalf("second Search returned error: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.calls)
	}
	if first.Quota == nil || !first.Quota.Used {
		t.Fatalf("first quota = %#v, want used", first.Quota)
	}
	if second.Quota == nil || second.Quota.Used {
		t.Fatalf("second quota = %#v, want cache hit without quota use", second.Quota)
	}
	if len(second.Results) != 1 || second.Results[0].Name != "Generic Result" {
		t.Fatalf("second results = %#v", second.Results)
	}
	if second.ExternalStatus != ExternalStatusCached {
		t.Fatalf("ExternalStatus = %q, want %q", second.ExternalStatus, ExternalStatusCached)
	}
}

func TestSearchServiceExternalProviderErrorReturnsUnreachable(t *testing.T) {
	provider := &recordingForwardProvider{err: errors.New("network down")}
	svc := NewService(ServiceConfig{
		Local:    emptyLocalSearcher{},
		External: provider,
		Policy:   ExternalPolicyAllowed,
		Cache:    NewCache(time.Minute),
		Quota:    NewLimiter(10, time.Hour, fixedClock()),
	})

	res, err := svc.Search(context.Background(), SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	})
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if res.ExternalStatus != ExternalStatusUnreachable {
		t.Fatalf("ExternalStatus = %q, want %q", res.ExternalStatus, ExternalStatusUnreachable)
	}
}

func TestSearchServiceManualConfirmConfirmedExecutesAndPreservesCacheFirstQuota(t *testing.T) {
	provider := &recordingForwardProvider{results: []Result{{
		Name:   "Confirmed Place",
		Type:   "place",
		Lat:    47.1,
		Lng:    11.4,
		Source: SourceExternal,
	}}}
	svc := NewService(ServiceConfig{
		Local:        emptyLocalSearcher{},
		External:     provider,
		Policy:       ExternalPolicyManualConfirm,
		Cache:        NewCache(time.Minute),
		QuotaLimiter: NewLimiterQuotaAdapter(NewLimiter(1, time.Hour, fixedClock())),
	})

	opts := SearchOptions{
		Query:            "Confirmed Place",
		Type:             "all",
		Limit:            5,
		UserID:           "user-a",
		IncludeExternal:  true,
		ConsentConfirmed: true,
	}
	first, err := svc.Search(context.Background(), opts)
	if err != nil {
		t.Fatalf("first Search returned error: %v", err)
	}
	if first.ExternalStatus != ExternalStatusAvailable || provider.calls != 1 {
		t.Fatalf("first = (%q, calls=%d), want available/1", first.ExternalStatus, provider.calls)
	}
	if first.Quota == nil || !first.Quota.Used || first.Quota.Remaining != 0 {
		t.Fatalf("first quota = %#v, want used with remaining=0", first.Quota)
	}

	// Second call hits cache without burning quota even though remaining=0.
	second, err := svc.Search(context.Background(), opts)
	if err != nil {
		t.Fatalf("second Search returned error: %v", err)
	}
	if second.ExternalStatus != ExternalStatusCached || provider.calls != 1 {
		t.Fatalf("second = (%q, calls=%d), want cached/1", second.ExternalStatus, provider.calls)
	}
	if second.Quota == nil || second.Quota.Used {
		t.Fatalf("second quota = %#v, want cache hit without quota use", second.Quota)
	}
}

func TestSearchServiceManualConfirmUnconfiguredReturnsUnconfigured(t *testing.T) {
	svc := NewService(ServiceConfig{
		Local:  emptyLocalSearcher{},
		Policy: ExternalPolicyManualConfirm,
		Cache:  NewCache(time.Minute),
		Quota:  NewLimiter(10, time.Hour, fixedClock()),
	})

	res, err := svc.Search(context.Background(), SearchOptions{
		Query:           "generic query",
		Type:            "all",
		Limit:           5,
		UserID:          "user-a",
		IncludeExternal: true,
	})
	if err != nil {
		t.Fatalf("Search returned error: %v", err)
	}
	if res.ExternalStatus != ExternalStatusUnconfigured {
		t.Fatalf("ExternalStatus = %q, want %q", res.ExternalStatus, ExternalStatusUnconfigured)
	}
	if res.ConsentRequest != nil {
		t.Fatalf("ConsentRequest = %#v, want nil when unconfigured", res.ConsentRequest)
	}
}

type emptyLocalSearcher struct{}

func (emptyLocalSearcher) SearchLocal(context.Context, SearchOptions) (LocalResult, error) {
	return LocalResult{Results: []Result{}}, nil
}

type recordingForwardProvider struct {
	calls   int
	results []Result
	err     error
}

func (p *recordingForwardProvider) ForwardSearch(_ context.Context, opts SearchOptions) ([]Result, error) {
	p.calls++
	if p.err != nil {
		return nil, p.err
	}
	if p.results != nil {
		return p.results, nil
	}
	return []Result{{
		Name:   opts.Query,
		Type:   "place",
		Lat:    1,
		Lng:    3,
		Source: SourceExternal,
	}}, nil
}

func fixedClock() func() time.Time {
	now := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return now }
}

func containsAll(s string, parts []string) bool {
	for _, part := range parts {
		if !stringsContains(s, part) {
			return false
		}
	}
	return true
}

func stringsContains(s, substr string) bool {
	return len(substr) == 0 || (len(s) >= len(substr) && containsAt(s, substr))
}

func containsAt(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

func TestRankLocalResultsOrdersWithinMatchKinds(t *testing.T) {
	dist := func(m float64) *float64 { return &m }
	results := []Result{
		{Name: "Example Lane", Type: "street", Similarity: 0.6},
		{Name: "Upper Example Road", Type: "street", Similarity: 0.5, DistanceM: dist(200)},
		{Name: "Example Road", Type: "street", Similarity: 0.5, DistanceM: dist(100)},
		{Name: "Example", Type: "street", Similarity: 1},
		{Name: "Exampleton", Type: "settlement", Similarity: 0.7},
		{Name: "Example", Type: "settlement", Similarity: 1},
		{Name: "Example Peak", Type: "summit", Similarity: 0.5},
	}
	got := rankLocalResults(results, 6)
	want := []string{
		"Example/settlement", // equal score: the place first
		"Example/street",
		"Exampleton/settlement",
		"Example Lane/street",
		"Example Peak/summit",
		"Example Road/street", // equal similarity: the nearer street first
	}
	if keys := rankKeys(got); strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("results = %q, want %q", keys, want)
	}
	if got := rankLocalResults(nil, 5); len(got) != 0 {
		t.Fatalf("empty input = %#v, want empty", got)
	}
}

func rankKeys(results []Result) []string {
	keys := make([]string, len(results))
	for i, r := range results {
		keys[i] = r.Name + "/" + r.Type
	}
	return keys
}

func TestRankLocalResultsOrdersExactPrefixSimilar(t *testing.T) {
	results := []Result{
		{Name: "Exampleville Road", Type: "street", Similarity: 0.9, match: matchSimilar},
		{Name: "Examplebrook", Type: "settlement", Similarity: 0.3, match: matchPrefix},
		{Name: "Example", Type: "street", Similarity: 1, match: matchExact},
		{Name: "Example Lane", Type: "street", Similarity: 0.5, match: matchPrefix},
		{Name: "Example", Type: "settlement", Similarity: 1, match: matchExact},
	}
	got := rankLocalResults(results, 4)
	want := []string{
		"Example/settlement", // exact: the place before the street of its name
		"Example/street",
		"Example Lane/street", // prefix: by score
		"Examplebrook/settlement",
	}
	if keys := rankKeys(got); strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("results = %q, want %q", keys, want)
	}
}

// The ranking cases R1-R7 on result values; search_db_test.go checks the
// same cases through the SQL ranking of the place queries.
func TestRankLocalResultsPlaceCases(t *testing.T) {
	km := func(k float64) *float64 { m := k * 1000; return &m }
	place := func(name, subtype string, pop int64, d *float64, id int64) Result {
		return Result{Name: name, Type: "settlement", Subtype: subtype, Similarity: 1, DistanceM: d, population: pop, osmID: id}
	}
	for _, tc := range []struct {
		name    string
		results []Result
		want    []string
	}{
		{"R1 near hamlet before far village", []Result{
			place("far village", "village", 0, km(300), 1),
			place("near hamlet", "hamlet", 0, km(10), 2),
		}, []string{"near hamlet", "far village"}},
		{"R2 far city before near hamlet", []Result{
			place("near hamlet", "hamlet", 0, km(5), 1),
			place("far city", "city", 0, km(800), 2),
		}, []string{"far city", "near hamlet"}},
		{"R2 big cities by population, then distance", []Result{
			place("near city", "city", 200000, km(10), 1),
			place("large city", "town", 900000, km(500), 2),
			place("small far city", "city", 200000, km(400), 3),
		}, []string{"large city", "near city", "small far city"}},
		{"R4 no reference point: city, village, hamlet, then osm_id", []Result{
			place("hamlet b", "hamlet", 0, nil, 4),
			place("hamlet a", "hamlet", 0, nil, 3),
			place("village", "village", 0, nil, 2),
			place("city", "city", 0, nil, 1),
		}, []string{"city", "village", "hamlet a", "hamlet b"}},
		{"R5 populous village before town", []Result{
			place("town", "town", 0, km(20), 1),
			place("village", "village", 50000, km(20), 2),
		}, []string{"village", "town"}},
	} {
		got := rankLocalResults(tc.results, 10)
		var names []string
		for _, r := range got {
			names = append(names, r.Name)
		}
		if strings.Join(names, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: %q, want %q", tc.name, names, tc.want)
		}
	}

	// R3: an exact match far away before a prefix match next door.
	exact := place("exact", "hamlet", 0, km(400), 1)
	prefix := place("prefix", "village", 0, km(1), 2)
	prefix.match = matchPrefix
	if got := rankLocalResults([]Result{prefix, exact}, 2); got[0].Name != "exact" {
		t.Errorf("R3: %q, want the exact match first", rankKeys(got))
	}

	// R6: a place before a street of the same name, even when farther; a
	// place of another name keeps its rank by score.
	street := Result{Name: "Example", Type: "street", Similarity: 1, DistanceM: km(1)}
	village := place("example", "village", 0, km(50), 2)
	other := place("Examples", "neighbourhood", 0, km(300), 3)
	other.Similarity = 0.8
	if got := rankLocalResults([]Result{other, street, village}, 3); got[0].Name != "example" || got[1].Type != "street" || got[2].Name != "Examples" {
		t.Errorf("R6: %q, want the same-named place, the street, then the other place", rankKeys(got))
	}
}

func TestProminence(t *testing.T) {
	for _, tc := range []struct {
		category, subtype string
		pop               int64
		want              float64
	}{
		{"settlement", "town", 0, 2.5},
		{"settlement", "village", 0, 1.5},
		{"settlement", "hamlet", 0, 0.8},
		{"settlement", "locality", 0, 1},
		{"summit", "peak", 0, 1},
		{"settlement", "village", 50000, 4.69897 - 1.5 + 0.000000004},
		{"settlement", "town", 100, 2.5},
	} {
		if got := prominence(tc.category, tc.subtype, tc.pop); got < tc.want-1e-6 || got > tc.want+1e-6 {
			t.Errorf("prominence(%s, %s, %d) = %v, want %v", tc.category, tc.subtype, tc.pop, got, tc.want)
		}
	}
}

func TestSimilarNameThresholdsCountCharacters(t *testing.T) {
	for query, want := range map[string]int{
		"Exa":    3,
		"Öda":    3, // characters, not bytes
		"Ödal":   4,
		"Exampl": 6,
	} {
		if got := utf8.RuneCountInString(normalizeOptions(SearchOptions{Query: query}).Query); got != want {
			t.Errorf("%q: %d characters, want %d", query, got, want)
		}
	}
	if minPlaceSimilarRunes != 4 || minStreetSimilarRunes != 6 {
		t.Fatalf("thresholds = %d/%d, want 4/6", minPlaceSimilarRunes, minStreetSimilarRunes)
	}
	// A decomposed umlaut is normalized to the precomposed form.
	if got := normalizeOptions(SearchOptions{Query: " To\u0308lz "}).Query; got != "T\u00f6lz" {
		t.Fatalf("normalized query = %q, want NFC", got)
	}
}

func TestRankLocalResultsPutsMajorPlacesBeforePrefixMatches(t *testing.T) {
	results := []Result{
		{Name: "Exampleton", Type: "settlement", Subtype: "village", Similarity: 0.7, match: matchPrefix},
		{Name: "Example Lane", Type: "street", Similarity: 0.6, match: matchPrefix},
		{Name: "Bad Example", Type: "settlement", Subtype: "town", Similarity: 0.5, match: matchMajorPlace},
		{Name: "Example", Type: "settlement", Subtype: "hamlet", Similarity: 1, match: matchExact},
	}
	got := rankLocalResults(results, 10)
	want := []string{"Example", "Bad Example", "Exampleton", "Example Lane"}
	for i, r := range got {
		if r.Name != want[i] {
			t.Fatalf("result %d = %s, want %s (all: %#v)", i, r.Name, want[i], got)
		}
	}
}

func TestCollapseStreetSegments(t *testing.T) {
	dist := func(m float64) *float64 { return &m }
	seg := func(name, highway string, id int64, length float64, d *float64, near ...int64) streetSegment {
		return streetSegment{
			result:  Result{Name: name, Type: "street", Subtype: highway, Lat: float64(id), Lng: float64(id), DistanceM: d},
			osmID:   id,
			lengthM: length,
			near:    near,
		}
	}
	got := collapseStreetSegments([]streetSegment{
		seg("Example Road", "service", 1, 50, dist(300)),
		seg("Example Road", "residential", 5, 10, dist(900)),   // another town
		seg("Example Road", "secondary", 7, 400, dist(200), 1), // next to 1
		seg("Example Road", "track", 9, 20, dist(100), 7),      // next to 7 only: same street
		seg("Example Lane", "track", 2, 30, nil),
	})
	if len(got) != 3 {
		t.Fatalf("results = %#v, want 3 streets", got)
	}
	// The street keeps the place of its first segment, takes position and
	// road type from its longest segment and the distance of its nearest.
	if r := got[0]; r.Name != "Example Road" || r.Subtype != "secondary" || r.Lat != 7 || r.Lng != 7 || *r.DistanceM != 100 {
		t.Fatalf("first street = %#v, want the merged segments 1, 7 and 9", r)
	}
	if r := got[1]; r.Name != "Example Road" || r.Subtype != "residential" || *r.DistanceM != 900 {
		t.Fatalf("second street = %#v, want the street of the other town", r)
	}
	if r := got[2]; r.Name != "Example Lane" || r.DistanceM != nil {
		t.Fatalf("third street = %#v, want Example Lane", r)
	}
	if got := collapseStreetSegments(nil); len(got) != 0 {
		t.Fatalf("empty input = %#v", got)
	}
}

// Connecting segments join and complete streets but are no result of their
// own.
func TestCollapseStreetSegmentsConnecting(t *testing.T) {
	seg := func(id int64, lng, lengthM float64, connecting bool, near ...int64) streetSegment {
		return streetSegment{
			result: Result{Name: "Example Street", Type: "street", Lng: lng}, osmID: id, lengthM: lengthM,
			box: bbox{lng, 47, lng + 0.001, 47}, near: near, connecting: connecting,
		}
	}
	got := collapseStreetSegments([]streetSegment{
		seg(1, 10.00, 100, false),
		seg(2, 10.02, 100, false),
		seg(3, 10.01, 300, true, 1, 2),
		seg(4, 10.04, 900, true),
	})
	if len(got) != 1 {
		t.Fatalf("got %d streets, want the two parts as one and no street of its own: %+v", len(got), got)
	}
	if got[0].Lng != 10.01 || got[0].osmID != 1 {
		t.Fatalf("street = %+v, want the position of its longest segment", got[0])
	}
}

func TestStreetGaps(t *testing.T) {
	seg := func(id int64, name string, lng float64) streetSegment {
		return streetSegment{result: Result{Name: name, Type: "street"}, osmID: id, box: bbox{lng, 47, lng + 0.001, 47}}
	}
	names := map[string]bool{"Example Street": true}
	if got := streetGaps([]streetSegment{
		seg(1, "Example Street", 10), seg(2, "Other Street", 10.02), seg(3, "Other Street", 10.04), seg(4, "Example Street", 10.2),
	}, names); len(got) != 0 {
		t.Fatalf("gaps = %+v, want none for distant parts and complete names", got)
	}

	got := streetGaps([]streetSegment{seg(1, "Example Street", 10), seg(2, "Example Street", 10.03), seg(3, "Example Street", 10.05)}, names)
	if len(got) != 1 {
		t.Fatalf("gaps = %+v, want one joined area", got)
	}
	if b := got[0].box; b.minLng >= 10 || b.maxLng <= 10.051 || b.minLat >= 47 || b.maxLat <= 47 {
		t.Fatalf("gap = %+v, want the parts with a margin", b)
	}

	var many []streetSegment
	for i := range 3 * maxStreetGaps {
		lng := 10 + float64(i)*0.5
		many = append(many, seg(int64(2*i), "Example Street", lng), seg(int64(2*i+1), "Example Street", lng+0.02))
	}
	if got := streetGaps(many, names); len(got) != maxStreetGaps {
		t.Fatalf("got %d gaps, want at most %d", len(got), maxStreetGaps)
	}
}
