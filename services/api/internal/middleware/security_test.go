package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// appServedOverHTTPS returns a fixed answer for SecurityHeaders.
func appServedOverHTTPS(https bool) func() bool {
	return func() bool { return https }
}

func parseCSPDirectives(csp string) map[string][]string {
	out := make(map[string][]string)
	for raw := range strings.SplitSeq(csp, ";") {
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

// cspSourceListMatchesURL implements CSP3 scheme-source and strict host-source
// matching for cross-origin URLs: a scheme source like `https:` matches every
// host of that scheme, while wildcard expressions like
// `https://*.tile.openstreetmap.org` do NOT match the bare host
// `https://tile.openstreetmap.org`. Keyword sources ('self', 'none') are
// ignored; the test URLs are never same-origin.
func cspSourceListMatchesURL(sources []string, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())

	for _, expr := range sources {
		if strings.HasPrefix(expr, "'") {
			continue
		}
		if before, ok := strings.CutSuffix(expr, ":"); ok {
			if strings.EqualFold(before, scheme) {
				return true
			}
			continue
		}
		if host == "" {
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

// Without HTTPS no HSTS header may be sent; fonts and scripts are self-hosted,
// so no foreign origin may serve them.
func TestSecurityHeaders_PlainHTTPAndSelfHostedAssets(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)
	SecurityHeaders(appServedOverHTTPS(false))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS should be empty for an HTTP app, got %q", got)
	}
	directives := parseCSPDirectives(rec.Header().Get("Content-Security-Policy"))
	for _, directive := range []string{"font-src", "script-src"} {
		if cspSourceListMatchesURL(directives[directive], "https://assets.example.net/fonts/Noto/0-255.pbf") {
			t.Errorf("foreign https origin should not be allowed in %s: %v", directive, directives[directive])
		}
	}
}

func securityHeadersCSP(t *testing.T) map[string][]string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	SecurityHeaders(appServedOverHTTPS(false))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("missing Content-Security-Policy header")
	}
	return parseCSPDirectives(csp)
}

// Custom map layers (admin and per-user) may point at any https tile host;
// tiles are not proxied, so images and style/tile fetches must pass the
// policy for every https host, while plain http stays blocked.
func TestSecurityHeaders_AllowsCustomHTTPSMapLayerHosts(t *testing.T) {
	directives := securityHeadersCSP(t)
	for _, raw := range []string{
		"https://tiles.example.org/7/68/45.png",
		"https://a.maps.example.net/style.json",
		"https://example.com:8443/wmts/1/2/3.jpg",
	} {
		for _, directive := range []string{"img-src", "connect-src"} {
			if !cspSourceListMatchesURL(directives[directive], raw) {
				t.Errorf("%s blocks custom map layer URL %s: %v", directive, raw, directives[directive])
			}
		}
	}
	for _, directive := range []string{"img-src", "connect-src"} {
		if cspSourceListMatchesURL(directives[directive], "http://tiles.example.org/7/68/45.png") {
			t.Errorf("%s must not allow plain http hosts: %v", directive, directives[directive])
		}
	}
}

// Authenticated downloads reach the browser as blob: URLs: photo thumbnails
// as images and videos as media. Nothing fetches or frames blob: URLs (the
// document viewer gets the file's bytes), so connect-src and frames stay
// without blob:.
func TestSecurityHeaders_BlobURLsOnlyWhereNeeded(t *testing.T) {
	directives := securityHeadersCSP(t)
	for _, directive := range []string{"media-src", "img-src", "worker-src"} {
		if !slices.Contains(directives[directive], "blob:") {
			t.Errorf("%s must allow blob: URLs: %v", directive, directives[directive])
		}
	}
	if slices.Contains(directives["connect-src"], "blob:") {
		t.Errorf("connect-src must not allow blob: URLs: %v", directives["connect-src"])
	}
}

// Scripts only come from the own origin; no plugins; no eval of any kind.
func TestSecurityHeaders_ScriptAndObjectSourcesStayLocked(t *testing.T) {
	directives := securityHeadersCSP(t)
	if got := directives["script-src"]; !slices.Equal(got, []string{"'self'"}) {
		t.Errorf("script-src = %v, want ['self']", got)
	}
	if got := directives["object-src"]; !slices.Equal(got, []string{"'none'"}) {
		t.Errorf("object-src = %v, want ['none']", got)
	}
	if got := directives["font-src"]; !slices.Equal(got, []string{"'self'"}) {
		t.Errorf("font-src = %v, want ['self']", got)
	}
	if got := directives["frame-ancestors"]; !slices.Equal(got, []string{"'none'"}) {
		t.Errorf("frame-ancestors = %v, want ['none']", got)
	}
	for name, sources := range directives {
		for _, src := range sources {
			if strings.Contains(src, "eval") || src == "*" || src == "data:" && name != "img-src" {
				t.Errorf("%s contains forbidden source %s", name, src)
			}
		}
	}
	// Frames fall back to default-src: the own origin only.
	for _, directive := range []string{"frame-src", "child-src"} {
		if got, ok := directives[directive]; ok {
			t.Errorf("%s = %v, want no directive (default-src applies)", directive, got)
		}
	}
	if got := directives["default-src"]; !slices.Equal(got, []string{"'self'"}) {
		t.Errorf("default-src = %v, want ['self']", got)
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
	if !cspSourceListMatchesURL([]string{"https:"}, "https://tiles.example.org/0/0/0.png") {
		t.Fatal("CSP3 matcher should allow any https host for the https: scheme source")
	}
	if cspSourceListMatchesURL([]string{"https:"}, "http://tiles.example.org/0/0/0.png") {
		t.Fatal("CSP3 matcher must not allow http hosts for the https: scheme source")
	}
}

func TestSecurityHeaders_HSTSEnabledOnHTTPS(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)

	SecurityHeaders(appServedOverHTTPS(true))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if got := rec.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=") {
		t.Errorf("expected HSTS header for an HTTPS app, got %q", got)
	}
}

// Raster tile servers block browser tile requests without a Referer header.
// The document policy must therefore send at least the origin cross-origin,
// while never exposing paths or query strings to third parties.
func TestSecurityHeaders_ReferrerPolicySendsOriginOnlyCrossOrigin(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/map", nil)

	SecurityHeaders(appServedOverHTTPS(false))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if got := rec.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Errorf("Referrer-Policy = %q, want %q", got, "strict-origin-when-cross-origin")
	}
}
