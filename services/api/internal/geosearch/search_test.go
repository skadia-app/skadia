package geosearch

import (
	"context"
	"errors"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSearchServiceBuildsLocalQueriesWithProximity(t *testing.T) {
	opts := SearchOptions{
		Query: "Example",
		Type:  "all",
		Limit: 7,
		Near:  &Point{Lat: 1.2, Lng: 3.4},
	}

	streetSQL, streetArgs := buildStreetSearchQuery(opts)
	if len(streetArgs) != 5 {
		t.Fatalf("street args len = %d, want 5", len(streetArgs))
	}
	if streetArgs[0] != "Example" || streetArgs[1] != 3.4 || streetArgs[2] != 1.2 || streetArgs[3] != 7 || streetArgs[4] != streetSegmentsPerName(7) {
		t.Fatalf("street args = %#v", streetArgs)
	}
	if !containsAll(streetSQL, []string{
		"FROM osm_ways",
		"WHERE name % $1",
		"LIMIT $4",
		"ST_Distance(w.geom::geography, ST_Point($2,$3)::geography) AS dist_m",
		"ORDER BY geom <-> ST_SetSRID(ST_MakePoint($2,$3), 4326), osm_id",
		"LIMIT $5",
	}) {
		t.Fatalf("street SQL missing expected proximity clauses:\n%s", streetSQL)
	}

	placeSQL, placeArgs := buildPlaceSearchQuery(opts)
	if len(placeArgs) != 2 || placeArgs[0] != "Example" || placeArgs[1] != 7 {
		t.Fatalf("place args = %#v", placeArgs)
	}
	if !containsAll(placeSQL, []string{
		"FROM osm_pois",
		"category IN ('settlement', 'summit', 'pass')",
		"similarity(name, $1) DESC",
	}) {
		t.Fatalf("place SQL missing expected clauses:\n%s", placeSQL)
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

func (emptyLocalSearcher) SearchLocal(context.Context, SearchOptions) ([]Result, error) {
	return []Result{}, nil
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

func TestRankLocalResultsMergesStreetsAndPlacesBySimilarity(t *testing.T) {
	near := func(m float64) *float64 { return &m }
	results := []Result{
		{Name: "Example Lane", Type: "street", Similarity: 0.6},
		{Name: "Upper Example Road", Type: "street", Similarity: 0.5, DistanceM: near(200)},
		{Name: "Example Road", Type: "street", Similarity: 0.5, DistanceM: near(100)},
		{Name: "Example", Type: "street", Similarity: 1},
		{Name: "Exampleton", Type: "settlement", Similarity: 0.7},
		{Name: "Example", Type: "settlement", Similarity: 1},
		{Name: "Example Peak", Type: "summit", Similarity: 0.5},
	}

	got := rankLocalResults(results, 5)

	want := []string{
		"Example/settlement", // exact place beats exact street on a tie
		"Example/street",
		"Exampleton/settlement",
		"Example Lane/street",
		"Example Peak/summit", // place before streets on a tie
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d: %#v", len(got), len(want), got)
	}
	for i, r := range got {
		if key := r.Name + "/" + r.Type; key != want[i] {
			t.Fatalf("result %d = %s, want %s (all: %#v)", i, key, want[i], got)
		}
	}

	// Streets with the same similarity keep the nearer one first.
	tied := rankLocalResults([]Result{
		{Name: "Far", Type: "street", Similarity: 0.5, DistanceM: near(900)},
		{Name: "Near", Type: "street", Similarity: 0.5, DistanceM: near(10)},
	}, 5)
	if tied[0].Name != "Near" {
		t.Fatalf("tie order = %#v, want nearer street first", tied)
	}

	// With a reference point similarity still ranks first: a near street with
	// lower similarity follows a place with higher similarity.
	withNear := rankLocalResults([]Result{
		{Name: "Near Street", Type: "street", Similarity: 0.45, DistanceM: near(5)},
		{Name: "Far Place", Type: "settlement", Similarity: 0.5},
	}, 5)
	if withNear[0].Name != "Far Place" {
		t.Fatalf("near order = %#v, want higher similarity first", withNear)
	}

	if got := rankLocalResults(nil, 5); len(got) != 0 {
		t.Fatalf("empty input = %#v, want empty", got)
	}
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
		"Example/settlement", // exact: places before streets
		"Example/street",
		"Example Lane/street", // prefix: higher similarity first
		"Examplebrook/settlement",
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d: %#v", len(got), len(want), got)
	}
	for i, r := range got {
		if key := r.Name + "/" + r.Type; key != want[i] {
			t.Fatalf("result %d = %s, want %s (all: %#v)", i, key, want[i], got)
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
