package handler

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestZIPStorageProblemClassification(t *testing.T) {
	for _, errno := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		for _, op := range []string{"mkdir", "open", "write", "close"} {
			t.Run(errno.Error()+"/"+op, func(t *testing.T) {
				err := fmt.Errorf("temporary upload storage: %w", &os.PathError{Op: op, Path: "/synthetic-upload-path", Err: errno})
				rr := httptest.NewRecorder()
				writeZIPProblem(rr, "/imports", err)
				var problem struct {
					Code   string `json:"code"`
					Detail string `json:"detail"`
				}
				if decodeErr := json.Unmarshal(rr.Body.Bytes(), &problem); decodeErr != nil {
					t.Fatal(decodeErr)
				}
				if rr.Code != http.StatusServiceUnavailable || problem.Code != "import_failed" || problem.Detail != "file access failed" {
					t.Fatalf("response = %d %s", rr.Code, rr.Body.String())
				}
				if strings.Contains(rr.Body.String(), "synthetic-upload-path") || strings.Contains(rr.Body.String(), errno.Error()) {
					t.Fatalf("response exposes storage details: %s", rr.Body.String())
				}
			})
		}
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"invalid archive", zip.ErrFormat, http.StatusBadRequest},
		{"invalid zone", errInvalidZones, http.StatusBadRequest},
		{"entry limit", importdiag.ErrFileTooLarge, http.StatusRequestEntityTooLarge},
		{"upload limit", &http.MaxBytesError{Limit: 10}, http.StatusRequestEntityTooLarge},
		{"permission", &os.PathError{Op: "write", Err: os.ErrPermission}, http.StatusInternalServerError},
		{"lock unavailable", importutil.ErrImportLockUnavailable, http.StatusServiceUnavailable},
		{"directory unavailable", importutil.ErrUploadDirUnavailable, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			writeZIPProblem(rr, "/imports", tc.err)
			if rr.Code != tc.status {
				t.Fatalf("status = %d, want %d", rr.Code, tc.status)
			}
		})
	}
}

func TestZIPExtractionPreservesStorageShortage(t *testing.T) {
	for _, errno := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		for _, name := range []string{"activities/track.fit", "privacy_zones.csv"} {
			t.Run(errno.Error()+"/"+name, func(t *testing.T) {
				temp := t.TempDir()
				t.Setenv("TMPDIR", temp)
				var archive bytes.Buffer
				zw := zip.NewWriter(&archive)
				w, err := zw.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = w.Write([]byte("Address,Radius,Latitude & Longitude\nSynthetic,100 m,\"0,0\"\n")); err != nil {
					t.Fatal(err)
				}
				if err = zw.Close(); err != nil {
					t.Fatal(err)
				}
				calls := 0
				dir, err := extractZipToTempDirWithExtractor(bytes.NewReader(archive.Bytes()), int64(archive.Len()), "owner", func(_ *os.Root, f *zip.File, _ int64) (int64, error) {
					calls++
					return 0, &os.PathError{Op: "write", Path: f.Name, Err: errno}
				})
				if calls != 1 || dir != "" || !errors.Is(err, errno) || errors.Is(err, errInvalidZones) {
					t.Fatalf("calls=%d, dir=%q, err=%v", calls, dir, err)
				}
				rr := httptest.NewRecorder()
				writeZIPProblem(rr, "/imports", err)
				if rr.Code != http.StatusServiceUnavailable {
					t.Fatalf("status = %d, want 503", rr.Code)
				}
				entries, readErr := os.ReadDir(temp)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("temporary extraction not cleaned up: entries=%v, err=%v", entries, readErr)
				}
			})
		}
	}
}
