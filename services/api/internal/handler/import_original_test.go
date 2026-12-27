package handler

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

func recordingGPX(elevation bool) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><gpx version="1.1" creator="test"><trk><type>cycling</type><trkseg>`)
	for i := range 16 {
		fmt.Fprintf(&b, `<trkpt lat="10.00%02d" lon="11.00%02d">`, i, i)
		if elevation {
			fmt.Fprintf(&b, "<ele>%d</ele>", 120+i)
		}
		fmt.Fprintf(&b, "<time>2026-03-05T12:00:%02dZ</time></trkpt>", i*3)
	}
	b.WriteString("</trkseg></trk></gpx>")
	return []byte(b.String())
}

func TestHotfolderRequiresStoredRecording(t *testing.T) {
	t.Setenv("HOTFOLDER_MODE", "self-service")
	for _, name := range []string{"legs.fit", "ride.gpx"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newOriginalDeleteFixture(t, "local")
			raw := recordingGPX(false)
			if name == "legs.fit" {
				raw = twoLegFIT(t)
			}
			f.h.Settings = settings.NewSettingsStore(f.db, nil, "local")
			fs := f.h.ShadowFS
			f.h.ShadowFS = nil
			f.h.ImportService = importer.NewService(f.db, nil, nil)
			defer f.h.ImportService.Close()
			f.h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
			path := filepath.Join(t.TempDir(), name)
			put := func(strategy importer.ConflictStrategy) bool {
				t.Helper()
				if _, err := f.pool.Exec(ctx, "UPDATE users SET import_conflict_strategy=$2 WHERE id=$1", f.user, strategy); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
				if err := f.h.UploadFromFile(ctx, f.user, path); err != nil {
					t.Fatal(err)
				}
				_, err := os.Stat(path)
				return err == nil
			}
			if !put(importer.StrategyReplaceAll) {
				t.Error("removed source without a stored original")
			}
			f.h.ShadowFS, f.h.ImportService.ShadowFS = fs, fs
			if !put(importer.StrategySkip) {
				t.Error("removed skipped source")
			}
			for _, strategy := range []importer.ConflictStrategy{importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
				if _, err := f.pool.Exec(ctx, "UPDATE activities SET file_id=NULL WHERE user_id=$1", f.user); err != nil {
					t.Fatal(err)
				}
				kept := put(strategy)
				var matches int
				err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activities a JOIN user_files f ON a.file_id=f.id AND f.parent_id=a.id AND f.user_id=a.user_id
					WHERE a.user_id=$1 AND f.file_hash=$2 AND a.file_hash=f.file_hash AND f.status='active' AND f.has_sidecar`, f.user, fmt.Sprintf("%x", sha256.Sum256(raw))).Scan(&matches)
				if err != nil || matches != 1 || strategy == importer.StrategyReplaceAll && kept {
					t.Errorf("%s matched=%d kept=%t %v", strategy, matches, kept, err)
				}
			}
			if name == "legs.fit" {
				if _, err := f.pool.Exec(ctx, `UPDATE user_files SET file_hash='different' WHERE user_id=$1`, f.user); err != nil {
					t.Fatal(err)
				}
				if !put(importer.StrategyReplaceAll) {
					t.Error("removed source with mismatched original")
				}
			}
		})
	}
}

func TestURLImportProfile(t *testing.T) {
	file, err := decoder.New(bytes.NewReader(encodeReprocessFIT(t, typedef.SportCycling))).Decode()
	if err != nil {
		t.Fatal(err)
	}
	profile := mesgdef.NewUserProfile(nil)
	profile.Height = 172
	file.Messages = append(file.Messages, profile.ToMesg(nil))
	var raw bytes.Buffer
	if err := encoder.New(&raw).Encode(file); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"new", "retry", "warning"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			f := newOriginalDeleteFixture(t, "local")
			f.h.ImportService = importer.NewService(f.db, f.h.ShadowFS, nil)
			defer f.h.ImportService.Close()
			f.h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
			run := func() (singleFileResult, *importError) {
				return f.h.importSingleFile(ctx, f.user, fileURL, "ride.fit", raw.Bytes(), maxImportDownload)
			}
			var logs bytes.Buffer
			switch scenario {
			case "retry":
				fs := f.h.ShadowFS
				f.h.ShadowFS = quotaExceededFS{fs}
				if _, err := run(); err == nil || err.kind != importErrStorage {
					t.Fatalf("expected storage failure: %v", err)
				}
				f.h.ShadowFS = fs
				var pending bool
				if err := f.pool.QueryRow(ctx, `SELECT u.height_cm IS NULL AND a.import_pending_hash IS NOT NULL AND a.file_id IS NULL
					FROM users u JOIN activities a ON u.id=a.user_id WHERE u.id=$1`, f.user).Scan(&pending); err != nil || !pending {
					t.Fatalf("expected unfinished import without profile: %v", err)
				}
			case "warning":
				fn := "fail_profile_" + f.user[:8]
				_, err := f.pool.Exec(ctx, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'profile unavailable'; END $$;
				CREATE TRIGGER `+fn+` BEFORE UPDATE OF height_cm ON users FOR EACH ROW WHEN (NEW.id='`+f.user+`'::uuid) EXECUTE FUNCTION `+fn+`()`)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := f.pool.Exec(ctx, "DROP TRIGGER "+fn+" ON users; DROP FUNCTION "+fn+"()"); err != nil {
						t.Error(err)
					}
				}()
				defer slog.SetDefault(slog.Default())
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			}
			result, importErr := run()
			if importErr != nil {
				t.Fatal(importErr)
			}
			activity := f.h.importedActivity(ctx, f.user, result)
			if activity == nil || activity.ImportPendingHash != nil || activity.FileID == nil {
				t.Fatalf("import: %+v", activity)
			}
			var height int
			if err := f.pool.QueryRow(ctx, "SELECT COALESCE(height_cm,0) FROM users WHERE id=$1", f.user).Scan(&height); err != nil {
				t.Fatal(err)
			}
			if scenario == "warning" {
				if height != 0 || !strings.Contains(logs.String(), `level=WARN msg="import_url: set user profile fields failed"`) {
					t.Error("profile failure was not reported as a warning")
				}
			} else if height != 172 {
				t.Fatalf("profile height = %d", height)
			}
		})
	}
}

func TestUploadCompletedBeforeResponseLookup(t *testing.T) {
	for _, way := range []string{"upload", "url"} {
		t.Run(way, func(t *testing.T) { checkCompletedResponse(t, way) })
	}
}

func checkCompletedResponse(t *testing.T, way string) {
	ctx := t.Context()
	f := newOriginalDeleteFixture(t, "local")
	f.h.ImportService = importer.NewService(f.db, f.h.ShadowFS, nil)
	defer f.h.ImportService.Close()
	f.h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
	// A NULL array element makes the final read into []string fail.
	fn := "fail_read_" + f.user[:8]
	_, err := f.pool.Exec(ctx, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.visited_country_codes=ARRAY[NULL]::text[]; RETURN NEW; END $$;
	CREATE TRIGGER `+fn+` BEFORE UPDATE OF import_pending_hash ON activities FOR EACH ROW WHEN (NEW.user_id='`+f.user+`'::uuid AND NEW.import_pending_hash IS NULL) EXECUTE FUNCTION `+fn+`()`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := f.pool.Exec(ctx, "DROP TRIGGER "+fn+" ON activities; DROP FUNCTION "+fn+"()"); err != nil {
			t.Errorf("remove injected read failure: %v", err)
		}
	}()
	w := httptest.NewRecorder()
	if way == "upload" {
		f.h.processUploadBytes(w, httptest.NewRequestWithContext(ctx, "POST", "/", nil), f.user, "ride.gpx", recordingGPX(false), 1<<20)
	} else {
		f.h.processDownloadedBytes(w, httptest.NewRequestWithContext(ctx, "POST", "/", nil), f.user, "ride.gpx", recordingGPX(false))
	}
	var id, status string
	if err := f.pool.QueryRow(ctx, `SELECT a.id,l.status FROM activities a JOIN import_log l ON l.user_id=a.user_id WHERE a.user_id=$1 AND a.import_pending_hash IS NULL`, f.user).Scan(&id, &status); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.GetActivity(ctx, id); err == nil {
		t.Fatal("expected read failure")
	}
	if way == "url" {
		var urlResult activityUploadResponse
		if err := json.Unmarshal(w.Body.Bytes(), &urlResult); err != nil {
			t.Fatal(err)
		}
		if w.Code != 201 || status != "completed" || urlResult.Activity == nil || urlResult.Activity.ID != id || urlResult.Activity.UserID != f.user || urlResult.Activity.StartedAt.IsZero() || urlResult.Activity.SportType != "cycling" {
			t.Fatalf("status=%s response=%+v", status, urlResult)
		}
		return
	}
	if w.Code != 201 || status != "completed" || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("status=%s response=%d %s", status, w.Code, w.Body.String())
	}
}

func TestImportReplacementOriginal(t *testing.T) {
	for _, way := range []string{"url", "upload", "hotfolder", "garmin", "strava"} {
		for _, target := range []string{"local", "s3"} {
			for _, strategy := range []importer.ConflictStrategy{importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
				t.Run(way+"/"+target+"/"+string(strategy), func(t *testing.T) {
					f := newOriginalDeleteFixture(t, target)
					ctx := t.Context()
					f.h.ImportService = importer.NewService(f.db, f.h.ShadowFS, nil)
					f.h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
					t.Cleanup(f.h.ImportService.Close)
					if _, err := f.pool.Exec(ctx, "UPDATE users SET import_conflict_strategy=$2 WHERE id=$1", f.user, strategy); err != nil {
						t.Fatal(err)
					}
					var first string
					files := [][]byte{recordingGPX(false), recordingGPX(true)}
					if strategy == importer.StrategyReplaceAll {
						files = append(files, files[0])
					}
					for i, raw := range files {
						replaced := i > 0 && !bytes.Equal(raw, files[i-1])
						name := fmt.Sprintf("activity-%d.gpx", i)
						start := time.Now()
						switch way {
						case "garmin":
							dir := t.TempDir()
							zipDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files")
							if err := os.MkdirAll(zipDir, 0700); err != nil {
								t.Fatal(err)
							}
							var buf bytes.Buffer
							z := zip.NewWriter(&buf)
							w, err := z.Create(name)
							if err != nil {
								t.Fatal(err)
							}
							if _, err = w.Write(raw); err != nil {
								t.Fatal(err)
							}
							if err = z.Close(); err != nil {
								t.Fatal(err)
							}
							if err = os.WriteFile(filepath.Join(zipDir, "UploadedFiles_0-_Part1.zip"), buf.Bytes(), 0600); err != nil {
								t.Fatal(err)
							}
							result, err := (&garmin.ActivitiesImporter{}).Import(ctx, garmin.ImportParams{
								Source: garmin.NewDirSource(dir), DB: f.db, UserID: f.user, ShadowFS: f.h.ShadowFS, ImportService: f.h.ImportService,
								Options: importer.ImportOptions{ConflictStrategy: strategy},
							})
							checkRecordingCounts(t, result, err, 0, replaced)
						case "strava":
							f.importRecordingRow(t, strategy, name, raw, 0, replaced)
						case "hotfolder":
							t.Setenv("HOTFOLDER_MODE", "self-service")
							f.h.Settings = settings.NewSettingsStore(f.db, nil, "local")
							path := filepath.Join(t.TempDir(), name)
							if err := os.WriteFile(path, raw, 0600); err != nil {
								t.Fatal(err)
							}
							if err := f.h.UploadFromFile(ctx, f.user, path); err != nil {
								t.Fatal(err)
							}
							if _, err := os.Stat(path); !os.IsNotExist(err) {
								t.Fatalf("source not removed: %v", err)
							}
						case "url":
							w := httptest.NewRecorder()
							f.h.processDownloadedBytes(w, httptest.NewRequestWithContext(ctx, "POST", "/", nil), f.user, name, raw)
							if i == 0 && w.Code != 201 || i > 0 && (w.Code != 200 || !strings.Contains(w.Body.String(), "duplicate_handled")) {
								t.Fatalf("import %d: %d %s", i, w.Code, w.Body)
							}
						case "upload":
							w := httptest.NewRecorder()
							f.h.processUploadBytes(w, httptest.NewRequestWithContext(ctx, "POST", "/", nil), f.user, name, raw, 1<<20)
							if i == 0 && w.Code != 201 || i != 0 && w.Code != 200 {
								t.Fatalf("upload %d: %d %s", i, w.Code, w.Body.String())
							}
						}
						t.Logf("import %d took %s", i, time.Since(start))
						var id, hash, fileHash string
						var active, archived int
						if err := f.pool.QueryRow(ctx, `SELECT a.id,a.file_hash,f.file_hash,
 (SELECT count(*) FROM user_files WHERE user_id=a.user_id AND file_type='activity' AND status='active'),
 (SELECT count(*) FROM user_files WHERE user_id=a.user_id AND file_type='activity' AND status='archived')
 FROM activities a JOIN user_files f ON f.id=a.file_id AND f.user_id=a.user_id AND f.parent_id=a.id
 WHERE a.user_id=$1 AND f.status='active' AND a.import_pending_hash IS NULL`, f.user).Scan(&id, &hash, &fileHash, &active, &archived); err != nil {
							t.Fatal(err)
						}
						if i == 0 {
							first = id
						}
						if first != id || hash != fmt.Sprintf("%x", sha256.Sum256(raw)) || fileHash != hash || active != 1 || archived != i {
							t.Fatalf("import %d: same activity %t, activity hash %s, linked hash %s, active %d, archived %d", i, first == id, hash, fileHash, active, archived)
						}
						if way == "strava" && i == 1 && strategy == importer.StrategyReplaceAll {
							f.importRecordingRow(t, strategy, "", nil, 0, false)
							f.importRecordingRow(t, strategy, "unreadable.gpx", []byte("invalid"), 1, false)
						}
						if _, got, err := f.h.loadOriginalActivityFile(ctx, id); err != nil || !bytes.Equal(raw, got) {
							t.Fatalf("read original %d: %v", i, err)
						}
						if _, err := f.h.loadRecomputeOriginal(ctx, id, f.user); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
		}
	}
}

func (f originalDeleteFixture) importRecordingRow(t *testing.T, strategy importer.ConflictStrategy, name string, raw []byte, failures int, replaced bool) {
	t.Helper()
	dir := t.TempDir()
	if name != "" {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	csv := "Activity ID,Activity Date,Activity Name,Activity Type,Filename,Elapsed Time\n" +
		"721,\"Mar 5, 2026, 12:00:00 PM\",Training,Ride," + name + ",45\n"
	if err := os.WriteFile(filepath.Join(dir, "activities.csv"), []byte(csv), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := (&strava.ActivitiesImporter{}).Import(t.Context(), strava.ImportParams{
		Source: strava.NewDirSource(dir), DB: f.db, UserID: f.user, ShadowFS: f.h.ShadowFS, ImportService: f.h.ImportService,
		Options: importer.ImportOptions{ConflictStrategy: strategy},
	})
	checkRecordingCounts(t, result, err, failures, replaced)
}

func checkRecordingCounts(t *testing.T, result *importutil.ImportResult, err error, failures int, replaced bool) {
	t.Helper()
	updates := 0
	if replaced {
		updates = 1
	}
	if err != nil || result == nil || len(result.Errors) != failures || result.Updated != updates || result.Imported+result.Skipped != 1-updates {
		t.Fatalf("expected %d updates and %d errors, got %+v %v", updates, failures, result, err)
	}
}
