package config

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
)

func TestGeosearchOnlineURL(t *testing.T) {
	for raw, want := range map[string]string{
		"":                               geocoding.DefaultPhotonSearchURL,
		"  ":                             geocoding.DefaultPhotonSearchURL,
		"off":                            "",
		"OFF":                            "",
		"https://search.example.org/api": "https://search.example.org/api",
		"http://127.0.0.1:2322/api":      "http://127.0.0.1:2322/api",
		"http://photon.local/api":        "http://photon.local/api",
		"https:///api":                   "",
		"ftp://search.example.org/api":   "",
	} {
		if got := geosearchOnlineURL(raw); got != want {
			t.Errorf("geosearchOnlineURL(%q) = %q, want %q", raw, got, want)
		}
	}
}
