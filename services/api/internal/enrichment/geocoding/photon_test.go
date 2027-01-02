package geocoding

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

func TestPhotonReverse_FirstFeature(t *testing.T) {
	body := `{
		"features":[
			{"properties":{"city":"Salzburg","state":"Salzburg","country":"Austria","countrycode":"at"}},
			{"properties":{"city":"Should-Be-Ignored"}}
		]
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); !strings.Contains(got, "Skadia") {
			t.Errorf("missing Skadia User-Agent, got %q", got)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	p := &Photon{BaseURL: publicEndpoint(t, srv), Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	got, err := p.Reverse(context.Background(), OutsidePosition{47.8, 13.04, true}, "de")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil {
		t.Fatal("result is nil")
	}
	if got.City != "Salzburg" {
		t.Errorf("city = %q, want Salzburg", got.City)
	}
	if got.CountryCode != "AT" {
		t.Errorf("country_code = %q, want AT", got.CountryCode)
	}
}

// Photon often omits city for rural points; county must take over.
func TestPhotonReverse_CityFallsBackToCounty(t *testing.T) {
	body := `{"features":[{"properties":{"county":"Zillertal","country":"Austria","countrycode":"at"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	p := &Photon{BaseURL: publicEndpoint(t, srv), Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	got, err := p.Reverse(context.Background(), OutsidePosition{47.2, 11.9, true}, "de")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || got.City != "Zillertal" {
		t.Fatalf("city fallback failed, got %+v", got)
	}
}

// TestPhotonReverse_RejectsPrivateBaseURL is the integration-level SSRF guard
// for Photon (finding #10).
func TestPhotonReverse_RejectsPrivateBaseURL(t *testing.T) {
	p := &Photon{BaseURL: "http://169.254.169.254/latest/meta-data/", Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	_, err := p.Reverse(context.Background(), OutsidePosition{1, 1, true}, "de")
	if err == nil {
		t.Fatal("expected SSRF-rejection error for AWS metadata URL, got nil")
	}
	// Rejected before the rate limiter, not only on connecting.
	if !errors.Is(err, ErrInvalidBaseURL) || !strings.HasPrefix(err.Error(), "photon base url: ") {
		t.Errorf("err = %v, want the base URL rejected", err)
	}
}

func TestPhotonReverse_NoFeatures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()

	p := &Photon{BaseURL: publicEndpoint(t, srv), Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	got, err := p.Reverse(context.Background(), OutsidePosition{0, 0, true}, "de")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil result for empty features, got %+v", got)
	}
}

// TestPhotonReverse_RateLimiterWaits verifies finding #16: Photon outbound
// calls are gated through photonLimiter. We install a deliberately tight
// bucket (1 req/s, burst=1), fire two requests back-to-back, and assert
// the second call blocks on the limiter for a measurable delay. This is a
// behavioural test — it confirms the wire-up, not the absolute timing
// (slack bounds chosen to stay CI-safe).
func TestPhotonReverse_RateLimiterWaits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"features":[{"properties":{"city":"X","countrycode":"at"}}]}`))
	}))
	defer srv.Close()

	// Swap in a strict 1 req/s bucket for the duration of this test and
	// restore the production defaults on cleanup.
	origLimit := photonLimiter.Limit()
	origBurst := photonLimiter.Burst()
	photonLimiter.SetLimit(rate.Limit(1))
	photonLimiter.SetBurst(1)
	t.Cleanup(func() {
		photonLimiter.SetLimit(origLimit)
		photonLimiter.SetBurst(origBurst)
	})

	p := &Photon{BaseURL: publicEndpoint(t, srv), Timeout: 2 * time.Second}

	// Drain the bucket: first call consumes the sole token.
	if _, err := p.Reverse(context.Background(), OutsidePosition{1, 1, true}, "de"); err != nil {
		t.Fatalf("first call failed: %v", err)
	}

	// Second call must wait ~1s for the next token. Measure the wait.
	start := time.Now()
	if _, err := p.Reverse(context.Background(), OutsidePosition{1, 1, true}, "de"); err != nil {
		t.Fatalf("second call failed: %v", err)
	}
	waited := time.Since(start)
	// Lower bound: comfortably under 1s would mean the limiter was bypassed.
	// Upper bound: pick a generous ceiling to keep the test non-flaky on
	// slow CI runners. The point is to prove wait > ~half a second.
	if waited < 400*time.Millisecond {
		t.Errorf("second Reverse returned after %v, expected ~1s wait through photonLimiter", waited)
	}
	if waited > 5*time.Second {
		t.Errorf("second Reverse took %v, far longer than the 1s bucket wait", waited)
	}
}

// TestPhotonReverse_BaseURLWithFragment verifies finding #9 for Photon too:
// a fragment on the base URL must not swallow the outbound query string.
func TestPhotonReverse_BaseURLWithFragment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// If the fragment had swallowed the query, r.URL.Query() would be empty.
		if r.URL.Query().Get("lat") == "" {
			t.Errorf("server received no lat param — fragment likely swallowed query: %q", r.URL.RawQuery)
		}
		if r.URL.Query().Get("radius") != "1" {
			t.Errorf("radius param = %q, want 1", r.URL.Query().Get("radius"))
		}
		_, _ = w.Write([]byte(`{"features":[{"properties":{"city":"X","countrycode":"at"}}]}`))
	}))
	defer srv.Close()

	p := &Photon{BaseURL: publicEndpoint(t, srv) + "/reverse#frag", Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	got, err := p.Reverse(context.Background(), OutsidePosition{47.2, 11.4, true}, "de")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || got.City != "X" {
		t.Fatalf("result = %+v, want City=X", got)
	}
}

// The lang parameter takes a single language the server has imported and
// rejects the request otherwise, so the list goes into the header.
func TestPhotonReverse_AsksForLanguagesInTheHeader(t *testing.T) {
	var query url.Values
	var header string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, header = r.URL.Query(), r.Header.Get("Accept-Language")
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	p := &Photon{BaseURL: publicEndpoint(t, srv) + "/reverse", Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	for lang, want := range map[string]string{"de,en": "de,en", "": "de,en", "it,en": "it,en"} {
		if _, err := p.Reverse(context.Background(), OutsidePosition{47.2, 11.4, true}, lang); err != nil {
			t.Fatalf("lang %q: %v", lang, err)
		}
		if header != want || query.Has("lang") {
			t.Errorf("lang %q: header %q and query %v, want header %q and no lang", lang, header, query, want)
		}
	}
}

// Photon answers reverse lookups under /reverse only. An address entered
// without it gets it added, one that has it stays as entered.
func TestPhotonReverse_AddsReversePath(t *testing.T) {
	var path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key = r.URL.Path, r.URL.Query().Get("key")
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	base := publicEndpoint(t, srv)
	withRelaxedLimiters(t)
	for _, tt := range []struct{ entered, path, key string }{
		{"", "/reverse", ""},
		{"/", "/reverse", ""},
		{"/reverse", "/reverse", ""},
		{"/reverse/", "/reverse/", ""},
		{"/photon", "/photon/reverse", ""},
		{"/photon/", "/photon/reverse", ""},
		{"/photon/reverse", "/photon/reverse", ""},
		// The search address of the same server.
		{"/api", "/reverse", ""},
		{"/photon/api/", "/photon/reverse", ""},
		{"/api/reverse", "/api/reverse", ""},
		{"?key=abc", "/reverse", "abc"},
		{"/reverse?key=abc", "/reverse", "abc"},
	} {
		p := &Photon{BaseURL: base + tt.entered, Timeout: 2 * time.Second}
		if _, err := p.Reverse(context.Background(), OutsidePosition{47.2, 11.4, true}, "de"); err != nil {
			t.Fatalf("entered %q: %v", tt.entered, err)
		}
		if path != tt.path || key != tt.key {
			t.Errorf("entered %q: path %q key %q, want %q %q", tt.entered, path, key, tt.path, tt.key)
		}
		// The cache tells services apart by the address as entered.
		if p.Endpoint() != base+tt.entered {
			t.Errorf("entered %q: endpoint %q changed", tt.entered, p.Endpoint())
		}
	}
}

// A town as the hit itself carries its name in name, not in city. The name of
// any other hit is not a place name.
func TestPhotonReverse_TakesTheNameOfATownHit(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	p := &Photon{BaseURL: publicEndpoint(t, srv), Timeout: 2 * time.Second}
	withRelaxedLimiters(t)
	for properties, want := range map[string]string{
		`"type":"city","name":"Exampletown","county":"Example County"`:                        "Exampletown",
		`"type":"house","name":"Example Shop","county":"Example County"`:                      "Example County",
		`"type":"house","name":"Example Shop","city":"Exampletown","county":"Example County"`: "Exampletown",
	} {
		body = `{"features":[{"properties":{` + properties + `}}]}`
		got, err := p.Reverse(context.Background(), OutsidePosition{47.2, 11.4, true}, "de")
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || got.City != want {
			t.Errorf("%s: result = %+v, want city %q", properties, got, want)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The public server allows one request a second, for lookups and search
// together; other servers keep their own limits. No request leaves the test.
func TestPublicPhotonIsAskedOnceASecond(t *testing.T) {
	withRelaxedLimiters(t)
	withRelaxedSearchLimiter(t)
	before := photonPublicLimiter
	photonPublicLimiter = rate.NewLimiter(before.Limit(), before.Burst())
	t.Cleanup(func() { photonPublicLimiter = before })
	client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"features":[]}`))}, nil
	})}
	// Too short to wait for the next token.
	search := func(base string) error {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		_, err := (&PhotonSearch{BaseURL: base, Client: client}).ForwardSearch(ctx, geosearch.SearchOptions{Query: "x"})
		return err
	}

	if _, err := (&Photon{Client: client}).Reverse(t.Context(), OutsidePosition{47.2, 11.4, true}, "de"); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"", "https://Photon.Komoot.IO./api"} {
		if err := search(base); err == nil {
			t.Errorf("search at %q did not wait behind the lookup", base)
		}
	}
	for range 3 {
		if err := search("https://photon.example.org/api"); err != nil {
			t.Errorf("own server: %v", err)
		}
	}
}
