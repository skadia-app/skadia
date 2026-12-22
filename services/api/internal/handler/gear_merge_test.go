package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMergeGearStatus(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	var ids []string
	for _, name := range []string{"First", "Second"} {
		item, err := h.DB.CreateGear(t.Context(), user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	for _, tc := range []struct {
		name, source string
		want         int
	}{
		{"invalid ID", "abc", http.StatusBadRequest},
		{"unknown item", uuid.NewString(), http.StatusNotFound},
		{"two items", ids[1], http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/gear/"+ids[0]+"/merge", strings.NewReader(`{"merge_from_id":"`+tc.source+`"}`))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", ids[0])
		req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, rctx))
		w := httptest.NewRecorder()
		h.MergeGear(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: status %d, want %d: %s", tc.name, w.Code, tc.want, w.Body)
		}
	}
}
