package database

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The sidecar UPDATE must contain every column listed here; a column that
// silently drops out of the builder fails this test.
var wantSidecarColumns = []string{
	"parsed_sport_type", "parsed_sub_type", "started_at", "source", "ended_at", "elapsed_time_s",
	"moving_time_s", "distance_m", "elevation_gain_m", "elevation_loss_m", "max_elevation_m",
	"min_elevation_m", "avg_speed_ms", "max_speed_ms", "avg_heart_rate", "max_heart_rate",
	"avg_cadence", "total_calories", "avg_temperature_c",
}

var wantSidecarSportColumns = []string{
	"sport_type", "sub_type", "fit_sport_id", "fit_sub_sport_id",
	"is_indoor", "is_electric", "is_virtual", "is_commute",
}

func TestSidecarMetricsUpdateContainsEveryAllowedColumn(t *testing.T) {
	data := &model.ActivityData{SportType: "cycling", StartedAt: time.Now().UTC()}
	query, args := buildSidecarMetricsUpdateSQL("id-1", data, SidecarMetricsOptions{IncludeSportAndModifiers: true, ManualEntry: true})
	for _, col := range append(append([]string{}, wantSidecarColumns...), wantSidecarSportColumns...) {
		if !strings.Contains(query, ", "+col+" = ") && !strings.Contains(query, "SET "+col+" = ") {
			t.Errorf("sidecar update misses column %s: %s", col, query)
		}
	}
	for _, col := range []string{"tss", "has_gps", "start_location", "source_device", "workout_feel", "total_cycles"} {
		if strings.Contains(query, col+" =") {
			t.Errorf("sidecar update writes %s", col)
		}
	}
	if !strings.Contains(query, "is_manual_entry = true") {
		t.Error("manual entry flag not written")
	}
	if strings.Contains(query, "$"+strconv.Itoa(len(args)+1)) || !strings.Contains(query, "$"+strconv.Itoa(len(args))) {
		t.Errorf("placeholders do not match %d args: %s", len(args), query)
	}

	query, _ = buildSidecarMetricsUpdateSQL("id-1", data, SidecarMetricsOptions{})
	for _, col := range wantSidecarSportColumns {
		if strings.Contains(query, ", "+col+" = ") {
			t.Errorf("metrics-only sidecar update writes %s", col)
		}
	}
}

func TestUpdateSidecarActivityMetricsKeepsColumnsWithoutSidecarData(t *testing.T) {
	db, _, activityID := activityMetricsTestSetup(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tss = 55, total_cycles = 7, has_gps = true,
		source_device = 'dev', is_manual_entry = false, avg_heart_rate = 120, moving_time_s = 900,
		fit_sport_id = 3, elapsed_time_s = 1800 WHERE id = $1`, activityID); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC().Truncate(time.Second)
	data := &model.ActivityData{
		SportType: "running", StartedAt: started, AvgHeartRate: 130,
	}
	opts := SidecarMetricsOptions{IncludeSportAndModifiers: true, ManualEntry: true}
	if err := db.UpdateSidecarActivityMetrics(ctx, activityID, data, opts); err != nil {
		t.Fatalf("UpdateSidecarActivityMetrics: %v", err)
	}
	var tss float64
	var cycles *int64
	var gps, manual bool
	var dev *string
	var hr float64
	var moving, elapsed int
	var fitSport *int16
	var ended *time.Time
	if err := db.Pool.QueryRow(ctx, `SELECT tss, total_cycles, has_gps, source_device, is_manual_entry, avg_heart_rate,
		moving_time_s, elapsed_time_s, fit_sport_id, ended_at FROM activities WHERE id = $1`, activityID).
		Scan(&tss, &cycles, &gps, &dev, &manual, &hr, &moving, &elapsed, &fitSport, &ended); err != nil {
		t.Fatal(err)
	}
	if tss != 55 || cycles == nil || *cycles != 7 || !gps || dev == nil || *dev != "dev" {
		t.Fatalf("columns outside the sidecar were rewritten: tss=%v cycles=%v gps=%v dev=%v", tss, cycles, gps, dev)
	}
	if hr != 130 || moving != 900 || elapsed != 1800 || ended == nil {
		t.Fatalf("sidecar/keep columns wrong: hr=%v moving=%d elapsed=%d ended=%v", hr, moving, elapsed, ended)
	}
	if !manual {
		t.Fatal("manual entry flag not restored")
	}
	if fitSport != nil {
		t.Fatalf("fit_sport_id = %v, want NULL after sport rewrite", *fitSport)
	}
}
