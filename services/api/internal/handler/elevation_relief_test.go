package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/relief"
)

type fakeElevations struct{ err error }

func (f fakeElevations) Window(_ context.Context, b dem.Bounds, _ int) (*dem.Window, error) {
	if f.err != nil {
		return nil, f.err
	}
	const step = 0.01
	w := &dem.Window{North: b.North + 2*step, West: b.West - 2*step, Step: step, Rows: 15, Cols: 25}
	w.Meters = make([]int16, w.Rows*w.Cols)
	return w, nil
}

func TestGetElevationRelief(t *testing.T) {
	const good = "bbox=10,47,10.2,47.1&width=200&height=100&theme=dark"
	for _, tc := range []struct {
		name, user, query string
		elevations        relief.Elevations
		status            int
		code, cache       string
	}{
		{"picture", "user", good, fakeElevations{}, http.StatusOK, "", "private, max-age=86400"},
		{"without login", "", good, fakeElevations{}, http.StatusUnauthorized, "", ""},
		{"no model", "user", good, fakeElevations{err: dem.ErrNoCoverage}, http.StatusNotFound, "no_relief", ""},
		{"no service", "user", good, nil, http.StatusNotFound, "no_relief", ""},
		{"failure", "user", good, fakeElevations{err: errors.New("disk")}, http.StatusInternalServerError, "", ""},
		{"no area", "user", "width=200&height=100&theme=dark", fakeElevations{}, http.StatusBadRequest, "invalid_relief", ""},
		{"not finite", "user", "bbox=NaN,47,10.2,47.1&width=200&height=100&theme=dark", fakeElevations{}, http.StatusBadRequest, "invalid_relief", ""},
		{"too large", "user", "bbox=10,47,14,48&width=200&height=100&theme=dark", fakeElevations{}, http.StatusBadRequest, "invalid_relief", ""},
		{"no theme", "user", "bbox=10,47,10.2,47.1&width=200&height=100", fakeElevations{}, http.StatusBadRequest, "invalid_relief", ""},
		{"no size", "user", "bbox=10,47,10.2,47.1&theme=light", fakeElevations{}, http.StatusBadRequest, "invalid_relief", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{}
			if tc.elevations != nil {
				h.Relief = relief.NewRenderer(tc.elevations)
			}
			r := httptest.NewRequest(http.MethodGet, "/api/v1/elevation/relief?"+tc.query, http.NoBody)
			if tc.user != "" {
				r = r.WithContext(contextWithTestUserID(r.Context(), tc.user))
			}
			w := httptest.NewRecorder()
			h.GetElevationRelief(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if got := w.Header().Get("Cache-Control"); got != tc.cache {
				t.Errorf("Cache-Control %q, want %q", got, tc.cache)
			}
			if tc.status == http.StatusOK {
				if got := w.Header().Get("Content-Type"); got != "image/jpeg" {
					t.Errorf("Content-Type %q", got)
				}
				return
			}
			if tc.code != "" && !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) {
				t.Errorf("answer without the code %s: %s", tc.code, w.Body)
			}
		})
	}
}
