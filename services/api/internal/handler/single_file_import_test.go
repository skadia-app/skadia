package handler

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/muktihari/fit/profile/typedef"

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

func TestHotfolderImportOnlyFillsMissingField(t *testing.T) {
	for _, mode := range []string{"other recording", "same recording", "multisport"} {
		t.Run(mode, func(t *testing.T) {
			f := newOriginalDeleteFixture(t, "local")
			setupSingleFileImport(t, f.h)
			ctx := t.Context()
			first := recordingGPX(false)
			extra := bytes.Replace(first, []byte("<type>cycling<"), []byte("<type>mountain_biking<"), 1)
			name := "ride.gpx"
			switch mode {
			case "same recording":
				first = extra
			case "multisport":
				name = "legs.fit"
				first = encodeReprocessProfiles(t, []typedef.SubSport{typedef.SubSportMountain}, typedef.SportCycling, typedef.SportRunning)
				extra = first
			}
			w := httptest.NewRecorder()
			f.h.Upload(w, buildMultipartUploadReq(t, f.user, "", name, first, ""))
			if w.Code != 201 {
				t.Fatalf("seed: %s", w.Body)
			}
			// An older import may lack a field even when the file is identical.
			if _, err := f.pool.Exec(ctx, "UPDATE activities SET sub_type=NULL WHERE user_id=$1 AND sport_type='cycling'", f.user); err != nil {
				t.Fatal(err)
			}
			path := f.h.hotfolderFile(t, name, extra)
			for _, want := range []string{"completed", "skipped"} {
				if err := f.h.UploadFromFile(ctx, f.user, path); err != nil {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, extra) {
					t.Fatalf("source after %s: %v", want, err)
				}
				var status, sub string
				var files int
				if err := f.pool.QueryRow(ctx, `SELECT l.status,COALESCE(a.sub_type,''),
						(SELECT count(*) FROM user_files WHERE user_id=a.user_id)
					FROM import_log l JOIN activities a ON a.user_id=l.user_id AND (a.id=l.activity_id OR a.parent_id=l.activity_id)
					WHERE l.user_id=$1 AND l.source_platform='hotfolder' AND a.sport_type='cycling'
					ORDER BY l.created_at DESC LIMIT 1`, f.user).Scan(&status, &sub, &files); err != nil || files != 1 || status != want || sub != "mountain" {
					t.Fatalf("want %s with one original, got %s, %q, %d files, %v", want, status, sub, files, err)
				}
			}
			if _, err := f.pool.Exec(ctx, "UPDATE users SET import_conflict_strategy='replace_all' WHERE id=$1", f.user); err != nil {
				t.Fatal(err)
			}
			if err := f.h.UploadFromFile(ctx, f.user, path); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("source after replacement: %v", err)
			}
		})
	}
}
