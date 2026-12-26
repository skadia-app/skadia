package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func (e *rvtEnv) zipReq(ids []string, format string) *httptest.ResponseRecorder {
	e.t.Helper()
	payload, _ := json.Marshal(map[string]any{"ids": ids, "format": format})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/export-zip", bytes.NewReader(payload))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	httpcache.DefaultNoStore(http.HandlerFunc(e.h.ExportActivitiesZip)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("export-zip: %d %s", rec.Code, rec.Body.String())
	}
	assertCachePolicy(e.t, rec.Header(), httpcache.NoStore)
	return rec
}

func zipEntries(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("open ZIP: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func TestExportZipListsSkippedActivities(t *testing.T) {
	e := newRVTEnv(t)
	_, total := rvtTrack()
	withFile, _ := e.activity(rvtFIT(t, rvtRound(total)))

	manual := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, title, started_at) VALUES ($1, $2, 'hiking', 'Synthetic manual walk', $3)`,
		manual, e.userID, rvtStart.AddDate(0, 0, 1))

	otherUser := insertTestUser(t, e.pool)
	foreign := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, title, started_at) VALUES ($1, $2, 'hiking', 'Synthetic foreign walk', $3)`,
		foreign, otherUser, rvtStart)

	t.Run("skipped", func(t *testing.T) {
		rec := e.zipReq([]string{withFile, manual, foreign, uuid.NewString()}, "original")
		entries := zipEntries(t, rec)
		if len(entries) != 2 {
			t.Fatalf("ZIP entries %v, want the original file plus missing.txt", entries)
		}
		missing, ok := entries["missing.txt"]
		if !ok {
			t.Fatal("missing.txt absent")
		}
		lines := strings.Split(strings.TrimSpace(missing), "\n")
		if len(lines) != 2 || !strings.Contains(lines[1], "Synthetic manual walk") || !strings.HasSuffix(lines[1], "| no_original_file") {
			t.Fatalf("missing.txt lines %q, want a header and one line for the manual activity", lines)
		}
		if strings.Contains(missing, "foreign") || strings.Contains(missing, foreign) {
			t.Fatal("missing.txt mentions an activity of another user")
		}
		if got := rec.Header().Get("X-Export-Skipped-Count"); got != "1" {
			t.Fatalf("X-Export-Skipped-Count %q, want 1", got)
		}
	})

	t.Run("nothing skipped", func(t *testing.T) {
		rec := e.zipReq([]string{withFile}, "original")
		entries := zipEntries(t, rec)
		if _, ok := entries["missing.txt"]; ok || len(entries) != 1 {
			t.Fatalf("ZIP entries %v, want only the original file", entries)
		}
		if got := rec.Header().Get("X-Export-Skipped-Count"); got != "0" {
			t.Fatalf("X-Export-Skipped-Count %q, want 0", got)
		}
	})
}
