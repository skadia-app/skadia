package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// The archive of an account export is sent from a file, so net/http adds
// Last-Modified. The answer says that it must not be stored.
func TestDataExportDownloadIsNotStored(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const body = "synthetic export archive"
	file, err := os.CreateTemp("", "skadia-export-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(file.Name()) })
	if _, err := file.WriteString(body); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	metadata, err := json.Marshal(map[string]string{"file_path": file.Name()})
	if err != nil {
		t.Fatal(err)
	}
	userID, jobID := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		 VALUES ($1, 'gdpr_export', $2, 'completed', NOW(), NOW(), $3::jsonb)`,
		jobID, userID, string(metadata)); err != nil {
		t.Fatalf("insert background job: %v", err)
	}
	h := &Handler{DB: &database.DB{Pool: pool}, shutdownCtx: ctx}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/data-export/"+jobID+"/download", nil)
	req = withJob(req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)), jobID)
	rr := httptest.NewRecorder()
	h.DataExportDownload(rr, req)

	if rr.Code != http.StatusOK || rr.Body.String() != body {
		t.Fatalf("status = %d, body = %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Errorf("Cache-Control = %q, want one no-store", got)
	}
}
