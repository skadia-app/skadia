package analytics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Without "to" the values of the account's current day are included, also when
// the server is still on the day before.
func TestHealthAnalyticsEndOnAccountDay(t *testing.T) {
	h := &Handler{DB: &database.DB{Pool: testdb.Open(t)}}
	id := uuid.NewString()
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO users (id, username, email, registration_source, timezone)
		VALUES ($1, $2, $3, 'test', 'Pacific/Kiritimati')`, id, "health-"+id, "health-"+id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = h.DB.Pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id) })
	// The account is on the next day of a server in UTC from 10:00 UTC on.
	now := time.Now().In(time.FixedZone("", 14*3600))
	at := time.Date(now.Year(), now.Month(), now.Day(), 0, 1, 0, 0, now.Location())
	if err := h.DB.UpsertHealthWeightEntry(t.Context(), &model.HealthWeightEntry{UserID: id, MeasuredAtUTC: at.UTC(),
		WeightG: 71000, SourceType: "manual"}); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.UpsertHealthReadinessScore(t.Context(), &model.HealthReadinessScore{UserID: id, CalendarDate: at.Format(time.DateOnly),
		HRVWeeklyAvgMS: new(54.0), SourceType: "garmin"}); err != nil {
		t.Fatal(err)
	}
	for name, get := range map[string]http.HandlerFunc{"weight": h.GetWeight, "metrics": h.GetHealthMetrics,
		"hrv-correlation": h.GetHRVCorrelation, "hrv-correlation?to=invalid": h.GetHRVCorrelation} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/"+name, nil)
		rec := httptest.NewRecorder()
		get(rec, req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, id)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), at.Format(time.DateOnly)) {
			t.Errorf("%s: %d %s, want a value of %s", name, rec.Code, rec.Body.String(), at.Format(time.DateOnly))
		}
	}
}

// A failed read answers with a fixed text. Its cause can describe the
// database and stays in the log.
func TestHealthAnalyticsKeepReadFailureOutOfAnswer(t *testing.T) {
	h := &Handler{DB: &database.DB{Pool: testdb.Open(t)}}
	// An account without a profile: the readers cannot tell its day.
	id := uuid.NewString()
	for name, get := range map[string]http.HandlerFunc{"hrv": h.GetHRV, "hrv/correlation": h.GetHRVCorrelation,
		"hrv/today": h.GetHRVToday, "sleep": h.GetSleep, "weight": h.GetWeight, "health-metrics": h.GetHealthMetrics} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/"+name, nil)
		rec := httptest.NewRecorder()
		get(rec, req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, id)))
		body := rec.Body.String()
		if rec.Code != http.StatusInternalServerError || !strings.Contains(body, "failed to read health values") || strings.Contains(body, "profile") {
			t.Errorf("%s: %d %s, want a failure without its cause", name, rec.Code, body)
		}
	}
}
