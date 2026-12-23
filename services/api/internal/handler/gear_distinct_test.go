package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestDistinctGearEndpoints(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)
	r := chi.NewRouter()
	r.Get("/gear/distinct-pairs", h.ListDistinctGear)
	r.Put("/gear/{id}/distinct-from/{otherId}", h.KeepGearDistinct)
	r.Delete("/gear/{id}/distinct-from/{otherId}", h.AllowGearDuplicate)
	request := func(method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, http.NoBody)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)))
		if rr.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rr.Code, status, rr.Body.String())
		}
		return rr
	}
	kept := func(want int) {
		t.Helper()
		var pairs []database.DistinctGear
		if err := json.NewDecoder(request(http.MethodGet, "/gear/distinct-pairs", http.StatusOK).Body).Decode(&pairs); err != nil || pairs == nil || len(pairs) != want {
			t.Fatalf("kept pairs %v, want %d: %v", pairs, want, err)
		}
	}
	var ids [2]string
	for i := range ids {
		g, err := h.DB.CreateGear(t.Context(), userID, &model.GearCreate{Name: "City bike", Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = g.ID
	}
	pair := "/gear/" + ids[1] + "/distinct-from/" + ids[0]
	kept(0)
	request(http.MethodPut, pair, http.StatusNoContent)
	kept(1)
	request(http.MethodDelete, "/gear/"+ids[0]+"/distinct-from/"+ids[1], http.StatusNoContent)
	kept(0)
	request(http.MethodPut, "/gear/"+ids[0]+"/distinct-from/"+ids[0], http.StatusBadRequest)
	request(http.MethodPut, "/gear/"+ids[0]+"/distinct-from/"+uuid.NewString(), http.StatusNotFound)
	request(http.MethodPut, "/gear/"+ids[0]+"/distinct-from/other", http.StatusBadRequest)
}
