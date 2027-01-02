package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestBackfillMetaSkipsClaimedFiles(t *testing.T) {
	cfg := fusionTestPool(t).Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Both backfills scan all accounts. Keep the candidate set local to this test.
	if _, err := pool.Exec(t.Context(), `CREATE TEMP TABLE users AS SELECT gen_random_uuid() id, now() purge_started_at;
 CREATE TEMP TABLE user_files (LIKE public.user_files INCLUDING ALL);
 INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 SELECT id,'local',kind,kind,'sample','application/octet-stream',1 FROM users CROSS JOIN unnest(ARRAY['activity','media']) kind;
 CREATE TEMP VIEW activities AS SELECT id file_id, gen_random_uuid() id, now() started_at FROM user_files WHERE file_type='activity';
 CREATE TEMP VIEW activity_photos AS SELECT gen_random_uuid() id, id file_id, 0.0 lat, 0.0 lng, now() taken_at, 'manual' location_source FROM user_files WHERE file_type='media';
 CREATE TEMP TABLE background_jobs (LIKE public.background_jobs INCLUDING ALL)`); err != nil {
		t.Fatal(err)
	}
	h := newTestHandler(t, pool)
	h.ShadowFS = &shadowfs.UnifiedShadowFS{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/storage/backfill-meta", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-4000-8000-000000000123"))
	w := httptest.NewRecorder()
	h.BackfillMetaSidecars(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":0`) {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

// Use an isolated registry so the global selection and its totals are exact.
func TestStorageWorkAccounts(t *testing.T) {
	admin, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString()
	var activity string
	pool, sw := strict.OpenFresh(t, func(ctx context.Context, setup *pgxpool.Pool) error {
		if err := migrate.Run(ctx, setup); err != nil {
			return err
		}
		for _, id := range []string{admin, first, second} {
			if _, err := setup.Exec(ctx, "INSERT INTO users (id,username,email,is_admin,registration_source) VALUES ($1,$2,$3,$4,'test')", id, "user"+id[:8], id+"@example.invalid", id == admin); err != nil {
				return err
			}
		}
		activity = insertTestActivityAt(t, setup, first, time.Now())
		return nil
	})
	base := t.TempDir()
	local := shadowfs.NewLocalBackend(base)
	h := &Handler{
		DB:       &database.DB{Pool: pool, Accounts: sw},
		ShadowFS: shadowfs.NewUnifiedShadowFS(pool, local, nil, "local", base, shadowfs.NewSchemaRenderer(), nil, 0, "", "", ""),
		Config:   &HandlerConfig{StorageBackend: "local", LibraryBasePath: base, LocalBE: local},
	}
	h.ImportService = importer.NewService(h.DB, h.ShadowFS, nil)
	jobs := dbaccount.System(t.Context(), dbaccount.Jobs)
	start := func(handler http.HandlerFunc, wantStatus int, total int64) {
		t.Helper()
		ctx := context.WithValue(t.Context(), middleware.UserIDKey, admin)
		req := httptest.NewRequestWithContext(dbaccount.Authenticated(ctx, admin, true, true), "POST", "/", nil)
		rec := httptest.NewRecorder()
		handler(rec, req)
		var result struct {
			ID string `json:"job_id"`
		}
		if rec.Code != wantStatus || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.ID == "" {
			t.Fatal(rec.Code, rec.Body.String())
		}
		status := waitForJobEnd(t, pool, result.ID)
		var done, selected int64
		if err := pool.QueryRow(jobs, "SELECT progress_current,progress_total FROM background_jobs WHERE id=$1", result.ID).Scan(&done, &selected); err != nil || status != "completed" || done != total || selected != total {
			t.Fatal(status, done, selected, err)
		}
	}
	account := dbaccount.As(t.Context(), first)
	rec, err := h.ShadowFS.Put(account, shadowfs.FileEntry{
		UserID: first, FileType: "activity", FileName: "run.fit",
		ContentType: "application/octet-stream", SizeBytes: 3, ParentType: new("activity"), ParentID: &activity,
	}, strings.NewReader("run"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(account, "UPDATE activities SET file_id=$1 WHERE id=$2", rec.ID, activity); err != nil {
		t.Fatal(err)
	}
	owner := dbaccount.As(t.Context(), second)
	photoID := uuid.NewString()
	data := jpegPatternTestImage(t, 256, 256, 85)
	media, err := h.ShadowFS.Put(owner, shadowfs.FileEntry{
		UserID: second, FileType: "media", FileName: "photo.jpg",
		ContentType: "image/jpeg", SizeBytes: int64(len(data)), ParentType: new("activity"), ParentID: new(uuid.NewString()),
	}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(owner, `INSERT INTO activity_photos(id,user_id,file_id,original_filename,content_type,file_size_bytes,lat,lng,location_source)
 VALUES($1,$2,$3,'photo.jpg','image/jpeg',$4,1,2,'manual')`, photoID, second, media.ID, len(data)); err != nil {
		t.Fatal(err)
	}
	// Reject an incomplete coordinate pair before registering any work.
	if _, err := pool.Exec(owner, "UPDATE activity_photos SET lng=NULL WHERE id=$1", photoID); err != nil {
		t.Fatal(err)
	}
	request := context.WithValue(t.Context(), middleware.UserIDKey, admin)
	rejected := httptest.NewRecorder()
	h.BackfillMetaSidecars(rejected, httptest.NewRequestWithContext(dbaccount.Authenticated(request, admin, true, true), "POST", "/", nil))
	if rejected.Code != http.StatusInternalServerError || !strings.Contains(rejected.Body.String(), "scan photo row failed") {
		t.Fatal(rejected.Code, rejected.Body.String())
	}
	if _, err := pool.Exec(owner, "UPDATE activity_photos SET lng=2 WHERE id=$1", photoID); err != nil {
		t.Fatal(err)
	}
	start(h.BackfillMetaSidecars, http.StatusAccepted, 2)
	start(h.BackfillThumbnails, http.StatusAccepted, 1)
	start(h.StartReconciliation, http.StatusOK, shadowfs.ReconcileChecks)
	if _, err := h.ShadowFS.GetCompanion(account, first, rec.ID, ".meta"); err != nil {
		t.Fatal(err)
	}
	if content, err := h.ShadowFS.GetCompanion(owner, second, media.ID, ".meta"); err != nil || !bytes.Contains(content, []byte(`"location_source":"manual"`)) {
		t.Fatal(err, string(content))
	}
	if rows, err := h.DB.PhotosWithoutThumb(t.Context()); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}

	// Later work still runs after an individual failure. A stopped run never writes.
	rows := []database.FileBackfillRow{{UserID: first}, {UserID: second}, {UserID: admin}}
	for _, stop := range []bool{false, true} {
		id, err := h.DB.InsertBackgroundJob(jobs, admin, "meta_backfill", nil, nil, 3)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if stop {
			cancel()
		}
		h.runFileBackfill(ctx, id, 5, filePhase{rows, func(ctx context.Context, row database.FileBackfillRow) error {
			if stop {
				t.Error("started after cancellation")
			}
			if actual, ok := dbaccount.Viewer(ctx); !ok || actual != row.UserID {
				t.Error(actual, row.UserID)
			}
			if row.UserID == second {
				return errors.New("middle")
			}
			return nil
		}})
		cancel()
		job, err := h.DB.GetBackgroundJobByType(jobs, admin, "meta_backfill", id)
		if err != nil || job == nil || job.Status != "failed" || job.Error == nil {
			t.Fatal(job, err)
		}
		if stop && (*job.Error != "cancelled" || job.ProgressCurrent != 0) || !stop && (*job.Error != "middle" || job.ProgressCurrent != 3) {
			t.Fatal(*job.Error, job.ProgressCurrent)
		}
	}
}
