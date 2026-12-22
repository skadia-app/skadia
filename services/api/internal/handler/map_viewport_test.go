package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func viewportRequest(t *testing.T, h *Handler, method, userID, authMethod, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/v1/settings/map-viewport", strings.NewReader(body))
	ctx := context.WithValue(r.Context(), middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, middleware.AuthMethodKey, authMethod)
	r = r.WithContext(ctx)
	w := httptest.NewRecorder()
	if method == http.MethodGet {
		h.GetMapViewport(w, r)
	} else {
		h.PutMapViewport(w, r)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("viewport response may be cached")
	}
	return w
}

func TestMapViewportRequiresSession(t *testing.T) {
	h := &Handler{}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		for _, tc := range []struct {
			id, auth string
			status   int
		}{{"", "", 401}, {uuid.NewString(), "api_key", 403}, {uuid.NewString(), "", 403}} {
			w := viewportRequest(t, h, method, tc.id, tc.auth, `null`)
			if w.Code != tc.status {
				t.Fatalf("auth status=%d want %d", w.Code, tc.status)
			}
		}
	}
}

func TestMapViewportAccountPreferenceLifecycle(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	a, b := insertTestUser(t, pool), insertTestUser(t, pool)
	body := `{"center":[370,42.25],"zoom":0,"viewMode":"tracks","baseStyle":"osm"}`
	checkNull := func(user string) {
		t.Helper()
		w := viewportRequest(t, h, http.MethodGet, user, "jwt", "")
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "null" {
			t.Fatalf("unset status=%d body=%s", w.Code, w.Body.String())
		}
	}
	checkNull(a)
	checkNull(b)
	w := viewportRequest(t, h, http.MethodPut, a, "jwt", body)
	if w.Code != 200 {
		t.Fatalf("save status=%d", w.Code)
	}
	var want model.MapViewport
	if err := json.Unmarshal(w.Body.Bytes(), &want); err != nil {
		t.Fatal(err)
	}
	if want.Center != [2]float64{10, 42.25} || want.Zoom != 0 {
		t.Fatal("zero zoom or wrapped longitude changed")
	}
	checkStored := func() {
		t.Helper()
		w := viewportRequest(t, h, http.MethodGet, a, "jwt", "")
		var got model.MapViewport
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got != want {
			t.Fatal("stored viewport changed")
		}
	}
	checkStored()
	checkNull(b)
	for _, bad := range []string{`{}`, `{"center":[1,2]}`, strings.Replace(body, `[370,42.25]`, `[1,95]`, 1), body + `{}`, strings.Replace(body, `}`, `,"user_id":"`+b+`"}`, 1)} {
		if w := viewportRequest(t, h, http.MethodPut, a, "jwt", bad); w.Code != 400 {
			t.Fatalf("invalid body status=%d", w.Code)
		}
		checkStored()
		checkNull(b)
	}
	// Public session profile responses must not start exposing location preferences.
	for _, f := range []func(http.ResponseWriter, *http.Request){h.GetMe, h.GetProfile} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, a))
		w := httptest.NewRecorder()
		f(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), "map_viewport") || strings.Contains(w.Body.String(), "center") {
			t.Fatal("profile includes viewport or failed")
		}
	}
	if w := viewportRequest(t, h, http.MethodPut, a, "jwt", `null`); w.Code != 200 {
		t.Fatalf("reset status=%d", w.Code)
	}
	checkNull(a)
	for _, state := range []string{"deleted_at=NOW()", "is_active=false"} {
		id := insertTestUser(t, pool)
		if _, err := pool.Exec(t.Context(), "UPDATE users SET "+state+" WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			if w := viewportRequest(t, h, method, id, "jwt", body); w.Code != 401 {
				t.Fatalf("inactive account status=%d", w.Code)
			}
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if w := viewportRequest(t, h, method, uuid.NewString(), "jwt", body); w.Code != 401 {
			t.Fatalf("unknown account status=%d", w.Code)
		}
	}
}
