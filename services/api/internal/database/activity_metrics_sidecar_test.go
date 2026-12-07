package database

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSidecarMetricsUpdateOnlyTouchesSidecarColumns(t *testing.T) {
	data := &model.ActivityData{SportType: "cycling", StartedAt: time.Now().UTC(), MovingTimeS: 10}
	query, args := buildSidecarMetricsUpdateSQL("id-1", data, true)
	for _, col := range []string{"total_cycles", "tss", "has_gps", "start_location", "source_device", "is_manual_entry", "workout_id"} {
		if strings.Contains(query, col+" =") {
			t.Errorf("sidecar update writes %s", col)
		}
	}
	for _, col := range []string{"moving_time_s =", "avg_heart_rate =", "sport_type =", "is_indoor ="} {
		if !strings.Contains(query, col) {
			t.Errorf("sidecar update misses %s", col)
		}
	}
	if args[0] != "id-1" {
		t.Fatalf("$1 = %v", args[0])
	}
	if strings.Contains(query, "$"+strconv.Itoa(len(args)+1)) {
		t.Fatalf("placeholder beyond %d args: %s", len(args), query)
	}
}

func TestUpdateSidecarActivityMetricsKeepsColumnsWithoutSidecarData(t *testing.T) {
	db, _, activityID := activityMetricsTestSetup(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tss = 55, total_cycles = 7, has_gps = true,
		source_device = 'dev', is_manual_entry = true, avg_heart_rate = 120 WHERE id = $1`, activityID); err != nil {
		t.Fatal(err)
	}
	data := &model.ActivityData{
		SportType: "running", StartedAt: time.Now().UTC().Truncate(time.Second),
		MovingTimeS: 1700, AvgHeartRate: 130,
	}
	if err := db.UpdateSidecarActivityMetrics(ctx, activityID, data, true); err != nil {
		t.Fatalf("UpdateSidecarActivityMetrics: %v", err)
	}
	var tss float64
	var cycles *int64
	var gps, manual bool
	var dev *string
	var hr float64
	var moving int
	if err := db.Pool.QueryRow(ctx, `SELECT tss, total_cycles, has_gps, source_device, is_manual_entry, avg_heart_rate, moving_time_s
		FROM activities WHERE id = $1`, activityID).Scan(&tss, &cycles, &gps, &dev, &manual, &hr, &moving); err != nil {
		t.Fatal(err)
	}
	if tss != 55 || cycles == nil || *cycles != 7 || !gps || dev == nil || *dev != "dev" || !manual {
		t.Fatalf("columns outside the sidecar were rewritten: tss=%v cycles=%v gps=%v dev=%v manual=%v", tss, cycles, gps, dev, manual)
	}
	if hr != 130 || moving != 1700 {
		t.Fatalf("sidecar columns not written: hr=%v moving=%d", hr, moving)
	}
}
