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

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/komoot"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestLeaseWorkIdentity(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		env := newResumeTestEnv(t)
		asserted := env.userID
		var reports map[string]uint64
		if conflict {
			asserted = uuid.NewString()
			reports = map[string]uint64{"conflicting work identity": 1}
		}
		pool, sw := strict.OpenProbe(t, dbaccount.Strict, reports)
		h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
		kind := database.JobTypeValueCheck
		params, err := json.Marshal(database.UserLeaseJobParams{UserID: asserted})
		if err != nil {
			t.Fatal(err)
		}
		id, ok, err := env.db.InsertLeaseJob(t.Context(), env.userID, kind, params)
		if !ok || err != nil {
			t.Fatal(err)
		}
		job, err := h.DB.ClaimUserLeaseJob(t.Context(), "worker", env.userID, []string{kind}, time.Minute)
		if err != nil || job == nil {
			t.Fatal(err)
		}
		r := newLeaseJobRunner(h)
		ran := false
		r.handlers = map[string]leaseJobRunFunc{kind: func(ctx context.Context, h *Handler, j *database.LeaseJob, worker string, ttl time.Duration) error {
			ran = true
			var actual string
			if err := pool.QueryRow(ctx, "SELECT current_setting('app.current_user_id')").Scan(&actual); err != nil || actual != env.userID {
				t.Fatalf("owner %q: %v", actual, err)
			}
			if err := h.DB.AdvanceLeaseJob(ctx, j.ID, "other", "", 0, ttl); !errors.Is(err, database.ErrLeaseLost) {
				t.Fatal(err)
			}
			return h.DB.CompleteLeaseJob(ctx, j.ID, worker, database.LeaseJobCompletion{Notify: silentLeaseJob})
		}}
		r.run(t.Context(), job, "worker")
		want := "completed"
		if conflict {
			want = "failed"
		}
		if got, _, _, _ := env.jobState(t, id); got != want || ran == conflict {
			t.Fatalf("ran=%t status=%s", ran, got)
		}
	}
}

func TestSegmentWorkIdentity(t *testing.T) {
	e := newImportedLiftEnv(t)
	id := e.queueFinishRun(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	ctx := dbaccount.System(t.Context(), dbaccount.Jobs)
	claim, err := h.DB.ClaimNextSegmentRecalculationActivity(ctx, h.DB.WorkerID(), time.Minute)
	if err != nil || claim == nil || claim.RunID != id {
		t.Fatal(claim, err)
	}
	otherPool, otherSwitch := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"conflicting work identity": 1})
	other := &Handler{DB: &database.DB{Pool: otherPool, Accounts: otherSwitch}}
	wrong := *claim
	wrong.UserID = uuid.NewString()
	if err := other.recomputeSegmentEffortsForActivityInRun(ctx, wrong); !errors.Is(err, dbaccount.ErrCrossed) {
		t.Fatal(err)
	}
	stale := *claim
	stale.ClaimToken = uuid.NewString()
	if err := h.recomputeSegmentEffortsForActivityInRun(ctx, stale); !errors.Is(err, database.ErrSegmentValidation) {
		t.Fatalf("stale claim: %v", err)
	}
	h.processSegmentRecalculationActivity(ctx, *claim)
	e.wantRun(t, "after claim", id, "completed", true)
}

func TestResumeRankWorkIdentity(t *testing.T) {
	env := newResumeTestEnv(t)
	id, _ := env.insertCountsRefreshJob(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	h.ResumeJob(tasks.LegacyJob{ID: id, UserID: env.userID, JobType: "segment_recompute"})
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		status, _, _, _ := env.jobState(t, id)
		if status == "completed" {
			return
		}
		if status != "running" || time.Since(start) > 5*time.Second {
			t.Fatal(status)
		}
	}
}

func TestStoredEventIdentities(t *testing.T) {
	e := newResumeTestEnv(t)
	activity := insertMinimalActivity(t, e.db, e.userID)
	gear := insertGroupRefreshGear(t, e.pool, e.userID)
	doc := insertStoredGearDocument(t, e.pool, newActivityPhotoStorageTestFS(t, e.pool), e.userID, gear, "application/pdf", "manual.pdf", []byte("sample"))
	var file string
	if err := e.pool.QueryRow(t.Context(), "SELECT file_id FROM gear_documents WHERE id=$1", doc).Scan(&file); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]string{"target_id": doc, "file_id": file})
	if err != nil {
		t.Fatal(err)
	}
	logID, err := e.db.InsertImportLog(t.Context(), model.ImportLogEntry{UserID: e.userID, SourcePlatform: "manual", Status: "processing", Metadata: meta, ImportType: new("document")})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []dbaccount.Mode{dbaccount.Report, dbaccount.Strict} {
		pool, sw := strict.OpenProbe(t, mode, map[string]uint64{"conflicting work identity": 3})
		h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
		other := uuid.NewString()
		service := pmc.Service{DB: h.DB}
		if err := service.RecalculateUploadedActivity(t.Context(), activity, other); !errors.Is(err, dbaccount.ErrCrossed) {
			t.Fatal(err)
		}
		for _, msg := range []documentProcessedMessage{{DocID: doc, UserID: other, FileID: file}, {DocID: doc, UserID: e.userID, FileID: uuid.NewString()}} {
			data, err := json.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.HandleDocumentProcessedMessage(t.Context(), data); !errors.Is(err, dbaccount.ErrCrossed) {
				t.Fatal(err)
			}
		}
	}
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	service := pmc.Service{DB: h.DB}
	if err := service.RecalculateUploadedActivity(t.Context(), activity, e.userID); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(documentProcessedMessage{DocID: doc, UserID: e.userID, FileID: file, Success: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"processing", "completed", "completed"} {
		var got string
		if err := e.pool.QueryRow(t.Context(), "SELECT status FROM import_log WHERE id=$1", logID).Scan(&got); err != nil || got != want {
			t.Fatal(got, err)
		}
		if err := h.HandleDocumentProcessedMessage(t.Context(), data); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLocalWorkIdentity(t *testing.T) {
	env := newResumeTestEnv(t)
	const kind = "weather_backfill"
	id, _ := env.insertRunningJob(t, kind)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	parent, cancel := context.WithCancel(dbaccount.As(t.Context(), env.userID))
	cancel()
	done := make(chan error, 1)
	h.goBackfill(parent, id, kind, env.userID, func(ctx context.Context) error {
		err := h.runWeatherBackfill(ctx, env.userID, id)
		done <- err
		return err
	})
	select {
	case err := <-done:
		if status, _, _, _ := env.jobState(t, id); err != nil || status != "completed" {
			t.Fatal(status, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("local job did not run")
	}

	id, _ = env.insertRunningJob(t, kind)
	pool, sw = strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"invalid identity": 1})
	h = &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	h.goBackfill(parent, id, kind, uuid.NewString(), func(context.Context) error {
		t.Error("crossed account ran")
		return nil
	})
	if status, _, _, _ := env.jobState(t, id); status != "failed" {
		t.Fatal(status)
	}
}

func TestRuleWorkIdentity(t *testing.T) {
	e := newResumeTestEnv(t)
	insertMinimalActivity(t, e.db, e.userID)
	rule := ruleSafetyRule(t, e.pool, e.userID, true, nil, `[{"action":"set_visibility","params":{"visibility":"private"}}]`)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	req := ruleSafetyRequest(http.MethodPost, "/apply", e.userID, rule, "")
	ctx := dbaccount.As(req.Context(), e.userID)
	w := httptest.NewRecorder()
	h.ApplySingleRule(w, req.WithContext(ctx))
	var result map[string]string
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := waitForJobEnd(t, e.pool, result["job_id"]); got != "completed" {
		t.Fatal(got)
	}
}

func TestLocationWorkRejectsCrossedAccount(t *testing.T) {
	pool, sw := strict.OpenProbe(t, dbaccount.Report, map[string]uint64{"invalid identity": 1})
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	h.backfillTagForAccount(dbaccount.As(t.Context(), uuid.NewString()), uuid.NewString(), uuid.NewString(), nil, true, nil)
}

func directJobID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var response struct {
		ID string `json:"job_id"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.ID == "" {
		t.Fatalf("job start: %d %s", rec.Code, rec.Body.String())
	}
	return response.ID
}

func TestDirectActivityWork(t *testing.T) {
	e := newResumeTestEnv(t)
	user := e.userID
	id := insertMinimalActivity(t, e.db, user)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, Config: e.h.Config}
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), user), user, false)
	for _, sport := range []string{"cycling", "multisport"} {
		if _, err := e.pool.Exec(t.Context(), "UPDATE activities SET sport_type=$1 WHERE id=$2", sport, id); err != nil {
			t.Fatal(err)
		}
		job := directJobID(t, recomputeJobRequest(h, ctx, user, id))
		if status := waitForJobEnd(t, pool, job); status != "completed" {
			t.Fatal(sport, status)
		}
	}

	admin := dbaccount.Authenticated(t.Context(), uuid.NewString(), true, true)
	rec := httptest.NewRecorder()
	h.AdminStreamDedupDryRun(rec, httptest.NewRequestWithContext(admin, "POST", "/", strings.NewReader(`{"user_id":"`+user+`","conflict_mode":"skip","limit":10}`)))
	job := directJobID(t, rec)
	t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), "DELETE FROM background_jobs WHERE id=$1", job) })
	if status := waitForJobEnd(t, pool, job); status != "completed" {
		t.Fatal(status)
	}
}

func TestDirectLiftWork(t *testing.T) {
	e := newResumeTestEnv(t)
	id := insertMinimalActivity(t, e.db, e.userID)
	candidate := insertHeuristicUnconfirmed(t, e.db, id, time.Now())
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, Config: e.h.Config}
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), e.userID), e.userID, false)
	for _, enabled := range []bool{false, true} {
		if _, err := e.db.SetLiftDetectionOverride(t.Context(), e.userID, id, &enabled, &enabled); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		h.RecalculateActivityLifts(rec, injectChiURLParam(httptest.NewRequestWithContext(ctx, "POST", "/", nil), "id", id))
		if rec.Code != http.StatusNoContent || candidateExists(t, e.db, candidate) {
			t.Fatal(rec.Code, rec.Body.String())
		}
		var job string
		if err := pool.QueryRow(ctx, "SELECT id FROM background_jobs WHERE user_id=$1 AND job_type='lift_recompute' ORDER BY started_at DESC LIMIT 1", e.userID).Scan(&job); err != nil {
			t.Fatal(err)
		}
		// The activity has no recording, so a detection cannot run.
		want := "completed"
		if enabled {
			want = "failed"
		}
		if status := waitForJobEnd(t, pool, job); status != want {
			t.Fatal(enabled, status)
		}
	}
}

func TestDirectPhotoWork(t *testing.T) {
	e := newResumeTestEnv(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, ShadowFS: newActivityPhotoStorageTestFS(t, pool)}
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), e.userID), e.userID, false)
	id := uuid.NewString()
	data := jpegPatternTestImage(t, 64, 48, 85)
	file, err := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID: e.userID, FileType: "media", FileName: "photo.jpg", ContentType: "image/jpeg",
		SizeBytes: int64(len(data)), ParentType: new("photo"), ParentID: &id,
	}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_photos(id,user_id,file_id,original_filename,content_type,file_size_bytes)
 VALUES($1,$2,$3,'photo.jpg','image/jpeg',$4)`, id, e.userID, file.ID, len(data)); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.StartPhashBackfill(rec, httptest.NewRequestWithContext(ctx, "POST", "/", nil))
	job := directJobID(t, rec)
	if status := waitForJobEnd(t, pool, job); status != "completed" {
		t.Fatal(status)
	}
	var ok bool
	err = pool.QueryRow(ctx, `SELECT phash IS NOT NULL AND width=64 AND height=48 AND progress_current=1
	FROM activity_photos,background_jobs WHERE activity_photos.id=$1 AND background_jobs.id=$2`, id, job).Scan(&ok)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
}

func TestDirectImportWork(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	e := newResumeTestEnv(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, Config: e.h.Config}
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), e.userID), e.userID, false)
	bound := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fn(w, r.WithContext(dbaccount.As(r.Context(), e.userID)))
		}
	}
	for _, tc := range []struct {
		cb                       importJobCallbacks
		upload, scan, start, get http.HandlerFunc
		data                     []byte
	}{
		{h.garminJobCallbacks(), h.UploadGarminZIP, h.UploadGarminZIPScan, h.StartGarminImport, h.GetGarminImportJob, buildMinimalGarminZip(t)},
		{h.stravaJobCallbacks(), h.UploadStravaZIP, h.UploadStravaZIPScan, h.StartStravaImport, h.GetStravaImportJob, buildMinimalStravaZip(t)},
	} {
		t.Run(tc.cb.label, func(t *testing.T) {
			check := func(id, want string) {
				t.Helper()
				row := waitForImportJobTerminal(t, bound(tc.get), "/jobs/{id}", "/jobs/", e.userID, id)
				if row["status"] != want || (want == "completed" && row["completed_modules"] != float64(1)) {
					t.Fatal(row["status"], row["completed_modules"])
				}
			}
			body, ct := buildUploadMultipart(t, tc.data)
			req := httptest.NewRequestWithContext(ctx, "POST", "/", body)
			req.Header.Set("Content-Type", ct)
			rec := httptest.NewRecorder()
			tc.upload(rec, req)
			check(directJobID(t, rec), "completed")
			dir := uploadZipScanAsUser(t, bound(tc.scan), "/", e.userID, tc.data)
			check(startAccountImport(t, bound(tc.start), tc.cb.label, e.userID, map[string]any{"source_path": dir, "modules": []string{"profile"}}), "completed")
			waitForDirRemoved(t, dir)

			dir = uploadZipScanAsUser(t, bound(tc.scan), "/", e.userID, tc.data)
			rec = httptest.NewRecorder()
			h.startImportAsync(rec, req, e.userID, dir, true, tc.cb, func(run context.Context, id string, _ importutil.DirSource) {
				tc.cb.finish(run, id, importutil.RunReport{}, context.Canceled)
			})
			check(directJobID(t, rec), "failed")
			waitForDirRemoved(t, dir)
		})
	}
}

func TestDirectKomootWork(t *testing.T) {
	e := newResumeTestEnv(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, Config: &HandlerConfig{Secrets: testSecrets}}
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), e.userID), e.userID, false)
	sealed, err := h.sealKomootPassword(e.userID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []string{"error", "success", "panic"} {
		if err := h.DB.SaveKomootCredentials(ctx, e.userID, database.KomootCredentials{Email: "probe@example.invalid", EncryptedPassword: sealed}); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		want := "failed"
		if result == "success" {
			want = "completed"
		}
		h.startKomootImport(rec, httptest.NewRequestWithContext(ctx, "POST", "/", strings.NewReader("{}")), func(run context.Context, _, _ string) (*komoot.Client, error) {
			if user, ok := dbaccount.Viewer(run); !ok || user != e.userID {
				t.Error("login lost its account")
			}
			switch result {
			case "error":
				return nil, context.Canceled
			case "panic":
				panic("login")
			}
			return &komoot.Client{}, nil
		})
		if status := waitForJobEnd(t, pool, directJobID(t, rec)); status != want {
			t.Fatal(result, status)
		}
		// The temporary credentials are removed, however the run ended.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			creds, err := h.DB.GetKomootCredentials(ctx, e.userID)
			if err != nil || time.Now().After(deadline) {
				t.Fatal(result, err)
			}
			if creds == nil {
				break
			}
		}
	}
}

func TestDirectSportConflictWorkWithoutRow(t *testing.T) {
	e := newResumeTestEnv(t)
	id := insertMinimalActivity(t, e.db, e.userID)
	busy, _ := e.insertRunningJob(t, "activity_recompute")
	if _, err := e.db.ReportSportConflict(t.Context(), e.userID, id, map[string]any{"activity_id": id, "platform_source": "garmin", "platform_sport": "running"}, nil); err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{}, 1)
	// Stop at the first read of the recording so the test needs no file.
	pool, sw := strict.Open(t, queryHook{text: "SELECT COALESCE(a.original_file_format", fail: func(string) bool {
		read <- struct{}{}
		return true
	}})
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}, Config: e.h.Config}
	ctx := withUserAndAdmin(dbaccount.As(t.Context(), e.userID), e.userID, false)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, "PATCH", "/", strings.NewReader(`{"sport_type":"running"}`))
	h.ResolveSportConflict(rec, injectChiURLParam(req, "id", id))
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body.String())
	}
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("no recording read")
	}
	if status, _, _, _ := e.jobState(t, busy); status != "running" {
		t.Fatal(status)
	}
}
