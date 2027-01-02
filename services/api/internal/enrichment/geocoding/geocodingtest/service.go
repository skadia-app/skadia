// Package geocodingtest stands in for the public place name services.
package geocodingtest

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// City is the place Service names for every position.
const City = "Outside Test Town"

// Service answers every request to the public Photon server and records the
// positions it was asked about.
type Service struct {
	next http.RoundTripper

	mu    sync.Mutex
	asked []string
}

// Use replaces the default transport for the test. Answers of Service do not
// stay in the cache of the database behind pool. Tests that use it cannot run
// in parallel.
func Use(t testing.TB, pool *pgxpool.Pool) *Service {
	t.Helper()
	forget := func() {
		if _, err := pool.Exec(context.WithoutCancel(t.Context()), `DELETE FROM reverse_geocode_cache WHERE city = $1`, City); err != nil {
			t.Errorf("clear the answers of the test service: %v", err)
		}
	}
	forget()
	s := &Service{next: http.DefaultTransport}
	http.DefaultTransport = s
	t.Cleanup(func() {
		http.DefaultTransport = s.next
		forget()
	})
	return s
}

// RoundTrip implements http.RoundTripper.
func (s *Service) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "photon.komoot.io" {
		return s.next.RoundTrip(r)
	}
	q := r.URL.Query()
	s.mu.Lock()
	s.asked = append(s.asked, q.Get("lat")+" "+q.Get("lon"))
	s.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"features":[{"properties":{"type":"city","name":"` + City +
			`","state":"Outside State","country":"Outside Country","countrycode":"xo"}}]}`)),
		Request: r,
	}, nil
}

// Asked returns the positions the service was asked about since the last call,
// as "lat lng" in the order of the requests.
func (s *Service) Asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := slices.Clone(s.asked)
	s.asked = nil
	return asked
}
