package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func parseCSPDirectives(csp string) map[string][]string {
	out := make(map[string][]string)
	for _, raw := range strings.Split(csp, ";") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			continue
		}
		out[fields[0]] = fields[1:]
	}
	return out
}

// cspSourceListMatchesURL implements strict CSP3 host-source matching for https
// origins so that wildcard expressions like `https://*.tile.openstreetmap.org`
// do NOT match the bare host `https://tile.openstreetmap.org`.
func cspSourceListMatchesURL(sources []string, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())

	for _, expr := range sources {
		if strings.HasPrefix(expr, "'") || strings.HasSuffix(expr, ":") {
			continue
		}
		parts := strings.SplitN(expr, "://", 2)
		if len(parts) != 2 {
			continue
		}
		exprScheme := strings.ToLower(parts[0])
		exprHost := strings.ToLower(strings.SplitN(parts[1], "/", 2)[0])
		if exprScheme != scheme {
			continue
		}
		if strings.HasPrefix(exprHost, "*.") {
			suffix := exprHost[1:] // ".example.com" — requires at least one subdomain label
			if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
				return true
			}
			continue
		}
		if host == exprHost {
			return true
		}
	}
	return false
}

func TestSecurityHeaders_AllowsAllSeededSystemMapLayerOrigins(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)

	SecurityHeaders(false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("missing Content-Security-Policy header")
	}
	directives := parseCSPDirectives(csp)

	// Every external system base-map URL seeded by migrations (000333 + dark
	// vector migration) as well as style sub-resources (sprites, raster tiles,
	// vector tiles, glyphs) must pass both img-src and connect-src.
	requiredURLs := []struct {
		name       string
		url        string
		imgSrc     bool
		connectSrc bool
	}{
		{name: "osm bare host", url: "https://tile.openstreetmap.org/10/544/357.png", imgSrc: true, connectSrc: true},
		{name: "osm subdomain", url: "https://a.tile.openstreetmap.org/10/544/357.png", imgSrc: true, connectSrc: true},
		{name: "opentopomap", url: "https://tile.opentopomap.org/10/544/357.png", imgSrc: true, connectSrc: true},
		{name: "cyclosm switch a", url: "https://a.tile-cyclosm.openstreetmap.fr/cyclosm/10/544/357.png", imgSrc: true, connectSrc: true},
		{name: "cyclosm switch c", url: "https://c.tile-cyclosm.openstreetmap.fr/cyclosm/10/544/357.png", imgSrc: true, connectSrc: true},
		{name: "esri satellite", url: "https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/10/357/544", imgSrc: true, connectSrc: true},
		{name: "openfreemap dark style", url: "https://tiles.openfreemap.org/styles/dark", imgSrc: true, connectSrc: true},
		{name: "openfreemap natural earth raster", url: "https://tiles.openfreemap.org/natural_earth/ne2sr/0/0/0.png", imgSrc: true, connectSrc: true},
		{name: "openfreemap sprite sheet", url: "https://tiles.openfreemap.org/sprites/ofm_f384/ofm.png", imgSrc: true, connectSrc: true},
		{name: "legacy carto dark compat", url: "https://a.basemaps.cartocdn.com/dark_all/10/544/357.png", imgSrc: true, connectSrc: true},
		{name: "nominatim geocoder", url: "https://nominatim.openstreetmap.org/search?q=test", imgSrc: false, connectSrc: true},
	}

	for _, tc := range requiredURLs {
		if tc.imgSrc && !cspSourceListMatchesURL(directives["img-src"], tc.url) {
			t.Errorf("%s (%s) is blocked by img-src: %v", tc.name, tc.url, directives["img-src"])
		}
		if tc.connectSrc && !cspSourceListMatchesURL(directives["connect-src"], tc.url) {
			t.Errorf("%s (%s) is blocked by connect-src: %v", tc.name, tc.url, directives["connect-src"])
		}
	}

	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS should be empty when isHTTPS=false, got %q", got)
	}

	// Self-hosted basemap glyphs and sprites replace protomaps.github.io;
	// keep external CDN origins out of the CSP.
	for _, directive := range []string{"img-src", "connect-src", "font-src"} {
		if cspSourceListMatchesURL(directives[directive], "https://protomaps.github.io/basemaps-assets/fonts/Noto/0-255.pbf") {
			t.Errorf("https://protomaps.github.io should not be allowed in %s: %v", directive, directives[directive])
		}
	}
}

func TestSecurityHeaders_WildcardDoesNotMatchBareHostInMatcher(t *testing.T) {
	// Sanity-check our CSP3 matcher so a regression to wildcard-only fails.
	if cspSourceListMatchesURL([]string{"https://*.tile.openstreetmap.org"}, "https://tile.openstreetmap.org/0/0/0.png") {
		t.Fatal("CSP3 matcher must not allow wildcard *.tile.openstreetmap.org to match bare tile.openstreetmap.org")
	}
	if !cspSourceListMatchesURL([]string{"https://tile.openstreetmap.org"}, "https://tile.openstreetmap.org/0/0/0.png") {
		t.Fatal("CSP3 matcher should allow exact host https://tile.openstreetmap.org")
	}
}

func TestSecurityHeaders_HSTSEnabledOnHTTPS(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)

	SecurityHeaders(true)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if got := rec.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=") {
		t.Errorf("expected HSTS header when isHTTPS=true, got %q", got)
	}
}

// Raster tile servers block browser tile requests without a Referer header.
// The document policy must therefore send at least the origin cross-origin,
// while never exposing paths or query strings to third parties.
func TestSecurityHeaders_ReferrerPolicySendsOriginOnlyCrossOrigin(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)

	SecurityHeaders(false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if got := rec.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Errorf("Referrer-Policy = %q, want %q", got, "strict-origin-when-cross-origin")
	}
}
