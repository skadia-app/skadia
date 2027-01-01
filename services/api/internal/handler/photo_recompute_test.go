package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func TestRecomputePhotoPreviewsReplacesExistingOnes(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	activityID := insertMinimalActivity(t, &database.DB{Pool: pool}, userID)
	app, accounts := strict.Open(t)
	db, fs := &database.DB{Pool: app, Accounts: accounts}, newActivityPhotoStorageTestFS(t, app)
	h := &Handler{DB: db, ShadowFS: fs, ImportService: importer.NewService(db, fs, nil)}

	photo, err := h.ImportService.ProcessPhoto(dbaccount.As(t.Context(), userID), userID, activityID, jpegPatternTestImage(t, 2600, 1300, 85),
		importer.PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	preview := func() (id string) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `SELECT id::text FROM user_files
			WHERE parent_type = 'photo' AND parent_id = $1 AND file_type = 'preview' AND status = 'active'`, photo.PhotoID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	var jobID string
	recompute := func() string {
		t.Helper()
		ctx := dbaccount.Authenticated(withUserAndAdmin(t.Context(), userID, true), userID, true, true)
		rr := httptest.NewRecorder()
		h.RecomputePhotoPreviews(rr, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil))
		var job struct {
			ID string `json:"job_id"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &job); err != nil || rr.Code != http.StatusAccepted {
			t.Fatalf("status = %d, %v; body=%s", rr.Code, err, rr.Body.String())
		}
		jobID = job.ID
		return waitForJobEnd(t, pool, jobID)
	}

	before := preview()
	if status := recompute(); status != "completed" {
		t.Fatalf("job = %s, want completed", status)
	}
	renewed := preview()
	if renewed == before {
		t.Fatal("the existing preview was kept")
	}

	// The job must not hide that a photo could not be read.
	if _, err := pool.Exec(t.Context(), `UPDATE user_files SET storage_path = storage_path || '.gone'
		WHERE id = (SELECT file_id FROM activity_photos WHERE id = $1)`, photo.PhotoID); err != nil {
		t.Fatal(err)
	}
	if status := recompute(); status != "failed" {
		t.Fatalf("job with a missing original = %s, want failed", status)
	}
	var reason string
	if err := pool.QueryRow(t.Context(), `SELECT error FROM background_jobs WHERE id = $1`, jobID).Scan(&reason); err != nil || reason != "1 of 1 photos failed" {
		t.Fatalf("reason = %q, %v", reason, err)
	}
	if preview() != renewed {
		t.Fatal("a failed renewal changed the preview")
	}
}
