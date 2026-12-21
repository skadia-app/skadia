package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEnrichmentStatusAccountHTTPContract(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := effectiveRequestUser(t, fixture), effectiveRequestUser(t, fixture)
	own, foreign := effectiveRequestActivity(t, fixture, a), effectiveRequestActivity(t, fixture, b)
	effectiveRequestExec(t, fixture, "UPDATE activities SET enrichment_status = 'processing' WHERE id = $1", own)
	effectiveRequestExec(t, fixture, `INSERT INTO enrichment_errors
  (activity_id, module, error_message) VALUES ($1,'summits','synthetic owner error'),($2,'summits','synthetic foreign error')`, own, foreign)

	h := &Handler{DB: &database.DB{Pool: fixture}}
	router := chi.NewRouter()
	router.Get("/api/v1/activities/{id}/enrichment-status", h.GetEnrichmentStatus)
	get := func(t *testing.T, account, id string) *httptest.ResponseRecorder {
		t.Helper()
		ctx := t.Context()
		if account != "" {
			ctx = context.WithValue(ctx, middleware.UserIDKey, account)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/enrichment-status", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct {
		name, account, id, detail string
		status                    int
	}{
		{"unauthenticated", "", own, "no user ID in context", http.StatusUnauthorized},
		{"foreign", a, foreign, "activity not found", http.StatusNotFound},
		{"unknown", a, uuid.NewString(), "activity not found", http.StatusNotFound},
		{"malformed", a, "not-a-uuid", "activity not found", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(t, tc.account, tc.id)
			effectiveRequestProblem(t, rec, tc.status, tc.detail)
			if strings.Contains(rec.Body.String(), "synthetic foreign error") {
				t.Fatal("child data returned in an error response")
			}
		})
	}

	t.Run("owner-modules", func(t *testing.T) {
		rec := get(t, a, own)
		var body struct {
			Status  string                         `json:"enrichment_status"`
			Modules []model.EnrichmentModuleStatus `json:"modules"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Status != "processing" ||
			strings.Contains(rec.Body.String(), "synthetic foreign error") {
			t.Fatalf("unexpected owner response: HTTP %d, %s", rec.Code, rec.Body)
		}
		byName := make(map[string]model.EnrichmentModuleStatus, len(body.Modules))
		for _, module := range body.Modules {
			byName[module.Name] = module
		}
		if m := byName["summits"]; m.Status != "error" || m.Error != "synthetic owner error" || m.Count != 0 {
			t.Fatalf("unexpected summit status: %+v", m)
		}
		if byName["embeddings"].Status != "pending" || byName["surfaces"].Status != "no_data" {
			t.Fatalf("expected ML-only pending and Go-native no_data: %s", rec.Body)
		}
	})
}
