package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestUploadMediaAutoAssignUsesActivityPhotoDedupPipeline(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	activityA := insertMinimalActivity(t, db, userID)
	activityB, duringB := insertActivityWithPhotoTime(t, db, userID, 100*24*time.Hour)
	setHandlerPhotoPhashThreshold(t, pool, userID, 8)

	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{
		DB:            db,
		ShadowFS:      fs,
		ImportService: importer.NewService(db, fs, nil),
	}

	first := jpegPatternTestImage(t, 48, 48, 95)
	created, err := h.ImportService.ProcessPhoto(context.Background(), userID, activityA, first, importer.PhotoMetadata{
		OriginalFilename: "activity-a.jpg",
		ContentType:      "image/jpeg",
	})
	if err != nil {
		t.Fatalf("ProcessPhoto created: %v", err)
	}
	if created.Status != "created" {
		t.Fatalf("first ProcessPhoto status = %q, want created", created.Status)
	}

	second := exiftest.JPEG(t, jpegPatternTestImage(t, 48, 48, 80), duringB)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))

	result := h.processMediaImage(req, userID, "activity-b.jpg", "image/jpeg", second)

	if result.Status != "duplicate" || *result.ActivityID != activityA {
		t.Fatalf("upload during %s = %+v, want a duplicate of the photo on %s", activityB, result, activityA)
	}
	if got := handlerActiveMediaCount(t, pool, userID); got != 1 {
		t.Fatalf("active media user_files after auto-assign duplicate = %d, want 1", got)
	}
	if got := handlerActivityPhotoRowCount(t, pool, userID); got != 1 {
		t.Fatalf("activity_photos rows after auto-assign duplicate = %d, want 1", got)
	}
}

func TestUploadedPhotoWithoutCaptureTimeCanBeAssigned(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	activityID := insertMinimalActivity(t, db, userID)
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs, ImportService: importer.NewService(db, fs, nil)}

	upload := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil)
	queued := h.processMediaImage(upload, userID, "no-time.jpg", "image/jpeg", jpegPatternTestImage(t, 48, 48, 95))
	if queued.QueueID == nil || *queued.QueueType != "image_no_exif" {
		t.Fatalf("upload = %+v, want a queued photo without capture time", queued)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/import-queue/"+*queued.QueueID+"/assign", strings.NewReader(`{"activity_id":"`+activityID+`"}`))
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", *queued.QueueID)
	ctx := context.WithValue(withUserAndAdmin(req.Context(), userID, false), chi.RouteCtxKey, routeCtx)
	rec := httptest.NewRecorder()
	h.AssignImportQueueItem(rec, req.WithContext(ctx))
	if rec.Code != http.StatusCreated {
		t.Fatalf("assign = %d %s, want 201", rec.Code, rec.Body)
	}
	photos, err := db.ListActivityPhotos(t.Context(), activityID, userID)
	if err != nil || len(photos) != 1 {
		t.Fatalf("photos of the activity = %d, error %v, want 1", len(photos), err)
	}
	if item, err := db.GetImportQueueItem(t.Context(), *queued.QueueID, userID); err != nil || item.Status != "resolved" {
		t.Fatalf("queue item = %+v, error %v, want resolved", item, err)
	}
}

func TestUploadMediaAutoAssignSkipsWhenActivityPhotoLimitReached(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	activityID, during := insertActivityWithPhotoTime(t, db, userID, 0)
	store := settings.NewStoreForTest(map[string]string{"limits.max_activity_photos_per_activity": "1"})
	fs := newActivityPhotoStorageTestFS(t, pool)
	svc := importer.NewService(db, fs, nil)
	svc.ActivityPhotoCreateGuard = NewActivityPhotoCreateGuard(db, store)
	h := &Handler{
		DB:            db,
		ShadowFS:      fs,
		ImportService: svc,
		Settings:      store,
	}

	hash := "existing-limit-row"
	actID := activityID
	if _, err := db.InsertActivityPhoto(context.Background(), model.ActivityPhoto{
		UserID:           userID,
		ActivityID:       &actID,
		OriginalFilename: "existing.jpg",
		ContentType:      "image/jpeg",
		FileSizeBytes:    1,
		FileHash:         &hash,
	}); err != nil {
		t.Fatalf("insert existing activity photo: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	result := h.processMediaImage(req, userID, "new.jpg", "image/jpeg", exiftest.JPEG(t, jpegPatternTestImage(t, 48, 48, 90), during))

	if result.Status != "skipped_limit_reached" || *result.ActivityID != activityID {
		t.Fatalf("upload = %+v, want skipped_limit_reached for %s", result, activityID)
	}
	if result.ErrorCode == nil || *result.ErrorCode != codeActivityPhotoLimitReached {
		t.Fatalf("upload error_code = %v, want %q", result.ErrorCode, codeActivityPhotoLimitReached)
	}
	if got := handlerActivityPhotoRowCount(t, pool, userID); got != 1 {
		t.Fatalf("activity photo rows after skipped media upload = %d, want 1", got)
	}
}

func TestUploadMediaAutoAssignReportsStorageQuotaExceededStatus(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	_, during := insertActivityWithPhotoTime(t, db, userID, 0)
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, "", "", "")
	h := &Handler{
		DB:            db,
		ShadowFS:      fs,
		ImportService: importer.NewService(db, fs, nil),
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	result := h.processMediaImage(req, userID, "quota.jpg", "image/jpeg", exiftest.JPEG(t, jpegPatternTestImage(t, 48, 48, 90), during))

	if result.Status != "storage_quota_exceeded" {
		t.Fatalf("upload status = %q, want storage_quota_exceeded", result.Status)
	}
	if result.ErrorCode == nil || *result.ErrorCode != codeStorageQuotaExceeded {
		t.Fatalf("upload error_code = %v, want %q", result.ErrorCode, codeStorageQuotaExceeded)
	}
}

func TestUploadMediaUsesConfiguredUploadLimit(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	h := &Handler{
		DB:       db,
		ShadowFS: newActivityPhotoStorageTestFS(t, pool),
		Settings: settings.NewStoreForTest(map[string]string{
			"limits.max_upload_bytes": "128",
		}),
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("files", "too-large.jpg")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(bytes.Repeat([]byte("x"), 512)); err != nil {
		t.Fatalf("write upload body: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rr := httptest.NewRecorder()

	h.UploadMedia(rr, req)

	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("UploadMedia status = %d, want %d; body=%s", rr.Code, http.StatusRequestEntityTooLarge, rr.Body.String())
	}
}

func TestQueueMediaFileRollbackIgnoresRequestCancellation(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	ctx, cancel := context.WithCancel(context.Background())
	fs := &cancelAfterPutShadowFS{cancel: cancel}
	h := &Handler{DB: db, ShadowFS: fs}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil)
	req = req.WithContext(withUserAndAdmin(ctx, userID, false))

	result := h.queueMediaFile(req, userID, "rollback.pdf", "application/pdf", []byte("file bytes"), "pdf_untyped")
	if result.Status != "error" {
		t.Fatalf("queueMediaFile status = %q, want error", result.Status)
	}
	if fs.deleteCalls != 1 {
		t.Fatalf("rollback delete calls = %d, want 1", fs.deleteCalls)
	}
	if fs.deleteSawCanceledContext {
		t.Fatal("rollback delete used canceled request context")
	}
}

type cancelAfterPutShadowFS struct {
	cancel                   context.CancelFunc
	deleteCalls              int
	deleteSawCanceledContext bool
}

func (fs *cancelAfterPutShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	fs.cancel()
	return shadowfs.FileRecord{ID: "queued-file-id", UserID: entry.UserID}, nil
}

func (fs *cancelAfterPutShadowFS) Get(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) Delete(ctx context.Context, userID, fileID string) error {
	fs.deleteCalls++
	if ctx.Err() != nil {
		fs.deleteSawCanceledContext = true
	}
	return nil
}

func (fs *cancelAfterPutShadowFS) CheckFile(context.Context, string, string, int64) (shadowfs.FileState, error) {
	return shadowfs.FileMissing, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) DeleteAllForUser(context.Context, string) error {
	return errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) List(context.Context, string, *string) ([]shadowfs.FileRecord, error) {
	return nil, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) StreamExportFiles(context.Context, string, shadowfs.ExportFileSink) ([]string, error) {
	return nil, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) StreamToZip(context.Context, string, *zip.Writer) ([]string, error) {
	return nil, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) Resolve(context.Context, string, string) (shadowfs.ResolvedFile, error) {
	return shadowfs.ResolvedFile{}, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) DiskUsage(context.Context, string) (int64, error) {
	return 0, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) Archive(context.Context, string, string, string) error {
	return errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) PutCompanion(context.Context, string, string, string, []byte) error {
	return errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) GetCompanion(context.Context, string, string, string) ([]byte, error) {
	return nil, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) DeleteCompanions(context.Context, string, string) error {
	return errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) PutCompanionAt(context.Context, string, []byte) error {
	return errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) GetCompanionAt(context.Context, string) ([]byte, error) {
	return nil, errors.New("not implemented")
}

func (fs *cancelAfterPutShadowFS) DeleteCompanionAt(context.Context, string) error {
	return errors.New("not implemented")
}

// insertActivityWithPhotoTime adds an activity of half an hour and returns what
// a camera writes to a photo taken during it.
func insertActivityWithPhotoTime(t *testing.T, db *database.DB, userID string, ago time.Duration) (string, exiftest.Tags) {
	t.Helper()
	start := time.Now().UTC().Truncate(time.Second).Add(-ago)
	activity, err := db.InsertActivity(t.Context(), userID, &model.ActivityData{
		SportType: "cycling", StartedAt: start, EndedAt: start.Add(30 * time.Minute), FileHash: uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return activity.ID, exiftest.Tags{Original: start.Add(10 * time.Minute).Format("2006:01:02 15:04:05"), OriginalOffset: "+00:00"}
}

func setHandlerPhotoPhashThreshold(t *testing.T, pool *pgxpool.Pool, userID string, threshold int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO user_enrichment_settings (user_id, phash_threshold_bits)
		VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET phash_threshold_bits = EXCLUDED.phash_threshold_bits`,
		userID, threshold,
	); err != nil {
		t.Fatalf("set phash threshold: %v", err)
	}
}

func handlerActiveMediaCount(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM user_files
		WHERE user_id = $1 AND file_type = 'media' AND status = 'active'`,
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count active media: %v", err)
	}
	return count
}

func handlerActivityPhotoRowCount(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM activity_photos
		WHERE user_id = $1`,
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count activity_photos: %v", err)
	}
	return count
}
