package handler

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestFusionOverrideColumnsExcludeGovernedTotals keeps the governed totals
// and their source mirrors out of the column lists that
// applyFusionMetadataOverrides copies with dynamic SET lists (the write
// guard in package database cannot read those names): the merged
// activity's totals follow the chosen sources through readFusionTotalsColumns
// and the totals write path.
func TestFusionOverrideColumnsExcludeGovernedTotals(t *testing.T) {
	governed := []string{
		"distance_m", "elevation_gain_m", "elevation_loss_m", "moving_time_s",
		"avg_speed_ms", "max_speed_ms", "distance_source", "elevation_source",
	}
	for field, cols := range fieldMapAggregates {
		for _, c := range cols {
			if slices.Contains(governed, c) {
				t.Errorf("fieldMapAggregates[%q] copies governed column %q", field, c)
			}
		}
	}
	for _, c := range sessionOnlyCOALESCECols {
		if slices.Contains(governed, c) {
			t.Errorf("sessionOnlyCOALESCECols copies governed column %q", c)
		}
	}
	// Every field whose governed totals were dropped from fieldMapAggregates
	// still carries them through fieldMapTotals.
	for _, field := range []string{"speed", "altitude", "gps"} {
		if fieldMapTotals[field] == nil {
			t.Errorf("fieldMapTotals has no entry for %q", field)
		}
	}
}

// readFusionTotalsColumns takes the governed totals of each FieldMap field
// from the source chosen for it; the metadata source and "fuse" keep the
// values copied into the merged activity.
func TestReadFusionTotalsColumns_ChosenSources(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	merged := insertMinimalActivity(t, db, userID)
	meta := insertMinimalActivity(t, db, userID)
	altSpeed := insertMinimalActivity(t, db, userID)
	gps := insertMinimalActivity(t, db, userID)
	set := func(id string, dist, avg, maxS, gain, loss float64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			UPDATE activities SET distance_m = $2, avg_speed_ms = $3, max_speed_ms = $4,
				elevation_gain_m = $5, elevation_loss_m = $6 WHERE id = $1`,
			id, dist, avg, maxS, gain, loss); err != nil {
			t.Fatalf("set totals: %v", err)
		}
	}
	set(merged, 1000, 1, 2, 10, 11)
	set(meta, 1000, 1, 2, 10, 11)
	set(altSpeed, 2000, 3, 4, 20, 21)
	set(gps, 3000, 5, 6, 30, 31)

	check := func(name string, ft database.FileTotals, dist, avg, maxS, gain, loss float64) {
		t.Helper()
		got := []*float64{ft.DistanceM, ft.AvgSpeedMS, ft.MaxSpeedMS, ft.ElevationGainM, ft.ElevationLossM}
		want := []float64{dist, avg, maxS, gain, loss}
		for i := range got {
			if got[i] == nil || *got[i] != want[i] {
				t.Fatalf("%s: totals %v, want %v", name, ft, want)
			}
		}
	}

	ft, err := readFusionTotalsColumns(ctx, pool, merged, meta, map[string]string{
		"altitude": altSpeed, "speed": altSpeed, "gps": gps, "hr": gps,
	})
	if err != nil {
		t.Fatalf("readFusionTotalsColumns: %v", err)
	}
	check("chosen sources", ft, 3000, 3, 4, 20, 21)

	ft, err = readFusionTotalsColumns(ctx, pool, merged, meta, map[string]string{
		"gps": "fuse", "altitude": meta, "hr": altSpeed,
	})
	if err != nil {
		t.Fatalf("readFusionTotalsColumns: %v", err)
	}
	check("metadata source and fuse", ft, 1000, 1, 2, 10, 11)
}

// The average cadence of a merged activity leaves out coasting.
func TestRecomputeFusionAggregates_Cadence(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	start := time.Date(2032, 7, 1, 7, 0, 0, 0, time.UTC)
	id := insertMinimalActivity(t, db, insertTestUser(t, pool))
	if err := db.InsertStreams(t.Context(), id, []model.StreamPoint{
		{Time: start, Cadence: new(int16(80))},
		{Time: start.Add(time.Second), Cadence: new(int16(0))},
		{Time: start.Add(2 * time.Second), Cadence: new(int16(90))},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := recomputeFusionAggregates(t.Context(), pool, id); err != nil {
		t.Fatal(err)
	}
	var avg float64
	if err := pool.QueryRow(t.Context(), `SELECT avg_cadence FROM activities WHERE id = $1`, id).Scan(&avg); err != nil {
		t.Fatal(err)
	}
	if avg != 85 {
		t.Errorf("average cadence = %v, want 85", avg)
	}
}

// The average power of a merged activity counts every second once and skips the
// points of devices without power.
func TestRecomputeFusionAggregates_Power(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	start := time.Date(2032, 7, 1, 7, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		points   []model.StreamPoint
		avg, top int
	}{
		"zeros count, missing does not": {
			points: []model.StreamPoint{
				{Time: start, PowerW: new(int16(200)), DistanceM: new(1.0)},
				{Time: start, PowerW: new(int16(0)), DistanceM: new(2.0)},
				{Time: start.Add(time.Second), PowerW: new(int16(0))},
				{Time: start.Add(2 * time.Second), HeartRate: new(int16(140))},
				{Time: start.Add(3 * time.Second), PowerW: new(int16(100))},
			},
			avg: 100, top: 200,
		},
		"nothing but zeros keeps the values of the source": {
			points: []model.StreamPoint{
				{Time: start, PowerW: new(int16(0))}, {Time: start.Add(time.Second), PowerW: new(int16(0))},
			},
			avg: 77, top: 99,
		},
	} {
		t.Run(name, func(t *testing.T) {
			id := insertMinimalActivity(t, db, insertTestUser(t, pool))
			if _, err := pool.Exec(ctx, `UPDATE activities SET avg_power_w = 77, max_power_w = 99 WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if err := db.InsertStreams(ctx, id, c.points); err != nil {
				t.Fatal(err)
			}
			if _, err := recomputeFusionAggregates(ctx, pool, id); err != nil {
				t.Fatal(err)
			}
			var avg, top int
			if err := pool.QueryRow(ctx, `SELECT avg_power_w::int, max_power_w::int FROM activities WHERE id = $1`, id).Scan(&avg, &top); err != nil {
				t.Fatal(err)
			}
			if avg != c.avg || top != c.top {
				t.Errorf("power = %d avg, %d max, want %d, %d", avg, top, c.avg, c.top)
			}
		})
	}
}
