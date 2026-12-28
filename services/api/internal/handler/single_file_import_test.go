package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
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

func gzipImport(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSingleFileImportFormats(t *testing.T) {
	monitoring, err := os.ReadFile("../garmin/testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		name string
		raw  []byte
	}{
		{"Ride.fit", encodeReprocessFIT(t, typedef.SportCycling)},
		{"Ride.gpx", recordingGPX(false)},
		{"Ride.tcx", buildEditWindowTCX()},
		{"Legs.fit", twoLegFIT(t)},
		{"Health.fit", monitoring},
	} {
		packed := gzipImport(t, sample.raw)
		for _, source := range []string{"upload", "url", "hotfolder"} {
			for _, variant := range []string{"plain", "gzip", "decoded"} {
				t.Run(source+"/"+sample.name+"/"+variant, func(t *testing.T) {
					f := newSingleFileFixture(t)
					name, raw := sample.name, sample.raw
					if variant != "plain" {
						name += ".GZ"
					}
					if variant == "gzip" {
						raw = packed
					}
					health := sample.name == "Health.fit"
					if source == "hotfolder" {
						path := f.h.hotfolderFile(t, name, raw)
						if err := f.h.UploadFromFile(t.Context(), f.userID, path); err != nil {
							t.Fatal(err)
						}
						if _, err := os.Stat(path); !os.IsNotExist(err) {
							t.Fatalf("source not removed: %v", err)
						}
					} else {
						w := f.fileResponse(t.Context(), source, name, raw)
						if health {
							checkFileResponse(t, w, 200, map[string]any{"status": "completed", "data_type": "non_activity", "fit_type": 32})
						} else if w.Code != 201 {
							t.Fatalf("got %d %s", w.Code, w.Body)
						}
					}
					hash := fmt.Sprintf("%x", sha256.Sum256(sample.raw))
					kind := "activity"
					if health {
						kind = "monitoring"
					}
					var count, completed int
					err := f.pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (
						WHERE source_platform=$2 AND file_hash=$3 AND import_type=$4 AND status='completed')
						FROM import_log WHERE user_id=$1`, f.userID, source, hash, kind).Scan(&count, &completed)
					if err != nil || count != 1 || completed != 1 {
						t.Fatalf("history: %d/%d completed, %v", completed, count, err)
					}
					if health {
						return
					}
					var original, stored string
					err = f.pool.QueryRow(t.Context(), `SELECT a.original_filename,f.file_name FROM activities a JOIN user_files f
						ON a.file_id=f.id AND f.user_id=a.user_id
						WHERE a.user_id=$1 AND a.file_hash=$2 AND f.file_hash=$2 AND a.parent_id IS NULL`, f.userID, hash).Scan(&original, &stored)
					if err != nil || original != sample.name || stored != sample.name {
						t.Fatalf("original %q, stored %q, %v", original, stored, err)
					}
				})
			}
		}
	}
}

func TestSingleFileImportRejectedInputs(t *testing.T) {
	aboveUpload := gzipImport(t, make([]byte, defaultActivityUploadLimit+1))
	aboveDownload := gzipImport(t, make([]byte, maxImportDownload+1))
	for _, source := range []string{"upload", "url", "hotfolder"} {
		oversized := aboveUpload
		if source == "url" {
			oversized = aboveDownload
		}
		for _, tc := range []struct {
			name string
			raw  []byte
			code int
		}{
			{"broken.gpx", []byte("<gpx/>"), 422},
			{"broken.fit.gz", []byte{0x1f, 0x8b}, 400},
			{"unknown.bin", []byte("unknown"), 400},
			{"large.gpx.gz", oversized, 400},
		} {
			t.Run(source+"/"+tc.name, func(t *testing.T) {
				f := newSingleFileFixture(t)
				want := 1
				if source == "hotfolder" {
					path := f.h.hotfolderFile(t, tc.name, tc.raw)
					err := f.h.UploadFromFile(t.Context(), f.userID, path)
					if err == nil || errors.Is(err, importdiag.ErrFileTooLarge) != (tc.name == "large.gpx.gz") {
						t.Fatalf("unexpected result: %v", err)
					}
					if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, tc.raw) {
						t.Fatalf("source changed: %v", err)
					}
				} else {
					w := f.fileResponse(t.Context(), source, tc.name, tc.raw)
					if w.Code != tc.code {
						t.Fatalf("got %d %s", w.Code, w.Body)
					}
					if tc.name == "large.gpx.gz" {
						checkFileResponse(t, w, 400, fileProblem(400, "Bad Request", "file too large"))
						want = 0
					}
				}
				var n, failed int
				err := f.pool.QueryRow(t.Context(), "SELECT count(*),count(*) FILTER(WHERE status='error') FROM import_log WHERE user_id=$1 AND source_platform=$2", f.userID, source).Scan(&n, &failed)
				if err != nil || n != want || failed != want {
					t.Fatalf("want %d errors, got %d/%d, %v", want, failed, n, err)
				}
			})
		}
	}
}

func TestSingleFileImportUploadLimit(t *testing.T) {
	f := newSingleFileFixture(t)
	f.h.Settings = settings.NewStoreForTest(map[string]string{"limits.max_upload_bytes": "256"})
	req := buildMultipartUploadReq(t, f.userID, "", "ride.gpx", recordingGPX(false), "")
	w := httptest.NewRecorder()
	f.h.Upload(w, req)
	checkFileResponse(t, w, 413, fileProblem(413, "Payload Too Large", "file too large"))
	var n int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM import_log WHERE user_id=$1", f.userID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("history: %d entries, %v", n, err)
	}
}

func TestSingleFileImportGzipOnlyName(t *testing.T) {
	for _, source := range []string{"upload", "url"} {
		t.Run(source, func(t *testing.T) {
			f := newSingleFileFixture(t)
			raw := gzipImport(t, recordingGPX(false))
			name := ".gz"
			if source == "url" {
				name = ".GZ"
			}
			if w := f.fileResponse(t.Context(), source, name, raw); w.Code != 201 {
				t.Fatalf("import: %d %s", w.Code, w.Body)
			}
			var original, stored string
			err := f.pool.QueryRow(t.Context(), `SELECT a.original_filename,f.file_name FROM activities a JOIN user_files f
				ON a.file_id=f.id AND f.user_id=a.user_id WHERE a.user_id=$1`, f.userID).Scan(&original, &stored)
			if err != nil || original != "imported.gpx" || stored != original {
				t.Fatalf("original %q, stored %q, %v", original, stored, err)
			}
		})
	}
}

type cancelImportFS struct {
	shadowfs.ShadowFS
	cancel context.CancelFunc
}

func (fs cancelImportFS) Put(ctx context.Context, _ shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	fs.cancel()
	return shadowfs.FileRecord{}, ctx.Err()
}

func TestSingleFileImportCanceledDuringStorage(t *testing.T) {
	for _, source := range []string{"upload", "url", "hotfolder"} {
		t.Run(source, func(t *testing.T) {
			f := newSingleFileFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.h.ShadowFS = cancelImportFS{f.h.ShadowFS, cancel}
			raw := recordingGPX(false)
			if source == "hotfolder" {
				path := f.h.hotfolderFile(t, "ride.gpx", raw)
				if err := f.h.UploadFromFile(ctx, f.userID, path); err == nil {
					t.Fatal("canceled import succeeded")
				}
			} else if w := f.fileResponse(ctx, source, "ride.gpx", raw); w.Code != 500 {
				t.Fatalf("status %d", w.Code)
			}
			var status string
			var n int
			if err := f.pool.QueryRow(t.Context(), "SELECT count(*),min(status) FROM import_log WHERE user_id=$1 AND source_platform=$2", f.userID, source).Scan(&n, &status); err != nil || n != 1 || status != "error" || ctx.Err() == nil {
				t.Fatalf("after cancellation: %d entries, status %q, %v", n, status, err)
			}
		})
	}
}

func TestSingleFileImportHistoryDeadlines(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	cancel()
	write := fileHistoryWriter(parent)
	var previous context.Context
	for range 2 {
		write(func(ctx context.Context) {
			deadline, ok := ctx.Deadline()
			if ctx.Err() != nil || !ok || time.Until(deadline) > 30*time.Second {
				t.Fatalf("unexpected history context: %v, %v", deadline, ctx.Err())
			}
			if previous != nil && previous.Err() == nil {
				t.Fatal("previous history write still active")
			}
			previous = ctx
		})
	}
}
