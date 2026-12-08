package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A running geodata job of another type occupies the cluster-wide slot: a
// handler-started geodata job (enrichment retry, elevation import) inserts
// no row and answers 409.
func TestGeodataJobsAnswerConflictWhileSlotBusy(t *testing.T) {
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
	h := &Handler{DB: db}

	for _, jobType := range []string{"osm_enrichment", "dem_import"} {
		t.Run(jobType, func(t *testing.T) {
			jobName := "slot test"
			jobID, busy, err := h.insertGeodataJob(context.Background(), userID, jobType, nil, &jobName, 1)
			if err != nil {
				t.Fatalf("insert: %v", err)
			}
			if !busy || jobID != "" {
				t.Fatalf("busy = %v, job = %q; want busy without a job", busy, jobID)
			}
			rec := httptest.NewRecorder()
			writeGeodataBusy(rec, jobType)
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
				`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`, userID, jobType).Scan(&n); err != nil {
				t.Fatalf("count jobs: %v", err)
			}
			if n != 0 {
				t.Fatalf("%d %s rows inserted while the slot was busy", n, jobType)
			}
		})
	}
}
