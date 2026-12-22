package handler

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStravaScanRejectsAnUnsupportedLanguage(t *testing.T) {
	const french = "ID de l'activité,Date de l'activité,Type d'activité\n1,1 mai 2025 à 07:30:00,Course\n"
	uploads := t.TempDir()
	t.Setenv("TMPDIR", uploads)
	export := t.TempDir()
	if err := os.WriteFile(filepath.Join(export, "activities.csv"), []byte(french), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &Handler{Config: &HandlerConfig{ImportAllowedDirs: []string{export}}}
	const user = "11111111-1111-4111-8111-111111111111"

	assertRejected := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		var problem struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusUnprocessableEntity || problem.Code != "import_unsupported_language" || problem.Detail != "unsupported export language" {
			t.Fatalf("status=%d problem=%+v", rec.Code, problem)
		}
	}

	t.Run("directory", func(t *testing.T) {
		assertRejected(t, postJSONAsUser(h.ScanStravaExport, "/api/v1/import/strava/scan", user, map[string]any{"source_path": export}))
	})
	t.Run("upload", func(t *testing.T) {
		var archive bytes.Buffer
		zw := zip.NewWriter(&archive)
		entry, err := zw.Create("activities.csv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(french)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		body, contentType := buildUploadMultipart(t, archive.Bytes())
		req := httptest.NewRequest(http.MethodPost, "/api/v1/import/strava/upload-zip-scan", body)
		req.Header.Set("Content-Type", contentType)
		req = req.WithContext(withUserAndAdmin(req.Context(), user, false))
		rec := httptest.NewRecorder()
		h.UploadStravaZIPScan(rec, req)
		assertRejected(t, rec)

		left, err := os.ReadDir(uploads)
		if err != nil || len(left) != 0 {
			t.Fatalf("rejected upload left %d entries behind: %v", len(left), err)
		}
	})
}
