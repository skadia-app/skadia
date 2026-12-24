package dataimport

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// An export of an earlier version still contains a column that is gone. Its
// samples are restored, and their daily values are available at once.
func TestImportSkipsRemovedMonitoringColumn(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	src := openZipSource(t, buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"health_monitoring_samples": {"user_id", "ts", "stress", "body_battery", "body_battery_delta"},
		},
		extraFiles: map[string][]byte{
			"data/health/health_monitoring_samples.json": []byte(`[{"user_id":"x","ts":"2019-05-01T12:00:00Z","stress":20,"body_battery":50,"body_battery_delta":7}]`),
		},
	}))
	result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: src, TargetUserID: userID})
	if err != nil || len(result.Errors) > 0 {
		t.Fatalf("import: %+v, %v", result, err)
	}
	day := time.Date(2019, 5, 1, 0, 0, 0, 0, time.UTC)
	days, err := (&database.DB{Pool: pool}).GetMonitoringDaily(t.Context(), userID, day, day)
	if err != nil || len(days) != 1 || days[0].Stress == nil || *days[0].Stress != 20 || days[0].BodyBattery == nil || *days[0].BodyBattery != 50 {
		t.Errorf("daily values %+v, %v", days, err)
	}
}
