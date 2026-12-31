package enrichment

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// Callers log these errors, so they must not repeat the requested address:
// it contains coordinates of the activity.
func TestFailedRequestsDoNotNameCoordinates(t *testing.T) {
	refused := errors.New("connection refused")
	previous := http.DefaultClient.Transport
	http.DefaultClient.Transport = failingTransport{refused}
	t.Cleanup(func() { http.DefaultClient.Transport = previous })

	req := WeatherRequest{Lat: 12.3456, Lng: 65.4321, At: time.Now()}
	_, weather := fetchSingle(t.Context(), &http.Client{Transport: failingTransport{refused}}, newWeatherLookup(archiveEndpoint, "era5", req), req)
	_, elevation := fetchDEMBatch(context.Background(), []float64{12.3456}, []float64{65.4321})

	for name, err := range map[string]error{"weather": weather, "elevation": elevation} {
		if !errors.Is(err, refused) {
			t.Errorf("%s: error = %v, want the reason of the failure", name, err)
		}
		if text := err.Error(); strings.Contains(text, "12.34") || strings.Contains(text, "65.43") {
			t.Errorf("%s: error names the coordinates: %s", name, text)
		}
	}
}
