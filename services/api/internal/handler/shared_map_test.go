package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/maptile"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/gate"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f mapFixture) sharedMap(path string, status int) []byte {
	f.t.Helper()
	router := chi.NewRouter()
	router.Get("/shared-map/summary", f.h.GetSharedMapSummary)
	router.Get("/shared-map/tiles/{z}/{x}/{y}", f.h.GetSharedMapTile)
	r := httptest.NewRequest(http.MethodGet, "/shared-map/"+path, nil)
	if f.account != "" {
		r = r.WithContext(context.WithValue(dbaccount.As(r.Context(), f.account), middleware.UserIDKey, f.account))
	}
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, r)
	if rr.Code != status || rr.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatalf("%s: got %d %q, want %d: %.300s", path, rr.Code, rr.Header().Get("Cache-Control"), status, rr.Body.String())
	}
	return rr.Body.Bytes()
}

func TestSharedMapRequests(t *testing.T) {
	f := mapFixture{t, &Handler{}, ""}
	f.sharedMap("summary", 401)
	f.sharedMap("tiles/0/0/0", 401)
	f.account = "00000000-0000-4000-8000-000000000001"
	for _, tile := range []string{"17/0/0", "1/2/0", "1/0/2", "1/-1/0", "x/0/0"} {
		f.sharedMap("tiles/"+tile, 404)
	}
	for _, query := range []string{"user_id=x", "date_to=2026-02-29", "sport_type=running:&sport_type=cycling:", "unknown=1"} {
		f.sharedMap("summary?"+query, 400)
		f.sharedMap("tiles/0/0/0?"+query, 400)
	}
}

func TestSharedMapAnswers(t *testing.T) {
	setup := newMapFixture(t)
	setup.track("running", mapCrossing, nil)
	released := setup.track("cycling", mapCrossing, nil)
	setup.exec("UPDATE activities SET visibility=CASE WHEN id=$1 THEN 'public' ELSE 'private' END WHERE user_id=$2", released, setup.account)
	f := setup.boundReader()
	summary := func(query string, want model.SharedMapSummary) {
		t.Helper()
		var got model.SharedMapSummary
		if err := json.Unmarshal(f.sharedMap("summary"+query, 200), &got); err != nil || got != want {
			t.Errorf("summary%s: %+v, want %+v: %v", query, got, want, err)
		}
	}
	summary("", model.SharedMapSummary{Total: 2, Shared: 1})
	summary("?sport_type=running:", model.SharedMapSummary{Total: 1})
	summary("?sport_type=", model.SharedMapSummary{})

	tile := maptile.At(orb.Point{12, 42}, 12)
	path := "tiles/12/" + strconv.Itoa(int(tile.X)) + "/" + strconv.Itoa(int(tile.Y))
	layers, err := mvt.Unmarshal(f.sharedMap(path, 200))
	if err != nil || len(layers) != 1 || len(layers[0].Features) != 1 || layers[0].Features[0].Properties["activity_id"] != released {
		t.Errorf("tile: %v, %v", layers, err)
	}
	f.sharedMap(path+"?sport_type=running:", 204)

	stranger := newMapFixture(t)
	f.account = stranger.account
	summary("", model.SharedMapSummary{})
	f.sharedMap(path, 204)
}

// The map asks again for a tile after these answers.
func TestSharedMapErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		retry  string
	}{
		{errors.Join(gate.ErrBusy, context.DeadlineExceeded), 429, "3"},
		{context.DeadlineExceeded, 504, "3"},
		{errors.New("synthetic"), 500, ""},
	} {
		rr := httptest.NewRecorder()
		writeSharedMapError(rr, httptest.NewRequest(http.MethodGet, "/", nil), tc.err)
		if rr.Code != tc.status || rr.Header().Get("Retry-After") != tc.retry {
			t.Errorf("%v: %d, retry %q", tc.err, rr.Code, rr.Header().Get("Retry-After"))
		}
	}
}
