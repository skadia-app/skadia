package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type healthImportFailureFS struct {
	shadowfs.ShadowFS
	err error
}

func (fs healthImportFailureFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, fs.err
}

func TestHealthImportStorageQuotaResponse(t *testing.T) {
	data, err := os.ReadFile("../garmin/testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		err   error
		quota bool
	}{
		{"quota", shadowfs.ErrQuotaExceeded, true},
		{"wrapped quota", fmt.Errorf("store health file: %w", shadowfs.ErrQuotaExceeded), true},
		{"non-quota error with same message", errors.New(shadowfs.ErrQuotaExceeded.Error()), false},
	} {
		for _, source := range []string{"upload", "url"} {
			t.Run(tc.name+"/"+source, func(t *testing.T) {
				f := newEditWindowFixture(t)
				f.h.ShadowFS = healthImportFailureFS{err: tc.err}
				rec := httptest.NewRecorder()
				status, code := http.StatusUnprocessableEntity, ""
				if source == "upload" {
					var body bytes.Buffer
					form := multipart.NewWriter(&body)
					part, err := form.CreateFormFile("file", "monitoring.fit")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := part.Write(data); err != nil {
						t.Fatal(err)
					}
					if err := form.Close(); err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/upload", &body)
					req.Header.Set("Content-Type", form.FormDataContentType())
					req = req.WithContext(withUserAndAdmin(req.Context(), f.userID, false))
					f.h.Upload(rec, req)
				} else {
					// Exercise the URL import after download, without an external HTTP service.
					result, importErr := f.h.importFileBytes(t.Context(), f.userID, data, "monitoring.fit")
					if result != nil || importErr == nil {
						t.Fatalf("result=%+v error=%v", result, importErr)
					}
					writeImportFileError(rec, httptest.NewRequest(http.MethodPost, "/api/v1/import/from-url", nil), importErr)
					status = http.StatusInternalServerError
				}
				if tc.quota {
					status, code = http.StatusInsufficientStorage, "storage_quota_exceeded"
				}
				assertHealthImportProblem(t, rec, status, code)
				var importStatus string
				if err := f.pool.QueryRow(t.Context(), `SELECT status FROM import_log WHERE user_id=$1 AND source_platform=$2`, f.userID, source).Scan(&importStatus); err != nil || importStatus != "error" {
					t.Fatalf("import status=%q error=%v", importStatus, err)
				}
			})
		}
	}
}

func TestImportFileErrorPreservesNonQuotaResponses(t *testing.T) {
	for _, tc := range []struct {
		kind   importErrKind
		status int
	}{
		{importErrBadFormat, http.StatusBadRequest},
		{importErrParse, http.StatusUnprocessableEntity},
		{importErrStorage, http.StatusInternalServerError},
		{importErrGeneral, http.StatusInternalServerError},
	} {
		t.Run(fmt.Sprint(tc.kind), func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeImportFileError(rec, httptest.NewRequest(http.MethodPost, "/api/v1/import/from-url", nil), &importError{tc.kind, "invalid format"})
			assertHealthImportProblem(t, rec, tc.status, "")
		})
	}
}

func TestUploadMalformedFileRemainsUnprocessable(t *testing.T) {
	f := newEditWindowFixture(t)
	rec := httptest.NewRecorder()
	f.h.processUploadBytes(rec, httptest.NewRequest(http.MethodPost, "/api/v1/activities/upload", nil), f.userID, "malformed.gpx", []byte("<gpx"), 52428800)
	assertHealthImportProblem(t, rec, http.StatusUnprocessableEntity, "")
}

func assertHealthImportProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var problem struct {
		Status int
		Code   string
		Detail string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if rec.Code != status || problem.Status != status || problem.Code != code || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if code == "storage_quota_exceeded" && problem.Detail != "storage quota exceeded" {
		t.Fatalf("quota detail=%q", problem.Detail)
	}
}
