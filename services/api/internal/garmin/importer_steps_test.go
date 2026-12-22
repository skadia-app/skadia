package garmin

import (
	"os"
	"path/filepath"
	"testing"
)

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
