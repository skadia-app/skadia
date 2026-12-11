package handler

import (
	"context"
	"math"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The reprocess re-applies the elevation model to the re-parsed altitude
// while the elevation decision is dem, and stores it only with complete
// coverage; on the synthetic hike of recompute_value_totals_test.go.

// dpwTile inserts a synthetic tile like rvtDEMTile over the northern rows
// (0.001° each, 60 = the whole hike, 30 = its northern part) and returns a
// function that removes it.
func dpwTile(t *testing.T, e *rvtEnv, elevation float64, rows int) func() {
	t.Helper()
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(60, $2::int, $3::float8, $4::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $5::float8, NULL))
		RETURNING rid`,
		"lidar_dpw_"+uuid.NewString()[:8], rows, rvtLng0-0.01, rvtLat0+0.05, elevation).Scan(&rid); err != nil {
		t.Fatalf("insert synthetic raster tile: %v", err)
	}
	removed := false
	remove := func() {
		if !removed {
			removed = true
			_, _ = e.pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
		}
	}
	t.Cleanup(remove)
	return remove
}

// dpwRecordedKept fails unless every stored row carries the recorded
// altitude of the hike (the FIT file stores it in 0.2 m steps) and none the
// tile's value.
func (e *rvtEnv) dpwRecordedKept(id string, tile float64) {
	e.t.Helper()
	pts, _ := rvtTrack()
	rows, err := e.pool.Query(e.ctx, `SELECT altitude_m FROM activity_streams WHERE activity_id = $1 ORDER BY time`, id)
	if err != nil {
		e.t.Fatalf("read altitudes: %v", err)
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var alt *float64
		if err := rows.Scan(&alt); err != nil {
			e.t.Fatalf("scan altitude: %v", err)
		}
		if alt == nil || math.Abs(*alt-pts[i].alt) > 0.21 {
			e.t.Fatalf("row %d: altitude %s, want the recorded %.2f", i, rvtF(alt), pts[i].alt)
		}
		if math.Abs(*alt-tile) < 0.01 {
			e.t.Fatalf("row %d: altitude %.2f is the tile's value", i, *alt)
		}
		i++
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("read altitudes: %v", err)
	}
	if i != len(pts) {
		e.t.Fatalf("%d stored rows, want %d", i, len(pts))
	}
}

func (e *rvtEnv) dpwQueued(id string) bool {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).Scan(&n); err != nil {
		e.t.Fatalf("read recompute queue: %v", err)
	}
	return n == 1
}

// A reprocess over partial coverage stores the recorded altitude on every
// row and the dem decision falls back to the file value; with full
// coverage again the model is re-applied and the fallback cleared. Each
// stream rewrite of a dem activity queues the derived recompute.
func TestDEMParsedWriters_ReprocessCoverage(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	const demElev, halfElev = 830.0, 833.3 // 833.3 is no multiple of the file's 0.2 m

	removeFull := dpwTile(t, e, demElev, 60)
	if _, _, err := e.h.DB.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}
	if alt := e.firstAltitude(id); alt != demElev {
		t.Fatalf("after apply: altitude %.2f, want DEM %.2f", alt, demElev)
	}
	removeFull()

	removeHalf := dpwTile(t, e, halfElev, 30)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	e.reprocess(id, "streams")
	e.dpwRecordedKept(id, halfElev)
	fb, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(fb.Source) != "dem" || rvtStr(fb.Origin) != "user" || rvtStr(fb.Reason) != "dem_unavailable" || rvtStr(fb.Review) != "open" {
		t.Fatalf("partial coverage: decision %s/%s reason %s review %s, want user dem dem_unavailable open",
			rvtStr(fb.Source), rvtStr(fb.Origin), rvtStr(fb.Reason), rvtStr(fb.Review))
	}
	if c := e.cols(id); !rvtNear(c.GainM, 300, 1e-6) || !rvtNear(c.LossM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		t.Fatalf("partial coverage: gain %s loss %s mirror %s, want the file 300/300 device", rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource))
	}
	if !e.dpwQueued(id) {
		t.Fatal("partial coverage: derived recompute not queued")
	}

	removeHalf()
	dpwTile(t, e, demElev, 60)
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)
	e.reprocess(id, "streams")
	if alt := e.firstAltitude(id); alt != demElev {
		t.Fatalf("coverage back: altitude %.2f, want DEM %.2f", alt, demElev)
	}
	back, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(back.Source) != "dem" || back.Reason != nil && *back.Reason == "dem_unavailable" || rvtStr(back.Review) != "acknowledged" {
		t.Fatalf("coverage back: decision %s reason %s review %s", rvtStr(back.Source), rvtStr(back.Reason), rvtStr(back.Review))
	}
	if c := e.cols(id); rvtStr(c.ElevationSource) != "dem" {
		t.Fatalf("coverage back: mirror %s, want dem", rvtStr(c.ElevationSource))
	}
	if !e.dpwQueued(id) {
		t.Fatal("coverage back: derived recompute not queued")
	}
}

// A dem decision stored as the fallback (a restore without coverage) is
// turned into elevation model altitude by the next reprocess with
// coverage.
func TestDEMParsedWriters_RestoredFallbackReapplied(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	const demElev = 830.0

	if err := e.h.DB.RecordDEMFallbackDecision(e.ctx, id); err != nil {
		t.Fatalf("RecordDEMFallbackDecision: %v", err)
	}
	fb, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(fb.Source) != "dem" || rvtStr(fb.Reason) != "dem_unavailable" {
		t.Fatalf("fallback: decision %s reason %s", rvtStr(fb.Source), rvtStr(fb.Reason))
	}

	dpwTile(t, e, demElev, 60)
	e.reprocess(id, "streams")
	if alt := e.firstAltitude(id); alt != demElev {
		t.Fatalf("altitude %.2f, want DEM %.2f", alt, demElev)
	}
	r, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(r.Source) != "dem" || rvtStr(r.Origin) != "user" || rvtStr(r.Reason) == "dem_unavailable" {
		t.Fatalf("decision %s/%s reason %s, want user dem without the fallback", rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Reason))
	}
	if c := e.cols(id); rvtStr(c.ElevationSource) != "dem" || r.Applied == nil || !rvtNear(c.GainM, *r.Applied, 1e-6) {
		t.Fatalf("gain %s (applied %s) mirror %s, want the dem candidate", rvtF(c.GainM), rvtF(r.Applied), rvtStr(c.ElevationSource))
	}
}
