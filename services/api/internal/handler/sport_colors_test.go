package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func sportColorsRequest(h *Handler, userID, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/v1/settings/sport-colors", strings.NewReader(body))
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	w := httptest.NewRecorder()
	if method == http.MethodGet {
		h.GetSportColors(w, r)
	} else {
		h.PatchSportColors(w, r)
	}
	return w
}

func TestSportColorsRejectInvalidRequestsBeforeStorage(t *testing.T) {
	h := &Handler{}
	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		if w := sportColorsRequest(h, "", method, `{"reset":true}`); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without account returned %d", method, w.Code)
		}
	}
	id := uuid.NewString()
	for _, body := range []string{
		`null`, `{}`, `{"colors":null,"reset":true}`, `{"reset":null,"colors":{"running":"#abcdef"}}`,
		`{"reset":true}{}`, `{"reset":true,"user_id":"other"}`,
		`{"colors":{"Running":"#abcdef"}}`, `{"colors":{"running:not_a_subtype":null}}`,
		`{"colors":{"category:running":"#abcdef"}}`, `{"colors":{"category:run:trail":null}}`,
		`{"colors":{"category:":null}}`, `{"colors":{"category:RUN":"#abcdef"}}`,
		`{"colors":{"trail":"#abcdef"}}`, `{"colors":{"invalid":null}}`,
		`{"colors":{"running":"#abc"}}`, `{"colors":{"running":"#12345g"}}`,
		`{"colors":{"running":" #abcdef"}}`, `{"colors":{"running":123}}`,
		`{"reset":true,"colors":{"running":"#abcdef","cycling":"#abcdef00"}}`,
	} {
		if w := sportColorsRequest(h, id, http.MethodPatch, body); w.Code != http.StatusBadRequest {
			t.Errorf("PATCH %s returned %d", body, w.Code)
		}
	}
}

func TestSportColorsPerAccount(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	a, b := insertTestUser(t, pool), insertTestUser(t, pool)
	check := func(user, body string, want map[string]string) {
		t.Helper()
		method := http.MethodGet
		if body != "" {
			method = http.MethodPatch
		}
		w := sportColorsRequest(h, user, method, body)
		var got map[string]string
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
			json.Unmarshal(w.Body.Bytes(), &got) != nil || got == nil || !maps.Equal(got, want) {
			t.Fatalf("%s %s returned %d %s, want %v", method, body, w.Code, w.Body, want)
		}
	}
	check(a, "", map[string]string{})
	check(a, `{"colors":{"cycling:road":"#123456","cycling":"#abcdef"}}`, map[string]string{"cycling:road": "#123456", "cycling": "#abcdef"})
	check(a, `{"colors":{"cycling:road":null,"cycling":null}}`, map[string]string{})
	check(a, `{"colors":{"category:run":"#112233","running":"#abcdef"}}`, map[string]string{"category:run": "#112233", "running": "#abcdef"})
	check(a, `{"colors":{"running":null}}`, map[string]string{"category:run": "#112233"})
	check(a, "", map[string]string{"category:run": "#112233"})
	check(b, "", map[string]string{})
	check(a, `{"colors":{"category:run":null}}`, map[string]string{})
	check(a, `{"colors":{"running":"#aBc123","cycling":"#ffffff"}}`, map[string]string{"running": "#aBc123", "cycling": "#ffffff"})
	check(a, `{"colors":{"cycling":null,"hiking":"#000000"},"reset":false}`, map[string]string{"running": "#aBc123", "hiking": "#000000"})
	check(b, "", map[string]string{})
	check(b, `{"colors":{"running":"#000001"}}`, map[string]string{"running": "#000001"})
	check(a, `{"reset":true,"colors":{"cycling":"#abcdef"}}`, map[string]string{"cycling": "#abcdef"})
	check(a, "", map[string]string{"cycling": "#abcdef"})
	check(a, `{"reset":true}`, map[string]string{})
	check(b, "", map[string]string{"running": "#000001"})

	var wg sync.WaitGroup
	for _, body := range []string{`{"colors":{"running":"#000000"}}`, `{"colors":{"cycling":"#ffffff"}}`} {
		wg.Go(func() {
			if w := sportColorsRequest(h, a, http.MethodPatch, body); w.Code != http.StatusOK {
				t.Errorf("concurrent PATCH returned %d %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	check(a, "", map[string]string{"running": "#000000", "cycling": "#ffffff"})
}
