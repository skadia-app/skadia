package geocoding

import (
	"net/http/httptest"
	"testing"
)

// publicEndpoint returns a base URL that leads to srv through
// endpointTransport, with a public address: the address check would reject
// that of srv, 127.0.0.1.
func publicEndpoint(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	useEndpointLookup(t, srv, func(string) []string { return []string{"45.33.0.10"} })
	return "http://geo.example"
}
