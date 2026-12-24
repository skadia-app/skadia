package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// A segment that is disabled on the device is archived but not imported. Every
// way to import a single file says so.
func TestSkippedFITIsRecorded(t *testing.T) {
	id := mesgdef.NewFileId(nil)
	id.Type, id.TimeCreated = typedef.FileSegment, time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	var file bytes.Buffer
	if err := encoder.New(&file).Encode(&proto.FIT{Messages: []proto.Message{
		id.ToMesg(nil),
		mesgdef.NewSegmentId(nil).SetName("Test climb").SetSport(typedef.SportCycling).SetEnabled(typedef.BoolFalse).ToMesg(nil),
	}}); err != nil {
		t.Fatal(err)
	}
	checkResponse := func(t *testing.T, body []byte) {
		t.Helper()
		var response struct {
			Status     string
			DataType   string `json:"data_type"`
			SkipReason string `json:"skip_reason"`
			Type       int    `json:"fit_type"`
		}
		if err := json.Unmarshal(body, &response); err != nil || response.Status != "completed" || response.DataType != "non_activity" || response.SkipReason != "disabled" || response.Type != int(typedef.FileSegment) {
			t.Errorf("response %s: %v", body, err)
		}
	}
	for source, importFile := range map[string]func(t *testing.T, h *Handler, userID string){
		"upload": func(t *testing.T, h *Handler, userID string) {
			rec := httptest.NewRecorder()
			h.processUploadBytes(rec, httptest.NewRequest(http.MethodPost, "/api/v1/activities/upload", nil), userID, "segment.fit", file.Bytes(), 52428800)
			checkResponse(t, rec.Body.Bytes())
		},
		"url": func(t *testing.T, h *Handler, userID string) {
			result, importErr := h.importFileBytes(t.Context(), userID, file.Bytes(), "segment.fit")
			if importErr != nil || result.FIT == nil {
				t.Fatalf("result %+v, %v", result, importErr)
			}
			body, err := json.Marshal(fitImportResponse(*result.FIT))
			if err != nil {
				t.Fatal(err)
			}
			checkResponse(t, body)
		},
		"hotfolder": func(t *testing.T, h *Handler, userID string) {
			t.Setenv("HOTFOLDER_MODE", "self-service")
			h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
			path := filepath.Join(t.TempDir(), "segment.fit")
			if err := os.WriteFile(path, file.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			if err := h.UploadFromFile(t.Context(), userID, path); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("archived source still there: %v", err)
			}
		},
	} {
		t.Run(source, func(t *testing.T) {
			f := newEditWindowFixture(t)
			f.h.ShadowFS = archivingFS{}
			importFile(t, f.h, f.userID)
			var status, reason, importType, fitType string
			if err := f.pool.QueryRow(t.Context(), `SELECT status, COALESCE(skip_reason, ''), import_type, COALESCE(metadata->>'fit_file_type', '') FROM import_log WHERE user_id = $1 AND source_platform = $2`,
				f.userID, source).Scan(&status, &reason, &importType, &fitType); err != nil || status != "skipped" || reason != "disabled" || importType != "segment" || fitType != "34" {
				t.Errorf("history %q, %q, %q, %q: %v", status, reason, importType, fitType, err)
			}
		})
	}
}
