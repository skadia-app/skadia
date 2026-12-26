package handler

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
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
	r.Use(httpcache.DefaultNoStore)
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

	var gotPath, gotRawQuery string
	var gotQuery url.Values
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":{"summits":{"content_type":"application/x-protobuf"}}}`))
			return
		}
		gotPath = r.URL.Path
		gotRawQuery = r.URL.RawQuery
		gotQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("tile"))
	}))
	defer upstream.Close()

	tests := []struct {
		name  string
		query string
		wantV string // value of v forwarded upstream
	}{
		{"no user_id", "v=1", "1"},
		{"foreign user_id", "user_id=" + foreignUser + "&v=1", "1"},
		{"repeated user_id", "user_id=" + foreignUser + "&user_id=" + authUser + "&user_id=" + foreignUser + "&v=1", "1"},
		{"empty user_id", "user_id=&v=1", "1"},
		{"percent-encoded key", "user%5Fid=" + foreignUser + "&v=1", "1"},
		{"encoded separator in value", "user_id=" + foreignUser + "%26user_id%3D" + foreignUser + "&v=1", "1"},
		// A semicolon is not a query separator; the malformed pair is dropped
		// instead of being forwarded as raw text.
		{"semicolon separator", "v=1;user_id=" + foreignUser, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotPath, gotRawQuery, gotQuery = "", "", nil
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
			// The tile server must not see the client-supplied id in any form.
			if decoded, err := url.QueryUnescape(gotRawQuery); err != nil || strings.Contains(decoded, foreignUser) {
				t.Errorf("upstream raw query %q carries the client-supplied user_id", gotRawQuery)
			}
			if v := gotQuery.Get("v"); v != tt.wantV {
				t.Errorf("upstream v = %q, want %q", v, tt.wantV)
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
		if r.URL.Path == "/catalog" {
			_, _ = w.Write([]byte(`{"tiles":{"summits":{"content_type":"application/x-protobuf"}}}`))
			return
		}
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
	if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "X-API-Key") {
		t.Errorf("Vary = %v, want X-API-Key", rec.Header().Values("Vary"))
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Errorf("TileJSON Cache-Control = %q, want private, no-cache", got)
	}
}

func TestProxyMartinTile_Allowlist(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"

	var mu sync.Mutex
	var forwarded []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":{"summits":{},"basemap":{}},"sprites":{"default":{}},"fonts":{"Noto":{}}}`))
			return
		}
		mu.Lock()
		forwarded = append(forwarded, r.URL.Path)
		mu.Unlock()
		if strings.Count(r.URL.Path, "/") == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":[]}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("pbf"))
	}))
	defer upstream.Close()

	router := newTileProxyRouter(upstream.URL, authUser)

	allowedPaths := []string{
		"/api/v1/tiles/catalog",
		"/api/v1/tiles/summits",
		"/api/v1/tiles/basemap",
		"/api/v1/tiles/basemap/0/0/0",
		"/api/v1/tiles/basemap/10/529/349",
	}
	for _, p := range allowedPaths {
		t.Run("allows "+p, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://skadia.local"+p, nil)
			req.Host = "skadia.local"
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if p == "/api/v1/tiles/catalog" {
				assertCachePolicy(t, rec.Header(), httpcache.PrivateRevalidate)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200", p, rec.Code)
			}
		})
	}

	mu.Lock()
	forwarded = nil
	mu.Unlock()

	rejectedPaths := []string{
		"/api/v1/tiles/",
		"/api/v1/tiles/metrics",
		"/api/v1/tiles/health",
		"/api/v1/tiles/style.json",
		"/api/v1/tiles/_/health",
		"/api/v1/tiles/unknown",
		"/api/v1/tiles/unknown/10/529/349",
		"/api/v1/tiles/default",
		"/api/v1/tiles/sprite/default.json",
		"/api/v1/tiles/font/Noto/0-255",
		"/api/v1/tiles/basemap/10/529",
		"/api/v1/tiles/basemap/10/529/349/extra",
		"/api/v1/tiles/basemap/abc/529/349",
		"/api/v1/tiles/basemap/-1/0/0",
		"/api/v1/tiles/basemap/01/0/0",
		"/api/v1/tiles/basemap/10/529/349/",
		"/api/v1/tiles/basemap/..%2Fmetrics",
	}
	for _, p := range rejectedPaths {
		t.Run("rejects "+p, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://skadia.local"+p, nil)
			req.Host = "skadia.local"
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s = %d, want 404", p, rec.Code)
			}
		})
	}

	mu.Lock()
	defer mu.Unlock()
	if len(forwarded) != 0 {
		t.Fatalf("rejected paths reached upstream: %v", forwarded)
	}
}

func TestProxyMartinTile_RefreshesCatalogOnHotReload(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"

	var mu sync.Mutex
	hasBasemap := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			enabled := hasBasemap
			mu.Unlock()
			if enabled {
				_, _ = w.Write([]byte(`{"tiles":{"summits":{},"basemap":{}}}`))
			} else {
				_, _ = w.Write([]byte(`{"tiles":{"summits":{}}}`))
			}
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("pbf"))
	}))
	defer upstream.Close()

	h := &Handler{MartinBaseURL: upstream.URL}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, authUser))
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/api/v1/tiles/*", h.ProxyMartinTile)

	// Populate cache with summits only.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/summits/10/1/1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("initial summits = %d, want 200", rec.Code)
	}

	// basemap not yet present -> 404.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/10/1/1", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("before hot-reload basemap = %d, want 404", rec.Code)
	}

	// Simulate hot-reload of basemap.pmtiles after miss-refresh cooldown.
	mu.Lock()
	hasBasemap = true
	mu.Unlock()
	h.martinCatalog.mu.Lock()
	h.martinCatalog.lastRefresh = time.Now().Add(-martinCatalogMissRefreshCooldown - time.Second)
	h.martinCatalog.mu.Unlock()

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/10/1/1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("after hot-reload basemap = %d, want 200", rec.Code)
	}
}

func TestProxyMartinTile_CatalogUnreachableReturns502(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer upstream.Close()

	rec := httptest.NewRecorder()
	newTileProxyRouter(upstream.URL, authUser).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/0/0/0", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
}

func TestProxyMartinTile_LogsFailureWithoutPositionAndAccount(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/catalog" {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(`{"tiles":{"summits":{}}}`))
	}))
	defer upstream.Close()
	logged := captureLogs(t)

	rec := httptest.NewRecorder()
	newTileProxyRouter(upstream.URL, authUser).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/summits/14/8647/5761", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	if text := logged.String(); !strings.Contains(text, "source=summits") || strings.Contains(text, "8647") || strings.Contains(text, authUser) {
		t.Errorf("logged %s", text)
	}
}

func TestProxyMartinTile_CoalescesCatalogRefreshAndFallsBackToStaleOnError(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"

	var catalogHits atomic.Int32
	var failCatalog atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			catalogHits.Add(1)
			time.Sleep(25 * time.Millisecond)
			if failCatalog.Load() {
				http.Error(w, "transient error", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":{"basemap":{}}}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("pbf"))
	}))
	defer upstream.Close()

	h := &Handler{MartinBaseURL: upstream.URL}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, authUser))
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/api/v1/tiles/*", h.ProxyMartinTile)

	// Fire 8 concurrent tile requests on a cold cache — catalog should be fetched only once.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/10/529/349", nil)
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("req %d status = %d, want 200", i, rec.Code)
			}
		})
	}
	wg.Wait()

	if hits := catalogHits.Load(); hits != 1 {
		t.Fatalf("concurrent catalog hits = %d, want 1", hits)
	}

	// Expire cache and simulate transient /catalog error -> stale snapshot still serves basemap.
	failCatalog.Store(true)
	h.martinCatalog.mu.Lock()
	h.martinCatalog.expiresAt = time.Now().Add(-time.Second)
	h.martinCatalog.mu.Unlock()

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/10/529/349", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("stale fallback status = %d, want 200", rec.Code)
	}
}

func TestProxyMartinTile_FailedCatalogRefreshIsNotRepeatedPerRequest(t *testing.T) {
	const authUser = "00000000-0000-0000-0000-0000000000a1"

	var catalogHits atomic.Int32
	var tileHits atomic.Int32
	var failCatalog atomic.Bool
	failCatalog.Store(true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			catalogHits.Add(1)
			time.Sleep(25 * time.Millisecond)
			if failCatalog.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":{"basemap":{}}}`))
			return
		}
		tileHits.Add(1)
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("pbf"))
	}))
	defer upstream.Close()

	h := &Handler{MartinBaseURL: upstream.URL}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, authUser))
			next.ServeHTTP(w, req)
		})
	})
	r.Get("/api/v1/tiles/*", h.ProxyMartinTile)

	serve := func() int {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/10/529/349", nil))
		return rec.Code
	}

	// Cold cache, catalog down: concurrent requests share one failed probe.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if code := serve(); code != http.StatusBadGateway {
				t.Errorf("status = %d, want 502", code)
			}
		})
	}
	wg.Wait()
	if hits := catalogHits.Load(); hits != 1 {
		t.Fatalf("catalog hits with cold cache = %d, want 1", hits)
	}
	if hits := tileHits.Load(); hits != 0 {
		t.Fatalf("tile hits without catalog = %d, want 0", hits)
	}

	// Once the catalog recovers and the cooldown has passed, the next request refreshes.
	failCatalog.Store(false)
	h.martinCatalog.mu.Lock()
	h.martinCatalog.failedAt = time.Now().Add(-martinCatalogFailureCooldown)
	h.martinCatalog.mu.Unlock()
	if code := serve(); code != http.StatusOK {
		t.Fatalf("status after recovery = %d, want 200", code)
	}
	if hits := catalogHits.Load(); hits != 2 {
		t.Fatalf("catalog hits after recovery = %d, want 2", hits)
	}

	// Expired snapshot, catalog down again: the stale snapshot keeps serving
	// and further requests within the cooldown do not probe again.
	failCatalog.Store(true)
	h.martinCatalog.mu.Lock()
	h.martinCatalog.expiresAt = time.Now().Add(-time.Second)
	h.martinCatalog.mu.Unlock()
	for range 5 {
		if code := serve(); code != http.StatusOK {
			t.Fatalf("stale fallback status = %d, want 200", code)
		}
	}
	if hits := catalogHits.Load(); hits != 3 {
		t.Fatalf("catalog hits with stale snapshot = %d, want 3", hits)
	}
}

func TestProxyMartinTile_RefreshSurvivesCancelledClient(t *testing.T) {
	var catalogHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			catalogHits.Add(1)
			time.Sleep(50 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":{"basemap":{}}}`))
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("pbf"))
	}))
	defer upstream.Close()

	h := &Handler{MartinBaseURL: upstream.URL}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, err := h.isAllowedMartinSource(ctx, "basemap"); err != nil {
		t.Fatalf("isAllowedMartinSource with cancelled client: %v", err)
	}

	allowed, err := h.isAllowedMartinSource(context.Background(), "basemap")
	if err != nil || !allowed {
		t.Fatalf("allowed = %v, err = %v; want true, nil", allowed, err)
	}
	if hits := catalogHits.Load(); hits != 1 {
		t.Fatalf("catalog hits = %d, want 1 (refresh must survive the cancelled client)", hits)
	}
}
