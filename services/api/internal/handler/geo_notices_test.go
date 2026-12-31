package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geonotice"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
)

// A browser may keep a tile for good only under the state it was made for.
func TestGeoNoticeTileAnswers(t *testing.T) {
	pool, _ := strict.Open(t)
	h := &Handler{GeoNotices: geonotice.Reader{DB: pool, Sources: []geonotice.Source{geonotice.DigitizeThePlanet(nil, "")}}}
	router := chi.NewRouter()
	router.Get("/tiles/{z}/{x}/{y}", h.GetGeoNoticeTile)
	router.Get("/{id}", h.GetGeoNotice)
	ask := func(path, version string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("If-None-Match", version)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req.WithContext(dbaccount.As(t.Context(), "11111111-1111-4111-8111-111111111111")))
		return rr
	}

	status, err := h.GeoNotices.Status(dbaccount.As(t.Context(), "11111111-1111-4111-8111-111111111111"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	state := status.TileState
	for _, c := range []struct {
		name, path, version string
		status              int
		policy              httpcache.Policy
	}{
		{"the current state", "/tiles/14/0/0?state=" + state, "", http.StatusNoContent, httpcache.PrivateImmutable},
		{"an old state", "/tiles/14/0/0?state=old", "", http.StatusNoContent, httpcache.PrivateRevalidate},
		{"no state", "/tiles/14/0/0", "", http.StatusNoContent, httpcache.PrivateRevalidate},
		{"a kept tile", "/tiles/14/0/0?state=old", `"` + state + `"`, http.StatusNotModified, httpcache.PrivateRevalidate},
		{"a kept tile of another state", "/tiles/14/0/0", `"old"`, http.StatusNoContent, httpcache.PrivateRevalidate},
	} {
		rr := ask(c.path, c.version)
		if rr.Code != c.status || rr.Header().Get("ETag") != `"`+state+`"` {
			t.Errorf("%s: status %d, ETag %q", c.name, rr.Code, rr.Header().Get("ETag"))
		}
		assertCachePolicy(t, rr.Header(), c.policy)
	}
	for _, path := range []string{"/tiles/15/0/0", "/tiles/-1/0/0", "/tiles/1/2/0", "/tiles/1/0/2", "/tiles/1/-1/0", "/tiles/a/0/0", "/0", "/a"} {
		if rr := ask(path, ""); rr.Code != http.StatusNotFound || rr.Header().Get("Cache-Control") != "" {
			t.Errorf("%s: status %d, kept for %q", path, rr.Code, rr.Header().Get("Cache-Control"))
		}
	}
}
