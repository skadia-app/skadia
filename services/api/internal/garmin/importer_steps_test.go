package garmin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func healthJSONUser(t *testing.T) ImportParams {
	t.Helper()
	pool := testdb.Open(t)
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,display_name,timezone) VALUES ($1,$2,$3,'Health','America/New_York')`, id, "json_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"health_readiness_scores", "health_training_load", "health_daily_summary", "health_weight_entries", "health_blood_pressure", "health_sleep", "health_snapshots"} {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id=$1", id); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id); err != nil {
			t.Error(err)
		}
	})
	return ImportParams{DB: &database.DB{Pool: pool}, UserID: id}
}

func runJSONArchive(t *testing.T, p ImportParams, files map[string]string) []string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p.Source = NewDirSource(dir)
	registry := NewRegistry()
	registry.Register(&StepsImporter{})
	detected := registry.Detect(p.Source)
	if len(detected) != 1 || !detected[0].Available {
		t.Fatalf("health archive not detected: %+v", detected)
	}
	errs, err := registry.RunModules(t.Context(), nil, p)
	if err != nil {
		t.Fatal(err)
	}
	return errs
}

const (
	udsFile      = "DI_CONNECT/DI-Connect-Aggregator/UDSFile_A.json"
	weightFile   = "DI_CONNECT/DI-Connect-Wellness/1_userBioMetrics.json"
	loadFile     = "DI_CONNECT/DI-Connect-Metrics/MetricsAcuteTrainingLoad_"
	hydrationLog = "DI_CONNECT/DI-Connect-Aggregator/HydrationLogFile_A.json"
)

// A complete older export must not undo a newer partial one.
func TestStepsImporter_NewerExportWins(t *testing.T) {
	newer := map[string]string{weightFile: `[
 {"weight":{"weight":70100,"timestampGMT":"2026-05-01T06:00:00.0"}},
 {"weight":{"weight":70300,"timestampGMT":"2026-06-01T06:00:00.0"}}]`}
	older := map[string]string{
		weightFile: `[{"weight":{"weight":70500,"timestampGMT":"2026-05-01T06:00:00.0"}}]`,
		udsFile:    `[{"calendarDate":"2026-05-03","totalSteps":5000},{"calendarDate":"2999-01-01"}]`,
	}
	for _, order := range [][]map[string]string{{older, newer, older}, {newer, older, newer}} {
		p := healthJSONUser(t)
		for _, archive := range order {
			if errs := runJSONArchive(t, p, archive); len(errs) > 0 {
				t.Fatal(errs)
			}
		}
		weights, err := p.DB.GetHealthWeight(t.Context(), p.UserID, "2026-05-01T06:00:00Z", "2026-05-01T06:00:00Z")
		if err != nil || len(weights) != 1 || weights[0].WeightG != 70100 {
			t.Errorf("weights: %+v %v", weights, err)
		}
	}
}

func TestExportState(t *testing.T) {
	now := time.Date(2026, 6, 20, 1, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ file, body, want string }{
		"summary":            {udsFile, `[{"calendarDate":"2026-06-01"},{"calendarDate":"2026-06-03"},{"calendarDate":"2026-06-02"}]`, "2026-06-03"},
		"after the import":   {udsFile, `[{"calendarDate":"2026-06-01"},{"calendarDate":"2026-06-21"}]`, "2026-06-01"},
		"epoch":              {loadFile + "A.json", `[{"calendarDate":1000000000000}]`, "2001-09-09"},
		"weight":             {weightFile, `[{"weight":{"timestampGMT":"2026-06-04T05:00:00.0"}},{"weight":{"date":[2026,6,5]}},{"x":1}]`, "2026-06-05"},
		"snapshot":           {"DI-Connect-Wellness/A_wellnessActivities.json", `[{"startTimestampGMT":"2026-06-06T05:00:00.0"}]`, "2026-06-06"},
		"pressure":           {"DI-Connect-Wellness/BloodPressureFile_A.json", `[{"metaData":{"calendarDate":[2026,6,7,8,0,0]}}]`, "2026-06-07"},
		"fitness age":        {"DI-Connect-Wellness/A_fitnessAgeData.json", `[{"asOfDateGmt":"2026-06-08T00:00:00.0"}]`, "2026-06-08"},
		"unreadable records": {udsFile, `[{"calendarDate":7},{"calendarDate":"2026-06-01"},3]`, "2026-06-01"},
		"nothing":            {udsFile, `[]`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := exportState(t.Context(), NewDirSource(dir), now); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// West of UTC the evening of a day already has the next date in GMT.
func TestExportStateFollowsTheAccountDay(t *testing.T) {
	losAngeles, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for file, body := range map[string]string{
		udsFile:    `[{"calendarDate":"2026-06-15"}]`,
		weightFile: `[{"weight":{"timestampGMT":"2026-06-16T01:00:00.0"}}]`,
		"DI-Connect-Wellness/A_wellnessActivities.json": `[{"startTimestampGMT":"2026-06-16T02:00:00.0"}]`,
		"DI-Connect-Wellness/A_fitnessAgeData.json":     `[{"asOfDateGmt":"2026-06-16T00:00:00.0"}]`,
	} {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 6, 20, 1, 0, 0, 0, losAngeles)
	if got := exportState(t.Context(), NewDirSource(dir), now); got != "2026-06-15" {
		t.Errorf("state %q, want 2026-06-15", got)
	}
	// A manual weight names only its day, although it is written as midnight.
	manual := `[{"weight":{"date":"2026-06-17T00:00:00.0","sourceType":"MANUAL"}}]`
	if err := os.WriteFile(filepath.Join(dir, weightFile), []byte(manual), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := exportState(t.Context(), NewDirSource(dir), now); got != "2026-06-17" {
		t.Errorf("state %q, want 2026-06-17", got)
	}
}

func TestStepsImporter_DetectEachPartialArchive(t *testing.T) {
	registry := NewRegistry()
	registry.Register(&StepsImporter{})
	for _, path := range []string{
		"DI-Connect-Aggregator/UDSFile_A.json",
		"DI-Connect-Wellness/A_sleepData.json",
		"DI-Connect-Wellness/A_wellnessActivities.json",
		"DI-Connect-Wellness/A_userBioMetrics.json",
		"DI-Connect-Wellness/BloodPressureFile_A.json",
		"DI-Connect-Wellness/A_fitnessAgeData.json",
		"DI-Connect-Metrics/TrainingReadinessDTO_A.json",
		"DI-Connect-Metrics/MetricsAcuteTrainingLoad_A.json",
	} {
		for _, prefix := range []string{"", "DI_CONNECT/"} {
			dir := t.TempDir()
			name := filepath.Join(dir, prefix+path)
			if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(`[{}]`), 0600); err != nil {
				t.Fatal(err)
			}
			detected := registry.Detect(NewDirSource(dir))
			if len(detected) != 1 || !detected[0].Available || detected[0].ItemCount != 1 {
				t.Errorf("%s: %+v", prefix+path, detected)
			}
		}
	}
}

func TestExportLocalClockTransitions(t *testing.T) {
	for _, tc := range []struct{ zone, local, wantUTC string }{
		{"America/New_York", "2026-11-01T01:30:00", "2026-11-01T05:30:00Z"},
		{"America/New_York", "2026-11-01T01:30:00-05:00", "2026-11-01T06:30:00Z"},
		{"America/New_York", "2026-03-08T02:30:00.125", "2026-03-08T07:30:00.125Z"},
		{"Europe/Berlin", "2026-10-25T02:30:00", "2026-10-25T00:30:00Z"},
		{"Europe/Berlin", "2026-03-29T02:30:00", "2026-03-29T01:30:00Z"},
		{"Europe/Berlin", "2026-03-29T03:00:00", "2026-03-29T01:00:00Z"},
		{"Australia/Lord_Howe", "2026-10-04T02:15:00", "2026-10-03T15:45:00Z"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseExportInstant(tc.local, loc)
		if err != nil || got.Format(time.RFC3339Nano) != tc.wantUTC {
			t.Errorf("%s in %s: %v, %v, want %s", tc.local, tc.zone, got, err, tc.wantUTC)
		}
	}
}
