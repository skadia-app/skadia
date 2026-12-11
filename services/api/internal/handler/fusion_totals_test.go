package handler

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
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
