package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func TestCoreBlocksLiftImportBeforeDBWork(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}, DB: &database.DB{Pool: nil}}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/segments/import-lifts", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), "00000000-0000-0000-0000-000000000004", false))
	rec := httptest.NewRecorder()
	h.ImportLiftsFromOSM(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "feature_unavailable") {
		t.Fatalf("answer = %d %s, want 503 feature_unavailable", rec.Code, rec.Body.String())
	}
}

// Matching needs only the recording and the course of the segment, so both
// requests work in every profile and before any map data is imported.
func TestRecomputeAndPublishSegmentWithoutMapData_DB(t *testing.T) {
	for _, profile := range []string{"full", "core"} {
		t.Run(profile, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			e.h.Config = &HandlerConfig{DeploymentProfile: profile}
			capabilities.InvalidateCache()
			t.Cleanup(capabilities.InvalidateCache)
			if e.h.featureUnavailableReasonWithContext(t.Context(), capabilities.KeySurfaceEnrichment) == "" {
				t.Fatal("the test database has map data")
			}
			// The requests queue runs; the test processes them itself.
			shutdown.Shutdown(time.Millisecond)
			t.Cleanup(shutdown.Reset)
			r := chi.NewRouter()
			r.Post("/segments/{id}/recompute", e.h.RecomputeSegment)
			r.Post("/segments/{id}/publish", e.h.PublishSegment)
			if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE segments SET visibility = 'private' WHERE id = $1`, e.drawn); err != nil {
				t.Fatalf("make private: %v", err)
			}
			effortID := e.drawnEffort
			for _, action := range []string{"recompute", "publish"} {
				req := httptest.NewRequest(http.MethodPost, "/segments/"+e.drawn+"/"+action, strings.NewReader(`{"operation_id":"`+uuid.NewString()+`"}`))
				req = req.WithContext(withUserAndAdmin(req.Context(), e.userID, false))
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				if rec.Code != http.StatusAccepted {
					t.Fatalf("%s = %d %s, want 202", action, rec.Code, rec.Body.String())
				}
				e.h.processSegmentRecalculationRuns(t.Context())
				id, elapsedS := e.current(t, e.drawn)
				if id == effortID || elapsedS == 120 {
					t.Errorf("%s: effort %s with %d s, want a new one from the recording", action, id, elapsedS)
				}
				effortID = id
			}
			var visibility string
			if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT visibility FROM segments WHERE id = $1`, e.drawn).Scan(&visibility); err != nil {
				t.Fatalf("load segment: %v", err)
			}
			if visibility != "public" {
				t.Errorf("segment is %s, want public", visibility)
			}
		})
	}
}
