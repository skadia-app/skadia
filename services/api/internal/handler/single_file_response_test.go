package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func newSingleFileFixture(t *testing.T) sportFlowFixture {
	t.Helper()
	f := newEditWindowFixture(t)
	setupSingleFileImport(t, f.h)
	return f
}

func setupSingleFileImport(t *testing.T, h *Handler) {
	t.Helper()
	h.ImportService = importer.NewService(h.DB, h.ShadowFS, nil)
	t.Cleanup(h.ImportService.Close)
	h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
}

// Exercise both HTTP responses after the multipart read or download.
func (f sportFlowFixture) fileResponse(ctx context.Context, source, name string, raw []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if source == "upload" {
		f.h.processUploadBytes(w, req, f.userID, name, raw, 50<<20)
	} else {
		f.h.processDownloadedBytes(w, req, f.userID, name, raw)
	}
	return w
}

func checkFileResponse(t *testing.T, w *httptest.ResponseRecorder, status int, want any) {
	t.Helper()
	expected, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var gotJSON, wantJSON any
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &gotJSON) != nil || json.Unmarshal(expected, &wantJSON) != nil || !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, expected)
	}
}

func fileProblem(status int, title, reason string) map[string]any {
	return map[string]any{"type": "https://skadia.io/errors/" + strings.ReplaceAll(http.StatusText(status), " ", "-"), "status": status, "title": title, "detail": reason}
}

func TestSingleFileImportResponses(t *testing.T) {
	for _, source := range []string{"upload", "url"} {
		t.Run(source, func(t *testing.T) {
			f := newSingleFileFixture(t)
			run := func(name string, raw []byte) *httptest.ResponseRecorder {
				return f.fileResponse(t.Context(), source, name, raw)
			}
			checkFileResponse(t, run("unknown.bin", []byte("unknown")), 400, fileProblem(400, "Bad Request", "unsupported format"))
			checkFileResponse(t, run("empty.gpx", []byte("<gpx/>")), 422, fileProblem(422, "Parse Error", "missing track data"))
			raw := buildEditWindowGPX(0)
			w := run("ride.gpx", raw)
			id := f.checkCreatedResponse(t, w, false, "")
			duplicate := map[string]any{"status": "duplicate_handled"}
			if source == "upload" {
				duplicate = map[string]any{"status": "duplicate", "activity_id": id}
			}
			checkFileResponse(t, run("ride.gpx", raw), 200, duplicate)
			if _, err := f.pool.Exec(t.Context(), "UPDATE users SET import_conflict_strategy='replace_all' WHERE id=$1", f.userID); err != nil {
				t.Fatal(err)
			}
			f.postEdit(t, "split", id, map[string]string{"split_at": editWindowBase.Add(12 * time.Minute).Format(time.RFC3339)})
			other := bytes.Replace(buildEditWindowGPX(500*time.Millisecond), []byte("<type>cycling<"), []byte("<type>mountain_biking<"), 1)
			if source == "upload" {
				duplicate = map[string]any{"status": "enriched", "edits_kept": true, "activity_id": id}
			}
			checkFileResponse(t, run("other.gpx", other), 200, duplicate)
		})
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/retry/multi=%t", source, multi), func(t *testing.T) {
				f := newSingleFileFixture(t)
				raw, name := recordingGPX(false), "ride.gpx"
				title := "Storage Error"
				if multi {
					raw, name = twoLegFIT(t), "legs.fit"
					if source == "upload" {
						title = "Upload Error"
					}
				}
				run := func() *httptest.ResponseRecorder { return f.fileResponse(t.Context(), source, name, raw) }
				fs := f.h.ShadowFS
				f.h.ShadowFS = quotaExceededFS{fs}
				checkFileResponse(t, run(), 500, fileProblem(500, title, "storage quota exceeded"))
				f.h.ShadowFS = fs
				var id string
				if err := f.pool.QueryRow(t.Context(), "SELECT id FROM activities WHERE user_id=$1 AND parent_id IS NULL", f.userID).Scan(&id); err != nil {
					t.Fatal(err)
				}
				w := run()
				if !multi && source == "upload" {
					checkFileResponse(t, w, 200, map[string]any{"status": "enriched", "activity_id": id})
					return
				}
				overlap := id
				if multi {
					overlap = ""
				}
				if f.checkCreatedResponse(t, w, multi, overlap) != id {
					t.Fatal("retry changed activity")
				}
			})
		}
	}
}

func (f sportFlowFixture) checkCreatedResponse(t *testing.T, w *httptest.ResponseRecorder, multi bool, overlap string) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM activities WHERE user_id=$1 AND parent_id IS NULL AND file_id IS NOT NULL", f.userID).Scan(&id); err != nil {
		t.Fatalf("created: %v, %d %s", err, w.Code, w.Body)
	}
	activity, err := f.h.DB.GetActivity(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if multi {
		checkFileResponse(t, w, 201, activity)
	} else {
		body := map[string]any{"activity": activity}
		if overlap != "" {
			body["warnings"] = []string{"time_overlap"}
			body["overlap_activity_id"] = overlap
		}
		checkFileResponse(t, w, 201, body)
	}
	return id
}

func TestSingleFileImportFITFailureResponse(t *testing.T) {
	raw, err := os.ReadFile("../garmin/testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		source string
		code   int
		title  string
	}{{"upload", 422, "Process Error"}, {"url", 500, "Internal Error"}} {
		t.Run(tc.source, func(t *testing.T) {
			f := newSingleFileFixture(t)
			f.h.ShadowFS = healthImportFailureFS{err: io.ErrUnexpectedEOF}
			w := f.fileResponse(t.Context(), tc.source, "health.fit", raw)
			checkFileResponse(t, w, tc.code, fileProblem(tc.code, tc.title, "unexpected end of file"))
		})
	}
}

func TestSingleFileImportDuplicateAndReplaceAll(t *testing.T) {
	for _, source := range []string{"upload", "url"} {
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multi=%t", source, multi), func(t *testing.T) {
				f := newSingleFileFixture(t)
				raw, name := recordingGPX(false), "ride.gpx"
				if multi {
					raw, name = twoLegFIT(t), "legs.fit"
				}
				run := func() *httptest.ResponseRecorder { return f.fileResponse(t.Context(), source, name, raw) }
				id := f.checkCreatedResponse(t, run(), multi, "")
				var duplicate = map[string]any{"status": "duplicate_handled"}
				if source == "upload" {
					duplicate = map[string]any{"status": "duplicate", "activity_id": id}
				}
				checkFileResponse(t, run(), 200, duplicate)
				if _, err := f.pool.Exec(t.Context(), "UPDATE users SET import_conflict_strategy='replace_all' WHERE id=$1", f.userID); err != nil {
					t.Fatal(err)
				}
				w := run()
				if multi {
					if f.checkCreatedResponse(t, w, true, "") != id {
						t.Fatal("replacement changed parent")
					}
				} else if source == "url" {
					checkFileResponse(t, w, 200, duplicate)
				} else {
					checkFileResponse(t, w, 200, map[string]any{"status": "replaced", "activity_id": id})
				}
			})
		}
	}
}

func TestSingleFileImportOverlapResponse(t *testing.T) {
	for _, source := range []string{"upload", "url"} {
		t.Run(source, func(t *testing.T) {
			f := newSingleFileFixture(t)
			var existing string
			err := f.pool.QueryRow(t.Context(), `INSERT INTO activities(user_id,sport_type,started_at,ended_at)
    VALUES ($1,'running','2026-03-05T11:55:00Z','2026-03-05T12:05:00Z') RETURNING id`, f.userID).Scan(&existing)
			if err != nil {
				t.Fatal(err)
			}
			w := f.fileResponse(t.Context(), source, "ride.gpx", recordingGPX(false))
			if f.checkCreatedResponse(t, w, false, existing) == existing {
				t.Fatal("overlap points to the new activity")
			}
		})
	}
}

func TestSingleFileImportPendingResponse(t *testing.T) {
	for _, source := range []string{"upload", "url"} {
		for _, multi := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/multi=%t", source, multi), func(t *testing.T) {
				f := newSingleFileFixture(t)
				ctx := t.Context()
				raw, name := recordingGPX(false), "ride.gpx"
				if multi {
					raw, name = twoLegFIT(t), "legs.fit"
				}
				// Fail the last write after storage. The next request must resume
				// processing with an existing link, unlike a storage retry.
				fn := "fail_completion_" + f.userID[:8]
				_, err := f.pool.Exec(ctx, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected completion failure'; END $$;
      CREATE TRIGGER `+fn+` BEFORE UPDATE OF import_pending_hash ON activities FOR EACH ROW
      WHEN (OLD.user_id='`+f.userID+`'::uuid AND OLD.parent_id IS NULL AND OLD.import_pending_hash IS NOT NULL AND NEW.import_pending_hash IS NULL)
      EXECUTE FUNCTION `+fn+`()`)
				if err != nil {
					t.Fatal(err)
				}
				run := func() *httptest.ResponseRecorder { return f.fileResponse(ctx, source, name, raw) }
				w := run()
				if _, err := f.pool.Exec(ctx, "DROP TRIGGER "+fn+" ON activities; DROP FUNCTION "+fn+"()"); err != nil {
					t.Fatal(err)
				}
				title := "Internal Error"
				if source == "upload" {
					title = "Import Error"
				}
				checkFileResponse(t, w, 500, fileProblem(500, title, "database error"))
				var id string
				if err := f.pool.QueryRow(ctx, `SELECT id FROM activities WHERE user_id=$1 AND parent_id IS NULL AND file_id IS NOT NULL AND import_pending_hash IS NOT NULL`, f.userID).Scan(&id); err != nil {
					t.Fatal(err)
				}
				w = run()
				if multi {
					if f.checkCreatedResponse(t, w, true, "") != id {
						t.Fatal("retry changed parent")
					}
				} else if source == "upload" {
					checkFileResponse(t, w, 200, map[string]any{"status": "enriched", "activity_id": id})
				} else {
					checkFileResponse(t, w, 200, map[string]any{"status": "duplicate_handled"})
				}
				var complete bool
				if err := f.pool.QueryRow(ctx, "SELECT import_pending_hash IS NULL FROM activities WHERE id=$1 AND user_id=$2", id, f.userID).Scan(&complete); err != nil || !complete {
					t.Fatalf("still pending: %v", err)
				}
			})
		}
	}
}
