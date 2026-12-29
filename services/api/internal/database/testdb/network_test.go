package testdb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDefaultTransportStaysLocal(t *testing.T) {
	client := &http.Client{Timeout: 5 * time.Second}

	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	for _, url := range []string{server.URL, strings.Replace(server.URL, "127.0.0.1", "localhost", 1)} {
		resp, err := client.Get(url)
		if err != nil {
			t.Fatalf("local server: %v", err)
		}
		resp.Body.Close()
	}
	// Reserved for documentation (RFC 5737, RFC 2606), so nothing answers there.
	for _, url := range []string{"http://192.0.2.1/", "https://weather.example/"} {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "tests must not connect to") {
			t.Errorf("%s: err = %v, want the refusal", url, err)
		}
	}
}
