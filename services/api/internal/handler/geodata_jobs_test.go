package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// A running geodata job of another type occupies the cluster-wide slot:
// handler-started geodata jobs answer 409 and insert no row.
func TestGeodataHandlersAnswerConflictWhileSlotBusy(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})
	name := "blocking update"
	if _, err := db.InsertBackgroundJob(context.Background(), userID, "osm_update", nil, &name, 0); err != nil {
		t.Fatalf("insert blocking job: %v", err)
	}
	h := &Handler{DB: db, Config: &HandlerConfig{DeploymentProfile: "full", DEMDataDir: t.TempDir(), OSMDataDir: t.TempDir()}}

	// The segment build needs an area with a source file on disk.
	areaID := "geodata-slot-" + uuid.NewString()[:8]
	if err := geodata.InsertAreaRow(context.Background(), pool, segmentTestArea(areaID, "Slot test", areaID)); err != nil {
		t.Fatalf("insert area: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM geo_areas WHERE id = $1`, areaID)
	})
	if err := os.WriteFile(filepath.Join(h.Config.OSMDataDir, areaID+geodata.SourceFileSuffix), []byte("pbf"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		jobType string
		req     *http.Request
		call    func(http.ResponseWriter, *http.Request)
	}{
		{"segment build", "brouter_segment_build", httptest.NewRequest(http.MethodPost, "/api/v1/admin/routing/build-brouter-segments",
			strings.NewReader(`{"regions":["`+areaID+`"]}`)), h.BuildBRouterSegments},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req.WithContext(context.WithValue(tc.req.Context(), middleware.UserIDKey, userID))
			rec := httptest.NewRecorder()
			tc.call(rec, req)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body["status_code"] != "already_running" || body["error_code"] != "admin.jobs.already_running" {
				t.Fatalf("body = %v, want already_running codes", body)
			}
			var n int
			if err := pool.QueryRow(context.Background(),
				`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`, userID, tc.jobType).Scan(&n); err != nil {
				t.Fatalf("count jobs: %v", err)
			}
			if n != 0 {
				t.Fatalf("%d %s rows inserted while the slot was busy", n, tc.jobType)
			}
		})
	}
}
