package httputil

import (
	"os"
	"regexp"
	"testing"
	"time"
)

var proxyReadTimeout = regexp.MustCompile(`--entrypoints\.(\w+)\.transport\.respondingtimeouts\.readtimeout=(\S+)`)

// The bundled proxy must not end an upload that the API still accepts.
func TestBundledProxyWaitsForUploads(t *testing.T) {
	t.Parallel()
	compose, err := os.ReadFile("../../../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	limits := map[string]time.Duration{}
	for _, m := range proxyReadTimeout.FindAllStringSubmatch(string(compose), -1) {
		limit, err := time.ParseDuration(m[2])
		if err != nil {
			t.Fatalf("%s: %v", m[0], err)
		}
		limits[m[1]] = limit
	}
	for _, entrypoint := range []string{"web", "websecure"} {
		if limits[entrypoint] <= MaxUploadTime {
			t.Errorf("entrypoint %s ends requests after %v, want more than the %v of an upload", entrypoint, limits[entrypoint], MaxUploadTime)
		}
	}
}
