package handler

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestSanitizeTileProxyScheme(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", "https"},
		{"https", "https"},
		{"HTTP", "http"},
		{"http, https", "http"},
		{"javascript", "https"},
		{"http\"><script>", "https"},
	}
	for _, tt := range tests {
		if got := sanitizeTileProxyScheme(tt.in); got != tt.want {
			t.Errorf("sanitizeTileProxyScheme(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSanitizeTileProxyHost(t *testing.T) {
	valid := []string{
		"maps.example.test",
		"maps.example.test:8443",
		"127.0.0.1:8080",
		"[::1]:8080",
		"maps.example.test, proxy.internal",
	}
	for _, in := range valid {
		if got, ok := sanitizeTileProxyHost(in); !ok || got == "" {
			t.Errorf("sanitizeTileProxyHost(%q) = (%q, %v), want ok", in, got, ok)
		}
	}

	invalid := []string{
		"",
		`evil.example"><script>alert(1)</script>`,
		`evil.example/path`,
		`user@example.invalid`,
		`evil.example?x=1`,
		`evil.example#frag`,
		"evil.example\r\nX-Injected: 1",
		"evil.example \"quoted\"",
	}
	for _, in := range invalid {
		if got, ok := sanitizeTileProxyHost(in); ok {
			t.Errorf("sanitizeTileProxyHost(%q) = (%q, true), want rejected", in, got)
		}
	}
}

func TestRewriteMartinJSONURLs(t *testing.T) {
	raw := `{"tiles":["http://martin:3000/heatmap/{z}/{x}/{y}"],"base":"http://martin:3000","nested":{"v":1}}`
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	rewritten := rewriteMartinJSONURLs(parsed, defaultMartinBaseURL, "https://maps.example.test/api/v1/tiles")
	out, err := json.Marshal(rewritten)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	tiles := got["tiles"].([]any)
	if tiles[0] != "https://maps.example.test/api/v1/tiles/heatmap/{z}/{x}/{y}" {
		t.Errorf("rewritten tile URL = %v", tiles[0])
	}
	if got["base"] != "https://maps.example.test/api/v1/tiles" {
		t.Errorf("rewritten base URL = %v", got["base"])
	}
}

func TestResolveTileProxyBaseURL_TrustedProxyGating(t *testing.T) {
	t.Run("ignores spoofed forwarded headers from untrusted peer", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://skadia.local/api/v1/tiles/style.json", nil)
		req.Host = "skadia.local"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "evil.example.invalid")

		got, ok := resolveTileProxyBaseURL(req)
		if !ok {
			t.Fatal("resolveTileProxyBaseURL returned ok=false")
		}
		if got != "http://skadia.local/api/v1/tiles" {
			t.Fatalf("base URL = %q, want http://skadia.local/api/v1/tiles", got)
		}
	})

	t.Run("uses TLS scheme on direct HTTPS request without trusted proxy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://skadia.local/api/v1/tiles/style.json", nil)
		req.Host = "skadia.local"
		req.TLS = &tls.ConnectionState{}
		req.Header.Set("X-Forwarded-Proto", "http")
		req.Header.Set("X-Forwarded-Host", "evil.example.invalid")

		got, ok := resolveTileProxyBaseURL(req)
		if !ok {
			t.Fatal("resolveTileProxyBaseURL returned ok=false")
		}
		if got != "https://skadia.local/api/v1/tiles" {
			t.Fatalf("base URL = %q, want https://skadia.local/api/v1/tiles", got)
		}
	})

	t.Run("honors forwarded headers when peer is a trusted proxy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/v1/tiles/style.json", nil)
		req.Host = "internal:8080"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "maps.example.test")
		req = req.WithContext(middleware.WithTrustedProxyContext(req.Context(), true))

		got, ok := resolveTileProxyBaseURL(req)
		if !ok {
			t.Fatal("resolveTileProxyBaseURL returned ok=false")
		}
		if got != "https://maps.example.test/api/v1/tiles" {
			t.Fatalf("base URL = %q, want https://maps.example.test/api/v1/tiles", got)
		}
	})
}

// newTileProxyRouter serves ProxyMartinTile for the given authenticated user
// (empty = unauthenticated) against the given upstream tile server.
func newTileProxyRouter(upstream, userID string) http.Handler {
	h := &Handler{MartinBaseURL: upstream}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if userID != "" {
				req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
			}
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/api/v1/tiles/*", h.ProxyMartinTile)
	return r
}

func TestProxyMartinTile_OverridesForeignUserID(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"
	const foreignUser = "00000000-0000-0000-0000-0000000000b2"

	var gotPath string
	var gotQuery url.Values
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("tile"))
	}))
	defer upstream.Close()

	tests := []struct {
		name  string
		query string
	}{
		{"no user_id", "v=1"},
		{"foreign user_id", "user_id=" + foreignUser + "&v=1"},
		{"repeated user_id", "user_id=" + foreignUser + "&user_id=" + authUser + "&user_id=" + foreignUser + "&v=1"},
		{"empty user_id", "user_id=&v=1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotPath, gotQuery = "", nil
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tiles/summits/14/8647/5761?"+tt.query, nil)
			rec := httptest.NewRecorder()
			newTileProxyRouter(upstream.URL, authUser).ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if gotPath != "/summits/14/8647/5761" {
				t.Errorf("upstream path = %q", gotPath)
			}
			if ids := gotQuery["user_id"]; len(ids) != 1 || ids[0] != authUser {
				t.Errorf("upstream user_id = %v, want exactly [%s]", ids, authUser)
			}
			if v := gotQuery.Get("v"); v != "1" {
				t.Errorf("upstream v = %q, want it forwarded unchanged", v)
			}
			if got := rec.Header().Get("Cache-Control"); got != "private, max-age=3600" {
				t.Errorf("Cache-Control = %q", got)
			}
			if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Authorization") {
				t.Errorf("Vary = %v, want it to include Authorization", rec.Header().Values("Vary"))
			}
		})
	}
}

func TestProxyMartinTile_RequiresAuthentication(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer upstream.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tiles/summits/14/1/1?user_id=someone", nil)
	rec := httptest.NewRecorder()
	newTileProxyRouter(upstream.URL, "").ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if called {
		t.Fatal("unauthenticated request reached the tile server")
	}
}

func TestProxyMartinTile_RewritesUpstreamURLsInCatalogJSON(t *testing.T) {
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tiles":["` + upstreamURL + `/summits/{z}/{x}/{y}"]}`))
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	req := httptest.NewRequest(http.MethodGet, "http://skadia.local/api/v1/tiles/summits", nil)
	req.Host = "skadia.local"
	rec := httptest.NewRecorder()
	newTileProxyRouter(upstream.URL+"/", "00000000-0000-0000-0000-0000000000a1").ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "http://skadia.local/api/v1/tiles/summits/{z}/{x}/{y}") {
		t.Errorf("body = %s, want upstream URL rewritten to the public base", rec.Body.String())
	}
	if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Authorization") {
		t.Errorf("Vary = %v, want Authorization", rec.Header().Values("Vary"))
	}
}
