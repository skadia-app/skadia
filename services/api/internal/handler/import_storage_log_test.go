package handler

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestImportStorageUnavailableLogsSanitizedReason(t *testing.T) {
	for _, tc := range []struct {
		name   string
		write  func(http.ResponseWriter, string, error)
		err    error
		status int
		reason string
	}{
		{"ZIP no space", writeZIPProblem, syscall.ENOSPC, http.StatusServiceUnavailable, "no space"},
		{"ZIP disk quota", writeZIPProblem, syscall.EDQUOT, http.StatusServiceUnavailable, "disk quota"},
		{"ZIP lock", writeZIPProblem, importutil.ErrImportLockUnavailable, http.StatusServiceUnavailable, "lock unavailable"},
		{"ZIP directory", writeZIPProblem, importutil.ErrUploadDirUnavailable, http.StatusServiceUnavailable, "unavailable"},
		{"source lock", writeImportSourceProblem, importutil.ErrImportLockUnavailable, http.StatusServiceUnavailable, "lock unavailable"},
		{"source busy", writeImportSourceProblem, importutil.ErrUploadDirBusy, http.StatusConflict, ""},
		{"source unavailable", writeImportSourceProblem, importutil.ErrUploadDirUnavailable, http.StatusConflict, ""},
		{"ZIP permission", writeZIPProblem, &os.PathError{Op: "open", Path: "/synthetic-private-dir/recording.fit", Err: os.ErrPermission}, http.StatusInternalServerError, ""},
		{"ZIP invalid", writeZIPProblem, zip.ErrFormat, http.StatusBadRequest, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			err := fmt.Errorf("synthetic-private-detail: %w", tc.err)
			if tc.err == syscall.ENOSPC || tc.err == syscall.EDQUOT {
				err = fmt.Errorf("synthetic-private-detail: %w", &os.PathError{Op: "write", Path: "/synthetic-private-dir/recording.fit", Err: tc.err})
			}
			rr := httptest.NewRecorder()
			tc.write(rr, "/imports", err)
			if rr.Code != tc.status {
				t.Fatalf("status=%d, want %d", rr.Code, tc.status)
			}
			for _, secret := range []string{"synthetic-private-detail", "synthetic-private-dir", "recording.fit"} {
				if strings.Contains(logs.String()+rr.Body.String(), secret) {
					t.Fatalf("diagnostic exposed %q", secret)
				}
			}
			if tc.reason == "" {
				if logs.Len() != 0 {
					t.Fatalf("non-storage error emitted a storage event: %s", logs.String())
				}
				return
			}
			var body struct {
				Code   string `json:"code"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != "import_failed" || body.Detail != "file access failed" {
				t.Fatalf("503 contract changed: %s", rr.Body.String())
			}
			dec := json.NewDecoder(&logs)
			var event map[string]any
			if err := dec.Decode(&event); err != nil {
				t.Fatal(err)
			}
			if len(event) != 4 || event["level"] != "ERROR" || event["msg"] != "import storage unavailable" || event["reason"] != tc.reason {
				t.Fatalf("storage event = %#v", event)
			}
			if err := dec.Decode(&event); err != io.EOF {
				t.Fatalf("expected exactly one storage event, got %v", err)
			}
		})
	}
}
