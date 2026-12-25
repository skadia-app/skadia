package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func writeExportFile(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeGarminExport writes a profile and one ride per start.
func writeGarminExport(t *testing.T, dir string, starts []time.Time) {
	t.Helper()
	writeExportFile(t, dir, "DI_CONNECT/DI-Connect-User/user_profile.json", []byte(`{"gender":"FEMALE"}`))
	for i, start := range starts {
		var points strings.Builder
		for p := range 20 {
			fmt.Fprintf(&points, `<trkpt lat="%.4f" lon="20.0"><time>%s</time></trkpt>`,
				10+float64(p)*0.001, start.Add(time.Duration(p)*30*time.Second).Format(time.RFC3339))
		}
		gpx := `<?xml version="1.0"?><gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>cycling</type><trkseg>` +
			points.String() + `</trkseg></trk></gpx>`
		writeExportFile(t, dir, fmt.Sprintf("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_0-_Part%d.zip", i+1),
			zipOf(t, fmt.Sprintf("athlete@example.com_%d.gpx", i+1), []byte(gpx)))
	}
}

// writeStravaExport writes a profile and one ride per start.
func writeStravaExport(t *testing.T, dir string, starts []time.Time) {
	t.Helper()
	writeExportFile(t, dir, "profile.csv", []byte("Athlete ID,First Name,Last Name,Sex\n10001,Test,Rider,Female\n"))
	rows := "Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time,Distance\n"
	for i, start := range starts {
		rows += fmt.Sprintf("%d,%q,Ride,Test ride,,3600,20000\n", 101+i, start.Format("Jan 2, 2006, 3:04:05 PM"))
	}
	writeExportFile(t, dir, "activities.csv", []byte(rows))
}

// startAccountImport starts an import and returns the job ID.
func startAccountImport(t *testing.T, start http.HandlerFunc, provider, userID string, request map[string]any) string {
	t.Helper()
	rec := postJSONAsUser(start, "/api/v1/import/"+provider+"/start", userID, request)
	var resp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); rec.Code != http.StatusAccepted || err != nil || resp.JobID == "" {
		t.Fatalf("start = %d: %s", rec.Code, rec.Body.String())
	}
	return resp.JobID
}

// The modules, the dates and the conflict strategy of a request decide what an
// import from a directory of the server stores. The directory stays.
func TestStartAccountImport_RequestedPart(t *testing.T) {
	pool := fusionTestPool(t)
	root := t.TempDir()
	h := &Handler{
		Config: &HandlerConfig{DeploymentProfile: "full", StorageMode: "local", StorageBackend: "local", ImportAllowedDirs: []string{root}},
		DB:     &database.DB{Pool: pool},
	}
	h.ImportService = importer.NewService(h.DB, nil, nil)
	t.Cleanup(h.ImportService.Close)
	days := make([]time.Time, 4)
	for i := range days {
		days[i] = time.Date(2026, 6, 1+i, 8, 0, 0, 0, time.UTC)
	}

	for provider, tc := range map[string]struct {
		write      func(*testing.T, string, []time.Time)
		start, get http.HandlerFunc
	}{
		"garmin": {writeGarminExport, h.StartGarminImport, h.GetGarminImportJob},
		"strava": {writeStravaExport, h.StartStravaImport, h.GetStravaImportJob},
	} {
		t.Run(provider, func(t *testing.T) {
			ctx := context.Background()
			userID := insertTestUser(t, pool)
			dir := filepath.Join(root, provider)
			tc.write(t, dir, days)
			run := func(request map[string]any) {
				t.Helper()
				request["source_path"] = dir
				jobID := startAccountImport(t, tc.start, provider, userID, request)
				jobs := "/api/v1/import/" + provider + "/jobs/"
				if job := waitForImportJobTerminal(t, tc.get, jobs+"{id}", jobs, userID, jobID); job["status"] != "completed" {
					t.Fatalf("job = %+v", job)
				}
			}
			// check compares the stored days, those without a distance and the profile.
			check := func(step string, stored, withoutDistance []time.Time, withProfile bool) {
				t.Helper()
				rows, err := pool.Query(ctx, `SELECT started_at, COALESCE(distance_m, 0) = 0 FROM activities WHERE user_id = $1 ORDER BY started_at`, userID)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var got, gotWithout []time.Time
				for rows.Next() {
					var start time.Time
					var without bool
					if err := rows.Scan(&start, &without); err != nil {
						t.Fatal(err)
					}
					got = append(got, start)
					if without {
						gotWithout = append(gotWithout, start)
					}
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if !slices.EqualFunc(got, stored, time.Time.Equal) || !slices.EqualFunc(gotWithout, withoutDistance, time.Time.Equal) {
					t.Errorf("%s: activities %v, without distance %v; want %v and %v", step, got, gotWithout, stored, withoutDistance)
				}
				var gender *string
				if err := pool.QueryRow(ctx, `SELECT gender FROM users WHERE id = $1`, userID).Scan(&gender); err != nil {
					t.Fatal(err)
				}
				if (gender != nil) != withProfile {
					t.Errorf("%s: profile imported = %v, want %v", step, gender != nil, withProfile)
				}
			}

			run(map[string]any{"modules": []string{"activities"}, "options": map[string]any{"DateFrom": days[1], "DateTo": days[1]}})
			check("one day", days[1:2], nil, false)

			if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 0 WHERE user_id = $1`, userID); err != nil {
				t.Fatal(err)
			}
			run(map[string]any{"modules": []string{"activities"}, "options": map[string]any{
				"DateFrom": days[1], "DateTo": days[2], "ConflictStrategy": importer.StrategySkip,
			}})
			check("two days, stored ones skipped", days[1:3], days[1:2], false)

			run(map[string]any{})
			check("everything", days, nil, true)

			if _, err := os.Stat(dir); err != nil {
				t.Errorf("directory of the server: %v", err)
			}
		})
	}
}

// Only a Garmin import tells the analytics at its end, and only once its
// result is stored.
func TestStartAccountImport_AnalyticsInvalidation(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	pool := fusionTestPool(t)
	for name, tc := range map[string]struct {
		provider    string
		fails, told bool
	}{
		"garmin":                   {provider: "garmin", told: true},
		"garmin, result not saved": {provider: "garmin", fails: true},
		"strava":                   {provider: "strava"},
	} {
		t.Run(name, func(t *testing.T) {
			userID := insertTestUser(t, pool)
			told := &event.FakeInvalidator{}
			h := &Handler{AnalyticsInvalidator: told, DB: &database.DB{Pool: hookedTestPool(t, queryHook{
				text: "SET status = $2, current_module = NULL", fail: func(string) bool { return tc.fails },
			})}}
			upload, start, export := h.UploadGarminZIPScan, h.StartGarminImport, buildMinimalGarminZip
			if tc.provider == "strava" {
				upload, start, export = h.UploadStravaZIPScan, h.StartStravaImport, buildMinimalStravaZip
			}
			dir := uploadZipScanAsUser(t, upload, "/api/v1/import/"+tc.provider+"/upload-zip-scan", userID, export(t))
			startAccountImport(t, start, tc.provider, userID, map[string]any{"source_path": dir})
			waitForDirRemoved(t, dir) // the last step of a run

			var want []string
			if tc.told {
				want = []string{userID}
			}
			if got := told.CallsCopy(); !slices.Equal(got, want) {
				t.Errorf("told %v, want %v", got, want)
			}
		})
	}
}
