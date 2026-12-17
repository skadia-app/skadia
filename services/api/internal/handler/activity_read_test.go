package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestActivityReadHandlersRequireUser(t *testing.T) {
	h := &Handler{}
	for name, handler := range map[string]http.HandlerFunc{"list": h.ListActivities, "detail": h.GetActivity} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/activities", nil))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
		})
	}
}

func TestActivityListRejectsInvalidReviewFiltersBeforeDatabaseAccess(t *testing.T) {
	for _, query := range []string{"lift_review=invalid", "value_review=invalid"} {
		t.Run(query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/activities?"+query, nil)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-0000000000aa"))
			rec := httptest.NewRecorder()
			(&Handler{}).ListActivities(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
		})
	}
}
