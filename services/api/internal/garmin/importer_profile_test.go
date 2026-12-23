package garmin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestProfileImporter_FTP covers which FTP goes where. The biometric profile
// holds the one for running, the power zones name the sport.
func TestProfileImporter_FTP(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	const bio, power = "100_userBioMetricProfileData.json", "powerZones.json"
	const both = `[{"sport":"RUNNING","functionalThresholdPower":380},{"sport":"CYCLING","functionalThresholdPower":250}]`

	for name, tc := range map[string]struct {
		stored  int // FTP of the profile before the import, 0 for none
		files   map[string]string
		running int
		profile int
		review  string
		failed  int
	}{
		"running value only":                   {0, map[string]string{bio: `[{"functionalThresholdPower":371.8}]`}, 371, 0, "", 0},
		"both sports":                          {0, map[string]string{bio: `[{"functionalThresholdPower":371.8}]`, power: both}, 380, 250, "", 0},
		"power zones only":                     {0, map[string]string{power: both}, 380, 250, "", 0},
		"profile holds the running value":      {371, map[string]string{bio: `[{"functionalThresholdPower":371.8}]`, power: both}, 380, 250, "", 0},
		"without biometric profile":            {380, map[string]string{power: both}, 380, 380, "380 W ≠ 250 W", 0},
		"running value stored, none to put in": {371, map[string]string{bio: `[{"functionalThresholdPower":371.8}]`}, 371, 371, "371 W", 0},
		"own value":                            {265, map[string]string{bio: `[{"functionalThresholdPower":371.8}]`, power: both}, 380, 265, "265 W ≠ 250 W", 0},
		"own value, no cycling value":          {265, map[string]string{bio: `[{"functionalThresholdPower":371.8}]`}, 371, 265, "265 W", 0},
		"impossible value":                     {0, map[string]string{bio: `[{"functionalThresholdPower":3000000000}]`, power: both}, 380, 250, "", 1},
		"unreadable biometric profile":         {0, map[string]string{bio: `{`, power: both}, 380, 250, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			user := uuid.NewString()
			if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email, ftp_w) VALUES ($1, $2, $3, NULLIF($4, 0))`,
				user, "ftp_"+user[:8], user+"@example.test", tc.stored); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user); err != nil {
					t.Error(err)
				}
			})
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "DI_CONNECT", "DI-Connect-Wellness"), 0o755); err != nil {
				t.Fatal(err)
			}
			for file, body := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, "DI_CONNECT", "DI-Connect-Wellness", file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			src := NewDirSource(dir)
			if ok, _, err := (&ProfileImporter{}).Detect(src); err != nil || !ok {
				t.Fatalf("detected %v, error %v", ok, err)
			}
			for range 2 { // a second import changes nothing
				result, err := (&ProfileImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: user, Source: src})
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Errors) != tc.failed || result.Imported != 1 {
					t.Errorf("imported %d with errors %q, want 1 with %d errors", result.Imported, result.Errors, tc.failed)
				}
				review := ""
				for _, note := range result.Review {
					review += fmt.Sprint(note.Names[0])
				}
				if review != tc.review {
					t.Errorf("review %q, want %q", review, tc.review)
				}
				profile, err := db.GetUserProfile(t.Context(), user)
				if err != nil {
					t.Fatal(err)
				}
				got := 0
				if profile.FtpW != nil {
					got = *profile.FtpW
				}
				if got != tc.profile {
					t.Errorf("FTP of the profile = %d, want %d", got, tc.profile)
				}
				zones, err := db.GetTrainingZones(t.Context(), user, nil, nil)
				if err != nil || len(zones) != 1 || zones[0].Sport != model.FITSportRunning || *zones[0].FunctionalThresholdPower != int32(tc.running) {
					t.Fatalf("zones %+v, error %v, want %d W for running", zones, err, tc.running)
				}
			}
		})
	}
}

// One unusable field must not cost the others.
func TestProfileImporter_InvalidBirthDate(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`, user, "birth_"+user[:8], user+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user); err != nil {
			t.Error(err)
		}
	})
	dir := t.TempDir()
	for file, body := range map[string]string{
		"DI-Connect-User/user_profile.json":                     `{"gender":"FEMALE","birthDate":"1990-13-01"}`,
		"DI-Connect-Wellness/100_userBioMetricProfileData.json": `[{"height":172,"weight":64000,"lactateThresholdHeartRate":168}]`,
		"DI-Connect-Wellness/powerZones.json":                   `[{"sport":"CYCLING","functionalThresholdPower":240}]`,
	} {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := (&ProfileImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: user, Source: NewDirSource(dir)})
	if err != nil || len(result.Errors) != 1 || result.Imported != 1 {
		t.Fatalf("result %+v, error %v, want one error and the profile", result, err)
	}
	p, err := db.GetUserProfile(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	if p.BirthDate != nil || p.Gender != "female" || p.HeightCm == nil || *p.HeightCm != 172 || p.WeightKg == nil || *p.WeightKg != 64 || p.LthrBpm == nil || *p.LthrBpm != 168 || p.FtpW == nil || *p.FtpW != 240 {
		t.Errorf("profile %+v, want everything but the birth date", p)
	}
}
