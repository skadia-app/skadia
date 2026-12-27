package handler

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func (h *Handler) hotfolderFile(t *testing.T, name string, raw []byte) string {
	t.Helper()
	t.Setenv("HOTFOLDER_MODE", "self-service")
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSingleFileImportFailureLog(t *testing.T) {
	monitoring, err := os.ReadFile("../garmin/testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, detail string
		raw          []byte
	}{
		{"private-example.gpx", "format=gpx", recordingGPX(false)},
		{"private-example.fit", "fit_type=32", monitoring},
	} {
		for _, source := range []string{"upload", "url", "hotfolder"} {
			t.Run(source+"/"+tc.detail, func(t *testing.T) {
				f := newSingleFileFixture(t)
				name, raw := tc.name, tc.raw
				f.h.ShadowFS = healthImportFailureFS{err: &pgconn.PgError{Code: "22003", Message: name}}
				var logs bytes.Buffer
				defer slog.SetDefault(slog.Default())
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				if source == "hotfolder" {
					path := f.h.hotfolderFile(t, name, raw)
					if err := f.h.UploadFromFile(t.Context(), f.userID, path); err == nil || strings.Contains(logs.String(), "SQLSTATE") {
						t.Fatalf("watcher should receive the error once: %v, %s", err, logs.String())
					}
					return
				}
				w := f.fileResponse(t.Context(), source, name, raw)
				if w.Code < 400 || !strings.Contains(w.Body.String(), "database error") || strings.Contains(w.Body.String(), "SQLSTATE") {
					t.Fatalf("unexpected response: %d %s", w.Code, w.Body)
				}
				got := logs.String()
				if strings.Count(got, "SQLSTATE 22003") != 1 || !strings.Contains(got, "source="+source) || !strings.Contains(got, tc.detail) || strings.Contains(got, name) || strings.Contains(got, f.userID) {
					t.Fatalf("expected one sanitized diagnostic: %s", got)
				}
			})
		}
	}
}
