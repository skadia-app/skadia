package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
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

func TestFindRouteClosuresAnswers(t *testing.T) {
	pool, _ := strict.Open(t)
	h := &Handler{GeoNotices: geonotice.Reader{DB: pool, Sources: []geonotice.Source{geonotice.DigitizeThePlanet(nil, "")}}}
	for _, c := range []struct {
		name, body string
		status     int
	}{
		{"a route", `{"lines":[[[10,47],[10.01,47]]],"routing_engine":"badrouter","profile":"mtb"}`, http.StatusOK},
		{"no JSON", `lines`, http.StatusBadRequest},
		{"no lines", `{"profile":"mtb"}`, http.StatusBadRequest},
		{"a line of one point", `{"lines":[[[10,47]]]}`, http.StatusBadRequest},
		{"a point outside the map", `{"lines":[[[10,47],[10,95]]]}`, http.StatusBadRequest},
		{"a point without a latitude", `{"lines":[[[10],[10,47]]]}`, http.StatusBadRequest},
		{"a point with an empty latitude", `{"lines":[[[10,null],[10,47]]]}`, http.StatusBadRequest},
		{"no point", `{"lines":[[null,[10,47]]]}`, http.StatusBadRequest},
		{"too long", `{"lines":[[[-80,47],[80,47]]]}`, http.StatusBadRequest},
		{"too large", `{"lines":[[` + strings.Repeat(" ", routeClosuresMaxBody) + `]]}`, http.StatusRequestEntityTooLarge},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/geo-notices/route-closures", strings.NewReader(c.body))
		rr := httptest.NewRecorder()
		h.FindRouteClosures(rr, req.WithContext(dbaccount.As(t.Context(), "11111111-1111-4111-8111-111111111111")))
		if rr.Code != c.status {
			t.Errorf("%s: status %d %s", c.name, rr.Code, rr.Body)
		}
		if c.status != http.StatusOK {
			continue
		}
		var got map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got["closures"], got["last_success"], got["stale"]) != "[] <nil> false" || got["tile_state"] == "" || got["server_time"] == "" {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// A long comparison must not keep the answers of other accounts waiting.
func TestAccountTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		turns := accountTurns{limit: 2, accounts: map[string]*accountTurn{}}
		take := func(account string) (func(), error) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			return turns.wait(ctx, account)
		}
		first, err1 := take("a")
		second, err2 := take("a")
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		if _, err := take("a"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a third request of the account: %v", err)
		}
		other, err := take("b")
		if err != nil {
			t.Fatalf("another account: %v", err)
		}
		time.AfterFunc(time.Second/2, first)
		third, err := take("a")
		if err != nil {
			t.Fatalf("after one has ended: %v", err)
		}
		second()
		third()
		other()
		if len(turns.accounts) != 0 {
			t.Errorf("%d accounts are kept", len(turns.accounts))
		}
	})
}

func TestComparingARouteTookTooLong(t *testing.T) {
	rr := httptest.NewRecorder()
	writeGeoNoticeError(rr, httptest.NewRequest(http.MethodPost, "/", nil), fmt.Errorf("compare: %w", context.DeadlineExceeded))
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d", rr.Code)
	}
}

// Closures for cycling alone concern bike rides and routes that may be one.
func TestRouteClosuresForCycling(t *testing.T) {
	for _, c := range []struct {
		engine, profile, sport string
		want                   bool
	}{
		{"badrouter", "mtb", "", true},
		{"badrouter", "road", "hiking", true},
		{"badrouter", "hiking", "", false},
		{"badrouter", "hiking", "hiking", false},
		{"badrouter", "hiking", "cycling", true},
		{"badrouter", "hiking", "e_biking", true},
		{"badrouter", "hiking", "invented", false},
		{"brouter", "fastbike", "", true},
		{"brouter", "trekking", "", true},
		{"brouter", "hiking-mountain", "", false},
		// The use is unknown.
		{"brouter", "shortest", "", true},
		{"brouter", "my-own-profile", "unknown", true},
		{"badrouter", "", "", true},
		{"badrouter", "", "invented", true},
		// The route has a sport of its own.
		{"brouter", "shortest", "hiking", false},
		{"badrouter", "", "walking", false},
		{"badrouter", "", "cycling", true},
	} {
		body := routeClosuresRequest{RoutingEngine: c.engine, Profile: c.profile, SportType: c.sport}
		if got := body.cycling(); got != c.want {
			t.Errorf("%q with %q as %q: %t", c.profile, c.engine, c.sport, got)
		}
	}
}
