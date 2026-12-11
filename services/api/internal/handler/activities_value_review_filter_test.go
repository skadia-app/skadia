package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// TestListActivities_InvalidValueReviewFilter pins the 400 for any
// value_review value other than "open"; the check runs before any DB access.
func TestListActivities_InvalidValueReviewFilter(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/activities?value_review=x", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-0000000000aa"))
	rec := httptest.NewRecorder()

	h.ListActivities(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
