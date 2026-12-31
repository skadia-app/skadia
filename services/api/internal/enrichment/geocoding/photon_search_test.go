package geocoding

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

// withRelaxedSearchLimiter widens the search limiter for a test and restores
// the production default (2/s, burst 2).
func withRelaxedSearchLimiter(t *testing.T) {
	t.Helper()
	photonSearchLimiter.SetLimit(rate.Inf)
	t.Cleanup(func() {
		photonSearchLimiter.SetLimit(rate.Limit(2))
		photonSearchLimiter.SetBurst(2)
	})
}

const photonSearchSample = `{"type":"FeatureCollection","features":[
 {"geometry":{"type":"Point","coordinates":[11.5,48.1]},"properties":{"type":"house","street":"Example Street","housenumber":"4","postcode":"12345","city":"Exampletown","district":"Old Town","county":"Example County","state":"Example State","country":"Exampleland","countrycode":"xl","osm_key":"place","osm_value":"house"}},
 {"geometry":{"type":"Point","coordinates":[11.6,48.2]},"properties":{"type":"house","name":"Example Museum","street":"Museum Road","housenumber":"1","locality":"Riverside","district":"Old Town","city":"Exampletown","countrycode":"xl","osm_key":"tourism","osm_value":"museum"}},
 {"geometry":{"type":"Point","coordinates":[11.7,48.3]},"properties":{"type":"street","name":"Example Street","city":"Othertown","countrycode":"xl","osm_key":"highway","osm_value":"residential"}},
 {"geometry":{"type":"Point","coordinates":[11.8,48.4]},"properties":{"type":"city","name":"Exampletown","state":"Example State","countrycode":"xl","osm_key":"place","osm_value":"town"}},
 {"geometry":{"type":"Point","coordinates":[]},"properties":{"type":"city","name":"No Geometry"}}
]}`

func TestPhotonSearchMapsFeatures(t *testing.T) {
	withRelaxedSearchLimiter(t)
	var got url.Values
	var header string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, header = r.URL.Query(), r.Header.Get("Accept-Language")
		_, _ = w.Write([]byte(photonSearchSample))
	}))
	defer srv.Close()

	results, err := (&PhotonSearch{BaseURL: srv.URL + "/api"}).ForwardSearch(context.Background(), geosearch.SearchOptions{
		Query: "Example Street 4", Limit: 5, Near: &geosearch.Point{Lat: 12.3456, Lng: 45.6789}, Lang: "de",
	})
	if err != nil {
		t.Fatal(err)
	}
	// O3: the point rounded to one decimal, the language passed on.
	if got.Get("q") != "Example Street 4" || got.Get("lat") != "12.3" || got.Get("lon") != "45.7" || header != "de,en" || got.Get("limit") != "5" {
		t.Fatalf("query = %v, Accept-Language %q", got, header)
	}
	if len(results) != 4 {
		t.Fatalf("results = %+v, want 4", results)
	}
	// O2: an address is named as street and number, with its area.
	addr := results[0]
	if addr.Type != "address" || addr.Name != "Example Street 4" || addr.Lat != 48.1 || addr.Lng != 11.5 || addr.Source != geosearch.SourceExternal {
		t.Fatalf("address = %+v", addr)
	}
	want := geosearch.Area{Locality: "Old Town", Municipality: "Exampletown", District: "Example County", State: "Example State",
		Country: "Exampleland", CountryCode: "XL", Postcode: "12345"}
	if *addr.Area != want {
		t.Fatalf("address area = %+v, want %+v", *addr.Area, want)
	}
	// A named building keeps its name and carries its street address;
	// locality comes before district.
	museum := results[1]
	if museum.Type != "address" || museum.Name != "Example Museum" || museum.Area.Street != "Museum Road" ||
		museum.Area.Housenumber != "1" || museum.Area.Locality != "Riverside" {
		t.Fatalf("museum = %+v area %+v", museum, *museum.Area)
	}
	if r := results[2]; r.Type != "street" || r.Name != "Example Street" || r.Area.Municipality != "Othertown" {
		t.Fatalf("street = %+v", r)
	}
	if r := results[3]; r.Type != "place" || r.Subtype != "town" || r.Name != "Exampletown" {
		t.Fatalf("place = %+v", r)
	}
}

func TestPhotonSearchAsksForTheInterfaceLanguage(t *testing.T) {
	withRelaxedSearchLimiter(t)
	var got url.Values
	var header string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, header = r.URL.Query(), r.Header.Get("Accept-Language")
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	for lang, want := range map[string]string{"de": "de,en", "en": "en", "fr": "fr,en", "it": "it,en", "es": "es,en", "": ""} {
		if _, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(context.Background(), geosearch.SearchOptions{Query: "x", Lang: lang}); err != nil {
			t.Fatal(err)
		}
		if header != want || got.Has("lang") || got.Has("lat") {
			t.Errorf("lang %q: header %q and query %v, want header %q, no lang and no point", lang, header, got, want)
		}
	}
}

// The operator may give only the server; a path that is there stays.
func TestPhotonSearchAddsTheSearchPathToABareAddress(t *testing.T) {
	withRelaxedSearchLimiter(t)
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	for entered, want := range map[string]string{"": "/api", "/": "/api", "/api": "/api", "/photon": "/photon", "/search": "/search"} {
		if _, err := (&PhotonSearch{BaseURL: srv.URL + entered}).ForwardSearch(context.Background(), geosearch.SearchOptions{Query: "x"}); err != nil {
			t.Fatal(err)
		}
		if path != want {
			t.Errorf("entered %q: path %q, want %q", entered, path, want)
		}
	}
}

// A caller may ask for more results than the search takes.
func TestPhotonSearchCapsTheLimit(t *testing.T) {
	withRelaxedSearchLimiter(t)
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	for limit, want := range map[int]string{0: "5", 1: "1", 20: "20", 21: "20", 100: "20"} {
		if _, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(context.Background(), geosearch.SearchOptions{Query: "x", Limit: limit}); err != nil {
			t.Fatal(err)
		}
		if got.Get("limit") != want {
			t.Errorf("limit %d: sent %q, want %q", limit, got.Get("limit"), want)
		}
	}
}

// O5: errors, slow and oversized responses fail the search, so the service
// reports the online search as unreachable.
func TestPhotonSearchFailures(t *testing.T) {
	withRelaxedSearchLimiter(t)
	for name, handler := range map[string]http.HandlerFunc{
		"status": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"oversized": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"features":[` + strings.Repeat(" ", maxResponseBody) + `]}`))
		},
		"invalid": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{`)) },
	} {
		srv := httptest.NewServer(handler)
		if _, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(context.Background(), geosearch.SearchOptions{Query: "x"}); err == nil {
			t.Errorf("%s: no error", name)
		}
		srv.Close()
	}

	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(ctx, geosearch.SearchOptions{Query: "x"}); err == nil {
		t.Error("timeout: no error")
	}
}

// O6: the search has its own limiter; an exhausted reverse geocoding bucket
// does not delay it.
func TestPhotonSearchLimiterIsSeparate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	// Drain the reverse geocoding bucket for about a second.
	now := time.Now()
	first, second := photonLimiter.ReserveN(now, 5), photonLimiter.ReserveN(now, 5)
	t.Cleanup(func() {
		second.Cancel()
		first.Cancel()
	})
	if !second.OK() || second.DelayFrom(now) < 900*time.Millisecond {
		t.Fatalf("reverse geocoding bucket not drained: delay %v", second.DelayFrom(now))
	}
	start := time.Now()
	if _, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(context.Background(), geosearch.SearchOptions{Query: "x"}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("search waited %v behind reverse geocoding", d)
	}
}

func TestPhotonSearchRejectsInvalidBaseURL(t *testing.T) {
	if _, err := (&PhotonSearch{BaseURL: "ftp://search.example.org/api"}).ForwardSearch(context.Background(), geosearch.SearchOptions{Query: "x"}); err == nil {
		t.Fatal("ftp base URL accepted")
	}
}

// Errors are logged, and the address contains the searched text.
func TestPhotonSearch_ErrorsDoNotRepeatTheAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer srv.Close()
	_, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(t.Context(), geosearch.SearchOptions{Query: "secret", Limit: 1})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v", err)
	}
}

func TestPhotonSearchKeepsPlaceGeometry(t *testing.T) {
	withRelaxedSearchLimiter(t)
	tests := []struct {
		featureType string
		osmType     string
		housenumber string
		want        string
	}{
		{"country", "R", "", geosearch.GeometryPolygon},
		{"state", "R", "", geosearch.GeometryPolygon},
		{"county", "R", "", geosearch.GeometryPolygon},
		{"city", "N", "", geosearch.GeometryPolygon},
		{"district", "R", "", geosearch.GeometryPolygon},
		{"locality", "N", "", geosearch.GeometryPolygon},
		{"street", "W", "", geosearch.GeometryLine},
		{"house", "W", "4", geosearch.GeometryPoint},
		{"house", "N", "", geosearch.GeometryPoint},
		{"house", "W", "", ""},
		{"", "N", "", ""},
		{"other", "N", "", geosearch.GeometryPoint},
		{"other", "W", "", ""},
		{"other", "", "", ""},
	}
	features := make([]any, len(tests))
	for i, tt := range tests {
		features[i] = map[string]any{
			"geometry":   map[string]any{"type": "Point", "coordinates": []float64{11, 48}},
			"properties": map[string]any{"name": "Synthetic Place", "type": tt.featureType, "osm_type": tt.osmType, "housenumber": tt.housenumber},
		}
	}
	body, err := json.Marshal(map[string]any{"features": features})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	results, err := (&PhotonSearch{BaseURL: srv.URL}).ForwardSearch(t.Context(), geosearch.SearchOptions{Query: "Synthetic Place", Limit: len(tests)})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(tests) {
		t.Fatalf("got %d results, want %d", len(results), len(tests))
	}
	for i, tt := range tests {
		if got := results[i].Object.Geometry; got != tt.want {
			t.Errorf("type %q, OSM type %q, house number %q: geometry = %q, want %q", tt.featureType, tt.osmType, tt.housenumber, got, tt.want)
		}
	}
}
