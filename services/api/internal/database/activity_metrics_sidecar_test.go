package database

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The sidecar UPDATE must contain every column listed here; a column that
// silently drops out of the builder fails this test.
var wantSidecarColumns = []string{
	"parsed_sport_type", "parsed_sub_type", "started_at", "source", "ended_at", "elapsed_time_s", "timer_time_s",
	"max_elevation_m", "min_elevation_m", "avg_heart_rate", "max_heart_rate",
	"avg_cadence", "total_calories", "avg_temperature_c",
}

// The governed totals go through the totals write path, never through the
// sidecar UPDATE.
var governedSidecarColumns = []string{
	"moving_time_s", "distance_m", "elevation_gain_m", "elevation_loss_m", "avg_speed_ms", "max_speed_ms",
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
	for _, col := range append([]string{"tss", "has_gps", "start_location", "source_device", "workout_feel", "total_cycles"}, governedSidecarColumns...) {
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
		fit_sport_id = 3, elapsed_time_s = 1800, ended_at = started_at + interval '30 minutes' WHERE id = $1`, activityID); err != nil {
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

// A sidecar's totals go through the totals write path: the totals it
// carries become the file values (and the columns), the ones it omits keep
// their stored file values, and the decision rows record them.
func TestUpdateSidecarActivityMetricsRoutesTotalsThroughWritePath(t *testing.T) {
	db, _, activityID := activityMetricsTestSetup(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET original_file_format = 'manual',
		distance_m = 4000, moving_time_s = 900, elevation_gain_m = 50, elevation_loss_m = 40,
		avg_speed_ms = 4.4, max_speed_ms = 7.5, elapsed_time_s = 1000 WHERE id = $1`, activityID); err != nil {
		t.Fatal(err)
	}
	data := &model.ActivityData{SportType: "running", StartedAt: time.Now().UTC().Truncate(time.Second),
		DistanceM: 5000, ElevationGainM: 60}
	if err := db.UpdateSidecarActivityMetrics(ctx, activityID, data, SidecarMetricsOptions{ManualEntry: true, Bulk: true}); err != nil {
		t.Fatalf("UpdateSidecarActivityMetrics: %v", err)
	}
	var bulk bool
	if err := db.Pool.QueryRow(ctx, `SELECT bulk FROM activity_derived_recompute_queue WHERE activity_id=$1`, activityID).Scan(&bulk); err != nil || !bulk {
		t.Fatalf("sidecar bulk priority: %v, %v", bulk, err)
	}
	var dist, gain, loss, avg, mx float64
	var moving int
	if err := db.Pool.QueryRow(ctx, `SELECT distance_m, elevation_gain_m, elevation_loss_m, avg_speed_ms, max_speed_ms, moving_time_s
		FROM activities WHERE id = $1`, activityID).Scan(&dist, &gain, &loss, &avg, &mx, &moving); err != nil {
		t.Fatal(err)
	}
	if dist != 5000 || gain != 60 || loss != 40 || moving != 900 || mx != 7.5 {
		t.Fatalf("columns dist=%v gain=%v loss=%v moving=%v max=%v, want 5000/60/40/900/7.5", dist, gain, loss, moving, mx)
	}
	if avg != 4.4 {
		t.Fatalf("avg speed %v, want the kept file value 4.4", avg)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read only
	rows, err := loadValueRowsForUpdate(ctx, tx, activityID)
	if err != nil {
		t.Fatal(err)
	}
	d, e, m := rows[valuecheck.MetricDistance], rows[valuecheck.MetricElevation], rows[valuecheck.MetricMovingTime]
	if !d.Exists || !vtNear(d.FileValue, 5000) || !vtNear(d.FileMaxSpeedMS, 7.5) {
		t.Fatalf("distance row %+v, want file value 5000 and file max speed 7.5", d)
	}
	if !e.Exists || !vtNear(e.FileValue, 60) || !vtNear(e.FileLossValue, 40) {
		t.Fatalf("elevation row %+v, want file gain 60 and the kept loss 40", e)
	}
	if !m.Exists || !vtNear(m.FileValue, 900) {
		t.Fatalf("moving time row %+v, want the kept file value 900", m)
	}
}

// The sidecar column list never names a governed total, whatever options it
// is built with: those go through ApplyActivityTotalsTx.
func TestSidecarMetricColumnsExcludeGovernedTotals(t *testing.T) {
	data := &model.ActivityData{SportType: "running", DistanceM: 1, ElevationGainM: 1, ElevationLossM: 1,
		MovingTimeS: 1, AvgSpeedMS: 1, MaxSpeedMS: 1}
	for _, opts := range []SidecarMetricsOptions{{}, {IncludeSportAndModifiers: true, ManualEntry: true}} {
		for _, c := range sidecarMetricColumns(data, opts) {
			if slices.Contains(governedTotalsColumns, c.name) {
				t.Errorf("sidecarMetricColumns writes governed column %q; write it through ApplyActivityTotals", c.name)
			}
		}
	}
}
