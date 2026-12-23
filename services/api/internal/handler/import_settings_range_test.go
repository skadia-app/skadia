package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Values out of range are replaced by the defaults, the limits are kept.
func TestUpdateImportSettings_Range(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	for _, tc := range []struct{ window, threshold, wantWindow, wantThreshold int }{
		{1, 60, 1, 60},
		{120, 95, 120, 95},
		{0, 59, model.DefaultFusionTimeWindowMin, model.DefaultGPSDuplicateThreshold},
		{121, 96, model.DefaultFusionTimeWindowMin, model.DefaultGPSDuplicateThreshold},
		{-5, 80, model.DefaultFusionTimeWindowMin, 80},
	} {
		body := fmt.Sprintf(`{"conflict_strategy":"skip","gps_duplicate_threshold":%d,"fusion_time_window_min":%d}`, tc.threshold, tc.window)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/settings/import", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.UpdateImportSettings(rr, req)
		saved, err := h.DB.GetImportSettings(context.Background(), userID)
		if err != nil || rr.Code != http.StatusOK {
			t.Fatalf("PUT = %d: %s, %v", rr.Code, rr.Body.String(), err)
		}
		if saved.FusionTimeWindowMin != tc.wantWindow || saved.GPSDuplicateThreshold != tc.wantThreshold {
			t.Errorf("window %d, threshold %d saved as %d, %d, want %d, %d", tc.window, tc.threshold,
				saved.FusionTimeWindowMin, saved.GPSDuplicateThreshold, tc.wantWindow, tc.wantThreshold)
		}
	}
}

// A stored value out of range counts as the default for every reader, as when
// it is saved.
func TestGetImportSettings_StoredValuesOutOfRange(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	if _, err := pool.Exec(context.Background(),
		`UPDATE users SET fusion_time_window_min = 180, gps_duplicate_threshold = 10 WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	s, err := h.DB.GetImportSettings(context.Background(), userID)
	if err != nil || s.FusionTimeWindowMin != model.DefaultFusionTimeWindowMin || s.GPSDuplicateThreshold != model.DefaultGPSDuplicateThreshold {
		t.Errorf("settings = %+v, %v, want the defaults", s, err)
	}
}
