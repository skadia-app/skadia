package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
)

func TestAPIResponseCacheDefault(t *testing.T) {
	router := buildLiveTestRouter(t, nil)
	// Every registered route must pass the same boundary as the probes,
	// including exports and routes outside the versioned API.
	if err := chi.Walk(router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !isBackendPath(path) {
			t.Errorf("%s %s bypasses the API cache policy", method, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/livez", 200},
		{"GET", "/api/v1/sports/taxonomy", 200},
		{"GET", "/api/v1/activities", 401},
		{"GET", "/api/not-a-route", 404},
		{"POST", "/livez", 405},
		{"POST", "/api/v1/auth/login", 403},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.status == 403 {
			req.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		res := rec.Result()
		_ = res.Body.Close()
		if got := res.Header.Values("Cache-Control"); res.StatusCode != tc.status || len(got) != 1 || got[0] != "no-store" {
			t.Errorf("%s %s: got %d, Cache-Control %q, want %d, no-store", tc.method, tc.path, res.StatusCode, got, tc.status)
		}
	}
}

func TestAPIResponseCacheOnFirstWrite(t *testing.T) {
	router := buildLiveTestRouter(t, nil)
	for _, tc := range []struct {
		name   string
		handle http.HandlerFunc
		status int
		want   string
	}{
		{"empty", func(http.ResponseWriter, *http.Request) {}, 200, "no-store"},
		{"failure", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "failed", 500) }, 500, "no-store"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusTemporaryRedirect) }, 307, "no-store"},
		{"flush", func(w http.ResponseWriter, _ *http.Request) { w.(http.Flusher).Flush() }, 200, "no-store"},
		{"stream", func(w http.ResponseWriter, _ *http.Request) {
			httpcache.Set(w.Header(), httpcache.NoCache)
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("data: ok\n\n"))
		}, 200, "no-cache"},
	} {
		path := "/api/test/" + tc.name
		router.Get(path, tc.handle)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		res := rec.Result()
		_ = res.Body.Close()
		if got := res.Header.Get("Cache-Control"); got != tc.want || res.StatusCode != tc.status {
			t.Errorf("%s: got %d, %q, want %d, %q", path, res.StatusCode, got, tc.status, tc.want)
		}
		if tc.name == "stream" && (!rec.Flushed || rec.Body.String() != "data: ok\n\n") {
			t.Error("stream did not flush and deliver its event")
		}
	}
}
