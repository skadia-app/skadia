package garmin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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
