package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Settings that cannot be read are an error, not the defaults.
func TestGetHeatmapSettingsReportsUnreadableSettings(t *testing.T) {
	h := &Handler{DB: &database.DB{Pool: testdb.OpenFailing(t, "teleport_threshold_m")}}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uuid.NewString()))
	w := httptest.NewRecorder()
	h.GetHeatmapSettings(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", w.Code)
	}
}

// A page loaded before the upgrade still sends sampling_interval_m, whatever
// value it holds. The other settings are saved, and the field is ignored: it
// does not come back, and the column that older versions read keeps its value.
func TestUpdateHeatmapSettingsIgnoresTheSamplingInterval(t *testing.T) {
	fixture := testdb.Open(t)
	userID := insertTestUser(t, fixture)
	if _, err := fixture.Exec(t.Context(), `UPDATE users SET heatmap_sample_interval_m = 35 WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	ctx := context.WithValue(dbaccount.As(t.Context(), userID), middleware.UserIDKey, userID)
	serve := func(handle http.HandlerFunc, method, body string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handle(w, httptest.NewRequestWithContext(ctx, method, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d, %s", method, body, w.Code, w.Body)
		}
		return strings.TrimSpace(w.Body.String())
	}
	for _, field := range []string{``, `"sampling_interval_m":50,`, `"sampling_interval_m":0,`, `"sampling_interval_m":null,`} {
		if _, err := fixture.Exec(t.Context(), `UPDATE users SET teleport_threshold_m = 2000, teleport_filter_map = true WHERE id = $1`, userID); err != nil {
			t.Fatal(err)
		}
		const want = `{"teleport_threshold_m":750,"teleport_filter_map":false,"teleport_filter_activity":true}`
		if got := serve(h.UpdateHeatmapSettings, http.MethodPut, "{"+field+want[1:]); got != want {
			t.Errorf("saved with %q: %s, want %s", field, got, want)
		}
		if got := serve(h.GetHeatmapSettings, http.MethodGet, ""); got != want {
			t.Errorf("read after %q: %s, want %s", field, got, want)
		}
	}
	var stored int
	if err := fixture.QueryRow(t.Context(), `SELECT heatmap_sample_interval_m FROM users WHERE id = $1`, userID).Scan(&stored); err != nil || stored != 35 {
		t.Errorf("stored interval = %d, %v; want it unchanged", stored, err)
	}
}
