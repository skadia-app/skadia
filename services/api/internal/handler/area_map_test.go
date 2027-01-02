package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/areamap"
)

type failingMapData struct{ err error }

func (f failingMapData) Begin(context.Context) (pgx.Tx, error) { return nil, f.err }

// slowMapData runs out of time in its first query.
type slowMapData struct{ pgx.Tx }

func (s slowMapData) Begin(context.Context) (pgx.Tx, error) { return s, nil }
func (slowMapData) Rollback(context.Context) error          { return nil }
func (slowMapData) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (s slowMapData) QueryRow(context.Context, string, ...any) pgx.Row { return s }
func (slowMapData) Scan(...any) error                                  { return &pgconn.PgError{Code: "57014"} }

func TestGetAreaMap_Refuses(t *testing.T) {
	const good = "bbox=10,47,10.2,47.1&width=200&height=100"
	for _, tc := range []struct {
		name, user, query string
		data              areamap.Beginner
		status            int
		code              string
	}{
		{"without login", "", good, failingMapData{}, http.StatusUnauthorized, ""},
		{"no reader", "user", good, nil, http.StatusNotFound, "no_map"},
		{"too slow", "user", good, slowMapData{}, http.StatusServiceUnavailable, "area_map_busy"},
		{"failure", "user", good, failingMapData{errors.New("down")}, http.StatusInternalServerError, ""},
		{"no area", "user", "width=200&height=100", failingMapData{}, http.StatusBadRequest, "invalid_area_map"},
		{"too large", "user", "bbox=10,47,14,48&width=200&height=100", failingMapData{}, http.StatusBadRequest, "invalid_area_map"},
		{"no size", "user", "bbox=10,47,10.2,47.1", failingMapData{}, http.StatusBadRequest, "invalid_area_map"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{}
			if tc.data != nil {
				h.AreaMap = areamap.NewReader(tc.data)
			}
			r := httptest.NewRequest(http.MethodGet, "/api/v1/geo/area-map?"+tc.query, http.NoBody)
			if tc.user != "" {
				r = r.WithContext(contextWithTestUserID(r.Context(), tc.user))
			}
			w := httptest.NewRecorder()
			h.GetAreaMap(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if got := w.Header().Get("Cache-Control"); got != "" {
				t.Errorf("Cache-Control %q", got)
			}
			if !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "47.1") {
				t.Errorf("answer %s", w.Body)
			}
		})
	}
}
