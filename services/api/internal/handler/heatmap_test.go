package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Settings that cannot be read are an error, not the defaults.
func TestGetHeatmapSettingsReportsUnreadableSettings(t *testing.T) {
	h := &Handler{DB: &database.DB{Pool: testdb.OpenFailing(t, "heatmap_sample_interval_m")}}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uuid.NewString()))
	w := httptest.NewRecorder()
	h.GetHeatmapSettings(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
}
