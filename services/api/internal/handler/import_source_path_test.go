package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func buildMinimalStravaZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("profile.csv")
	if err != nil {
		t.Fatalf("create profile.csv in zip: %v", err)
	}
	if _, err := w.Write([]byte("Athlete ID,First Name,Last Name,Sex\n10001,Test,Runner,Female\n")); err != nil {
		t.Fatalf("write profile.csv: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close strava zip: %v", err)
	}
	return buf.Bytes()
}

func buildMinimalGarminZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("DI_CONNECT/DI-Connect-User/user_profile.json")
	if err != nil {
		t.Fatalf("create user_profile.json in zip: %v", err)
	}
	if _, err := w.Write([]byte(`{"birthDate":"1990-01-01","gender":"FEMALE"}`)); err != nil {
		t.Fatalf("write user_profile.json: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close garmin zip: %v", err)
	}
	return buf.Bytes()
}

func postJSONAsUser(h http.HandlerFunc, path, userID string, payload any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func buildUploadMultipart(t *testing.T, zipBytes []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "export.zip")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(zipBytes); err != nil {
		t.Fatalf("write zip bytes: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return &body, mw.FormDataContentType()
}

func uploadZipScanAsUser(t *testing.T, fn http.HandlerFunc, path, userID string, zipBytes []byte) string {
	t.Helper()
	body, ct := buildUploadMultipart(t, zipBytes)
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", ct)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	fn(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body.String())
	}
	var resp struct {
		SourcePath string `json:"source_path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s response: %v", path, err)
	}
	if resp.SourcePath == "" {
		t.Fatalf("%s returned empty source_path", path)
	}
	t.Cleanup(func() { _ = os.RemoveAll(resp.SourcePath) })
	return resp.SourcePath
}

func waitForImportJobTerminal(t *testing.T, getFn http.HandlerFunc, routePattern, pathPrefix, userID, jobID string) map[string]any {
	t.Helper()
	r := chi.NewRouter()
	r.Get(routePattern, getFn)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest(http.MethodGet, pathPrefix+jobID, nil)
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("get job %s returned %d: %s", jobID, rec.Code, rec.Body.String())
		}
		var job map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
			t.Fatalf("decode job %s: %v", jobID, err)
		}
		if st, _ := job["status"].(string); st == "completed" || st == "failed" {
			return job
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for import job %s to reach terminal state", jobID)
	return nil
}

func waitForDirRemoved(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("temp upload directory %q was not removed after import completed", dir)
}

func assertProfileDetected(t *testing.T, body []byte) {
	t.Helper()
	var resp struct {
		Modules []importutil.DetectedModule `json:"modules"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode detect response: %v (body=%s)", err, string(body))
	}
	for _, m := range resp.Modules {
		if m.Name == "profile" {
			if !m.Available || m.ItemCount != 1 {
				t.Fatalf("profile module = %+v, want available=true item_count=1", m)
			}
			return
		}
	}
	t.Fatalf("profile module missing from detect response: %+v", resp.Modules)
}

func assertProfileScanned(t *testing.T, body []byte) {
	t.Helper()
	var resp map[string]categoryStats
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode scan response: %v (body=%s)", err, string(body))
	}
	stats, ok := resp["profile"]
	if !ok {
		t.Fatalf("profile missing from scan response: %+v", resp)
	}
	if stats.Found != 1 || stats.New != 1 {
		t.Fatalf("profile scan stats = %+v, want found=1 new=1", stats)
	}
}

func TestImportUploadDirBoundToUser(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	pool := fusionTestPool(t)
	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM garmin_import_jobs WHERE user_id IN ($1, $2)`, userA, userB)
		_, _ = pool.Exec(context.Background(), `DELETE FROM strava_import_jobs WHERE user_id IN ($1, $2)`, userA, userB)
	})

	newHandler := func() *Handler {
		return &Handler{
			Config: &HandlerConfig{
				DeploymentProfile: "full",
				StorageMode:       "s3-external",
				StorageBackend:    "s3",
			},
			DB: &database.DB{Pool: pool},
		}
	}
	h1 := newHandler()
	// Second independent Handler instance simulates another API process sharing the filesystem.
	h2 := newHandler()

	importers := []struct {
		name           string
		zipBytes       []byte
		uploadScanPath string
		uploadScanFn   http.HandlerFunc
		uploadZipPath  string
		uploadZipFn    http.HandlerFunc
		detectPath     string
		detectFn       http.HandlerFunc
		scanPath       string
		scanFn         http.HandlerFunc
		startPath      string
		startFn        http.HandlerFunc
		getJobPattern  string
		getJobPrefix   string
		getJobFn       http.HandlerFunc
		jobTable       string
	}{
		{
			name:           "garmin",
			zipBytes:       buildMinimalGarminZip(t),
			uploadScanPath: "/api/v1/import/garmin/upload-zip-scan",
			uploadScanFn:   h1.UploadGarminZIPScan,
			uploadZipPath:  "/api/v1/import/garmin/upload-zip",
			uploadZipFn:    h2.UploadGarminZIP,
			detectPath:     "/api/v1/import/garmin/detect",
			detectFn:       h2.DetectGarminModules,
			scanPath:       "/api/v1/import/garmin/scan",
			scanFn:         h2.ScanGarminExport,
			startPath:      "/api/v1/import/garmin/start",
			startFn:        h2.StartGarminImport,
			getJobPattern:  "/api/v1/import/garmin/jobs/{id}",
			getJobPrefix:   "/api/v1/import/garmin/jobs/",
			getJobFn:       h2.GetGarminImportJob,
			jobTable:       "garmin_import_jobs",
		},
		{
			name:           "strava",
			zipBytes:       buildMinimalStravaZip(t),
			uploadScanPath: "/api/v1/import/strava/upload-zip-scan",
			uploadScanFn:   h1.UploadStravaZIPScan,
			uploadZipPath:  "/api/v1/import/strava/upload-zip",
			uploadZipFn:    h2.UploadStravaZIP,
			detectPath:     "/api/v1/import/strava/detect",
			detectFn:       h2.DetectStravaModules,
			scanPath:       "/api/v1/import/strava/scan",
			scanFn:         h2.ScanStravaExport,
			startPath:      "/api/v1/import/strava/start",
			startFn:        h2.StartStravaImport,
			getJobPattern:  "/api/v1/import/strava/jobs/{id}",
			getJobPrefix:   "/api/v1/import/strava/jobs/",
			getJobFn:       h2.GetStravaImportJob,
			jobTable:       "strava_import_jobs",
		},
	}

	for _, imp := range importers {
		t.Run(imp.name, func(t *testing.T) {
			// Reset userA/userB gender before each subtest so imported data can be verified.
			if _, err := pool.Exec(context.Background(), `UPDATE users SET gender = NULL WHERE id IN ($1, $2)`, userA, userB); err != nil {
				t.Fatalf("reset gender: %v", err)
			}

			// Upload via h1, then exercise detect/scan/start via a second handler instance h2.
			dirA := uploadZipScanAsUser(t, imp.uploadScanFn, imp.uploadScanPath, userA, imp.zipBytes)

			// Another user must be rejected on detect, scan and start.
			for _, ep := range []struct {
				name    string
				path    string
				fn      http.HandlerFunc
				payload any
			}{
				{"detect", imp.detectPath, imp.detectFn, map[string]any{"source_path": dirA}},
				{"scan", imp.scanPath, imp.scanFn, map[string]any{"source_path": dirA}},
				{"start", imp.startPath, imp.startFn, map[string]any{"source_path": dirA, "modules": []string{"profile"}}},
			} {
				rec := postJSONAsUser(ep.fn, ep.path, userB, ep.payload)
				if rec.Code != http.StatusBadRequest {
					t.Errorf("userB %s on userA dir: status = %d, want 400 (body=%s)", ep.name, rec.Code, rec.Body.String())
				}
			}

			// User B must not have created a job or removed user A's directory.
			var jobsB int
			if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM `+imp.jobTable+` WHERE user_id = $1`, userB).Scan(&jobsB); err != nil {
				t.Fatalf("count userB jobs: %v", err)
			}
			if jobsB != 0 {
				t.Fatalf("userB created %d jobs on userA dir, want 0", jobsB)
			}
			if _, err := os.Stat(dirA); err != nil {
				t.Fatalf("userA temp dir was removed or damaged after userB attempt: %v", err)
			}

			// Path traversal from userB's own upload dir into userA's dir must be rejected.
			dirB := uploadZipScanAsUser(t, imp.uploadScanFn, imp.uploadScanPath, userB, imp.zipBytes)
			traversal := dirB + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(dirA)
			if rec := postJSONAsUser(imp.detectFn, imp.detectPath, userB, map[string]any{"source_path": traversal}); rec.Code != http.StatusBadRequest {
				t.Errorf("traversal detect: status = %d, want 400", rec.Code)
			}

			// Symlink pointing to userA's dir must be rejected even if placed under os.TempDir().
			symLink := filepath.Join(os.TempDir(), filepath.Base(dirB)+"-sym")
			if err := os.Symlink(dirA, symLink); err != nil {
				t.Fatalf("create symlink: %v", err)
			}
			t.Cleanup(func() { _ = os.Remove(symLink) })
			if rec := postJSONAsUser(imp.detectFn, imp.detectPath, userB, map[string]any{"source_path": symLink}); rec.Code != http.StatusBadRequest {
				t.Errorf("symlink detect: status = %d, want 400", rec.Code)
			}

			// Owner userA must succeed on detect, scan and start via second handler instance h2.
			detectRec := postJSONAsUser(imp.detectFn, imp.detectPath, userA, map[string]any{"source_path": dirA})
			if detectRec.Code != http.StatusOK {
				t.Fatalf("userA detect: status = %d, want 200 (body=%s)", detectRec.Code, detectRec.Body.String())
			}
			assertProfileDetected(t, detectRec.Body.Bytes())

			scanRec := postJSONAsUser(imp.scanFn, imp.scanPath, userA, map[string]any{"source_path": dirA})
			if scanRec.Code != http.StatusOK {
				t.Fatalf("userA scan: status = %d, want 200 (body=%s)", scanRec.Code, scanRec.Body.String())
			}
			assertProfileScanned(t, scanRec.Body.Bytes())

			startRec := postJSONAsUser(imp.startFn, imp.startPath, userA, map[string]any{"source_path": dirA, "modules": []string{"profile"}})
			if startRec.Code != http.StatusAccepted {
				t.Fatalf("userA start: status = %d, want 202 (body=%s)", startRec.Code, startRec.Body.String())
			}
			var startResp struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil || startResp.JobID == "" {
				t.Fatalf("decode start response: %v (body=%s)", err, startRec.Body.String())
			}

			job := waitForImportJobTerminal(t, imp.getJobFn, imp.getJobPattern, imp.getJobPrefix, userA, startResp.JobID)
			if job["status"] != "completed" {
				t.Fatalf("job status = %v, want completed (job=%+v)", job["status"], job)
			}
			if got, _ := job["completed_modules"].(float64); got != 1 {
				t.Fatalf("completed_modules = %v, want 1", job["completed_modules"])
			}
			if got, _ := job["total_modules"].(float64); got != 1 {
				t.Fatalf("total_modules = %v, want 1", job["total_modules"])
			}
			waitForDirRemoved(t, dirA)

			// Verify profile data actually landed on userA and NOT on userB.
			var genderA, genderB *string
			if err := pool.QueryRow(context.Background(), `SELECT gender FROM users WHERE id = $1`, userA).Scan(&genderA); err != nil {
				t.Fatalf("query userA gender: %v", err)
			}
			if err := pool.QueryRow(context.Background(), `SELECT gender FROM users WHERE id = $1`, userB).Scan(&genderB); err != nil {
				t.Fatalf("query userB gender: %v", err)
			}
			if genderA == nil || *genderA != "female" {
				t.Fatalf("userA gender = %v, want female", genderA)
			}
			if genderB != nil {
				t.Fatalf("userB gender = %v, want nil", *genderB)
			}

			// Reusing the consumed (now-missing) upload dir must fail before job creation with clear message.
			var jobsBefore int
			if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM `+imp.jobTable+` WHERE user_id = $1`, userA).Scan(&jobsBefore); err != nil {
				t.Fatalf("count jobsBefore: %v", err)
			}
			for _, ep := range []struct {
				name    string
				path    string
				fn      http.HandlerFunc
				payload any
			}{
				{"detect-vanished", imp.detectPath, imp.detectFn, map[string]any{"source_path": dirA}},
				{"scan-vanished", imp.scanPath, imp.scanFn, map[string]any{"source_path": dirA}},
				{"start-vanished", imp.startPath, imp.startFn, map[string]any{"source_path": dirA, "modules": []string{"profile"}}},
			} {
				rec := postJSONAsUser(ep.fn, ep.path, userA, ep.payload)
				if rec.Code != http.StatusBadRequest {
					t.Errorf("%s status = %d, want 400 (body=%s)", ep.name, rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), importutil.ErrUploadDirUnavailable.Error()) {
					t.Errorf("%s body = %q, want %q", ep.name, rec.Body.String(), importutil.ErrUploadDirUnavailable.Error())
				}
			}
			var jobsAfter int
			if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM `+imp.jobTable+` WHERE user_id = $1`, userA).Scan(&jobsAfter); err != nil {
				t.Fatalf("count jobsAfter: %v", err)
			}
			if jobsAfter != jobsBefore {
				t.Fatalf("vanished upload dir created a job: before=%d after=%d", jobsBefore, jobsAfter)
			}

			// Legacy-format upload dir gets the same clear message and creates no job.
			legacyDir, err := os.MkdirTemp("", importutil.TempImportDirPrefix+"legacy-*")
			if err != nil {
				t.Fatalf("MkdirTemp legacy: %v", err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(legacyDir) })
			legacyRec := postJSONAsUser(imp.startFn, imp.startPath, userA, map[string]any{"source_path": legacyDir, "modules": []string{"profile"}})
			if legacyRec.Code != http.StatusBadRequest || !strings.Contains(legacyRec.Body.String(), importutil.ErrUploadDirUnavailable.Error()) {
				t.Fatalf("legacy start: status=%d body=%s, want 400 with ErrUploadDirUnavailable", legacyRec.Code, legacyRec.Body.String())
			}

			// Direct ZIP upload start (/upload-zip) imports data, completes, and removes its temp dir.
			if _, err := pool.Exec(context.Background(), `UPDATE users SET gender = NULL WHERE id = $1`, userA); err != nil {
				t.Fatalf("reset userA gender for direct upload: %v", err)
			}
			body, ct := buildUploadMultipart(t, imp.zipBytes)
			req := httptest.NewRequest(http.MethodPost, imp.uploadZipPath, body)
			req.Header.Set("Content-Type", ct)
			req = req.WithContext(withUserAndAdmin(req.Context(), userA, false))
			rec := httptest.NewRecorder()
			imp.uploadZipFn(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("direct %s status = %d, want 202 (body=%s)", imp.uploadZipPath, rec.Code, rec.Body.String())
			}
			var directResp struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &directResp); err != nil || directResp.JobID == "" {
				t.Fatalf("decode direct upload response: %v (body=%s)", err, rec.Body.String())
			}
			directJob := waitForImportJobTerminal(t, imp.getJobFn, imp.getJobPattern, imp.getJobPrefix, userA, directResp.JobID)
			if directJob["status"] != "completed" {
				t.Fatalf("direct upload job status = %v, want completed", directJob["status"])
			}
			if directJob["source_path"] != nil || directJob["user_id"] != nil {
				t.Fatal("job exposed internal fields")
			}
			var directDir string
			if err := pool.QueryRow(t.Context(), "SELECT source_path FROM "+imp.jobTable+" WHERE id=$1 AND user_id=$2", directResp.JobID, userA).Scan(&directDir); err != nil || filepath.Dir(directDir) != importutil.ResolvedOSTempDir() || !strings.HasPrefix(filepath.Base(directDir), importutil.TempImportDirPrefix) {
				t.Fatalf("invalid upload directory: %v", err)
			}
			waitForDirRemoved(t, directDir)
			genderA = nil
			if err := pool.QueryRow(context.Background(), `SELECT gender FROM users WHERE id = $1`, userA).Scan(&genderA); err != nil {
				t.Fatalf("query userA gender after direct upload: %v", err)
			}
			if genderA == nil || *genderA != "female" {
				t.Fatalf("userA gender after direct upload = %v, want female", genderA)
			}
		})
	}
}

func TestImportAllowedDirsKeepCapabilityBehaviorAndBlockOtherUserTempDirs(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	allowedRoot := t.TempDir()
	allowedExport := filepath.Join(allowedRoot, "export-1")
	if err := os.MkdirAll(filepath.Join(allowedExport, "DI_CONNECT", "DI-Connect-User"), 0o755); err != nil {
		t.Fatalf("mkdir allowedExport: %v", err)
	}
	if err := os.WriteFile(filepath.Join(allowedExport, "DI_CONNECT", "DI-Connect-User", "user_profile.json"), []byte(`{"gender":"OTHER"}`), 0o644); err != nil {
		t.Fatalf("write allowedExport profile: %v", err)
	}

	// Prefix collision sibling of allowedRoot (e.g. <allowedRoot>-sibling).
	siblingDir := allowedRoot + "-sibling"
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatalf("mkdir siblingDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(siblingDir) })

	h := &Handler{
		Config: &HandlerConfig{
			DeploymentProfile: "full",
			StorageMode:       "local",
			StorageBackend:    "local",
			ImportAllowedDirs: []string{allowedRoot},
		},
	}

	userA := "00000000-0000-0000-0000-0000000000a1"
	userB := "00000000-0000-0000-0000-0000000000b2"

	// Configured allowed dir works as before and reports profile available.
	rec := postJSONAsUser(h.DetectGarminModules, "/api/v1/import/garmin/detect", userA, map[string]any{"source_path": allowedExport})
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed dir detect: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	assertProfileDetected(t, rec.Body.Bytes())

	// Missing directory inside allowedRoot must be rejected with 400 before work begins.
	missingAllowed := filepath.Join(allowedRoot, "does-not-exist")
	if rec := postJSONAsUser(h.DetectGarminModules, "/api/v1/import/garmin/detect", userA, map[string]any{"source_path": missingAllowed}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing allowed dir detect: status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Prefix collision outside allowedRoot must be rejected.
	if rec := postJSONAsUser(h.DetectGarminModules, "/api/v1/import/garmin/detect", userA, map[string]any{"source_path": siblingDir}); rec.Code != http.StatusBadRequest {
		t.Fatalf("prefix collision detect: status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Overlapping roots: even if ImportAllowedDirs includes os.TempDir() alongside
	// another allowed directory (so import_path_enabled is true), another user's
	// upload directory is blocked AND a directory whose name contains glob
	// metacharacters cannot match sibling uploads.
	hTmpAllowed := &Handler{
		Config: &HandlerConfig{
			DeploymentProfile: "full",
			StorageMode:       "local",
			StorageBackend:    "local",
			ImportAllowedDirs: []string{os.TempDir(), allowedRoot},
		},
	}
	// Put a Garmin gear file inside userA's upload dir so a glob-based FindFiles
	// over overlapping roots would detect "gear" if it escaped into sibling uploads.
	var gearZip bytes.Buffer
	zw := zip.NewWriter(&gearZip)
	w, err := zw.Create("DI_CONNECT/DI-Connect-Fitness/0_gear.json")
	if err != nil {
		t.Fatalf("create gear json in zip: %v", err)
	}
	if _, err := w.Write([]byte(`[{"gearDTOS":[{"uuid":"g1","gearTypeName":"Bike","customMakeModel":"Bike 1","gearStatusName":"ACTIVE"}]}]`)); err != nil {
		t.Fatalf("write gear json: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close gear zip: %v", err)
	}
	dirA := uploadZipScanAsUser(t, hTmpAllowed.UploadGarminZIPScan, "/api/v1/import/garmin/upload-zip-scan", userA, gearZip.Bytes())

	if rec := postJSONAsUser(hTmpAllowed.DetectGarminModules, "/api/v1/import/garmin/detect", userB, map[string]any{"source_path": dirA}); rec.Code != http.StatusBadRequest {
		t.Fatalf("userB detect on userA upload dir with TempDir in ImportAllowedDirs: status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// "[s]kadia-import-*" is a literal dir whose name does not start with
	// "skadia-import-", so it passes the allowlist when TempDir is allowed,
	// while as a glob it would match every sibling skadia-import-* dir if
	// FindFiles passed s.Dir through filepath.Glob.
	bracketDir := filepath.Join(importutil.ResolvedOSTempDir(), "[s]kadia-import-*")
	if err := os.MkdirAll(bracketDir, 0o755); err != nil {
		t.Fatalf("mkdir bracketDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(bracketDir) })

	for _, ep := range []struct {
		name string
		path string
		fn   http.HandlerFunc
	}{
		{"garmin", "/api/v1/import/garmin/detect", hTmpAllowed.DetectGarminModules},
		{"strava", "/api/v1/import/strava/detect", hTmpAllowed.DetectStravaModules},
	} {
		rec = postJSONAsUser(ep.fn, ep.path, userB, map[string]any{"source_path": bracketDir})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s bracketDir detect: status = %d, want 200 (body=%s)", ep.name, rec.Code, rec.Body.String())
		}
		var detectResp struct {
			Modules []importutil.DetectedModule `json:"modules"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &detectResp); err != nil {
			t.Fatalf("decode %s bracketDir detect: %v", ep.name, err)
		}
		for _, m := range detectResp.Modules {
			if m.Available {
				t.Fatalf("%s bracketDir detect saw available module %+v from sibling upload dir!", ep.name, m)
			}
		}
	}
}
