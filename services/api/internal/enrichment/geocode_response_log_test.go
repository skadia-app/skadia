package enrichment

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
)

// geocodeResponseTransport delivers parsed HTTP responses without a network
// connection, keeping body framing and trailer errors in the provider path.
type geocodeResponseTransport func(*http.Request) (*http.Response, error)

func (f geocodeResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func captureGeocodeResponseLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return &logs
}

func TestReverseThroughCache_MalformedTrailerDoesNotLogRequest(t *testing.T) {
	const endpoint = "https://account:credential-marker@geo.example/reverse?key=query-marker"
	for _, name := range []string{"nominatim", "photon"} {
		t.Run(name, func(t *testing.T) {
			logs := captureGeocodeResponseLogs(t)
			calls := 0
			client := &http.Client{Transport: geocodeResponseTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Query().Get("key") != "query-marker" {
					t.Fatal("provider request lost the configured query parameter")
				}
				// The JSON is valid; the error occurs only while reading the
				// trailer. Its invalid header line echoes request parameters.
				wire := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n" +
					"2\r\n{}\r\n0\r\n" + req.URL.RawQuery + "\r\n\r\n"
				return http.ReadResponse(bufio.NewReader(strings.NewReader(wire)), req)
			})}
			var provider geocoding.Provider = &geocoding.Nominatim{BaseURL: endpoint, Client: client}
			if name == "photon" {
				provider = &geocoding.Photon{BaseURL: endpoint, Client: client}
			}

			if got := reverseThroughCache(t.Context(), nil, provider, 1, 2); got != nil {
				t.Fatalf("result = %+v, want no result for an unreadable response", got)
			}
			if calls != 1 {
				t.Fatalf("transport calls = %d, want 1", calls)
			}
			output := logs.String()
			if !strings.Contains(output, "reverse geocode fallback request failed") ||
				!strings.Contains(output, name+" read: not a valid HTTP response") {
				t.Fatalf("missing sanitized provider diagnostic: %s", output)
			}
			for _, secret := range []string{"query-marker", "credential-marker", "geo.example", "key="} {
				if strings.Contains(output, secret) {
					t.Errorf("log contains request data %q: %s", secret, output)
				}
			}
		})
	}
}

func TestNominatim_ErrorBodyKeepsSoftMissWithoutLoggingDetails(t *testing.T) {
	const endpoint = "https://account:credential-marker@geo.example/reverse?key=query-marker"
	logs := captureGeocodeResponseLogs(t)
	calls := 0
	client := &http.Client{Transport: geocodeResponseTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		body, err := json.Marshal(map[string]string{
			"error": "upstream-diagnostic-marker " + req.URL.String(),
		})
		if err != nil {
			t.Fatal(err)
		}
		wire := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		return http.ReadResponse(bufio.NewReader(strings.NewReader(wire)), req)
	})}
	provider := &geocoding.Nominatim{BaseURL: endpoint, Client: client}

	result, err := provider.Reverse(t.Context(), 1, 2, "en")
	if result != nil || err != nil {
		t.Fatalf("result = %+v, error = %v, want the existing soft miss", result, err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1", calls)
	}
	output := logs.String()
	if !strings.Contains(output, "geocoding: nominatim returned error body") ||
		!strings.Contains(output, `"status":200`) {
		t.Fatalf("missing safe provider status diagnostic: %s", output)
	}
	for _, secret := range []string{"upstream-diagnostic-marker", "query-marker", "credential-marker", "geo.example", "key="} {
		if strings.Contains(output, secret) {
			t.Errorf("log contains upstream response data %q: %s", secret, output)
		}
	}
}
