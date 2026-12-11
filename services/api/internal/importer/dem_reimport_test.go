package importer

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// A re-import of an activity whose elevation decision is dem re-applies the
// elevation model to the new file's altitude; on the synthetic hike of
// value_totals_import_test.go.

// irdTile inserts a synthetic tile over the northern rows (0.001° each, 60 =
// the whole hike) and returns a function that removes it.
func (e *ivEnv) irdTile(elevation float64, rows int) func() {
	e.t.Helper()
	var rid int
	if err := e.db.Pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(60, $2::int, $3::float8, $4::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $5::float8, NULL))
		RETURNING rid`,
		"lidar_ird_"+uuid.NewString()[:8], rows, ivLng0-0.01, ivLat0+0.05, elevation).Scan(&rid); err != nil {
		e.t.Fatalf("insert synthetic raster tile: %v", err)
	}
	removed := false
	remove := func() {
		if !removed {
			removed = true
			_, _ = e.db.Pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
		}
	}
	e.t.Cleanup(remove)
	return remove
}

// irdAltitudes returns the stored altitude per row in time order.
func (e *ivEnv) irdAltitudes(id string) []float64 {
	e.t.Helper()
	rows, err := e.db.Pool.Query(e.ctx, `SELECT altitude_m FROM activity_streams WHERE activity_id = $1 ORDER BY time`, id)
	if err != nil {
		e.t.Fatalf("read altitudes: %v", err)
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var a float64
		if err := rows.Scan(&a); err != nil {
			e.t.Fatalf("scan altitude: %v", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("read altitudes: %v", err)
	}
	return out
}

func (e *ivEnv) irdMirror(id string) string {
	e.t.Helper()
	var s *string
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT elevation_source FROM activities WHERE id = $1`, id).Scan(&s); err != nil {
		e.t.Fatalf("read mirror: %v", err)
	}
	return ivStr(s)
}

func (e *ivEnv) irdReason(id string) string {
	e.t.Helper()
	var s *string
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT reason_code FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'elevation'`, id).Scan(&s); err != nil {
		e.t.Fatalf("read reason: %v", err)
	}
	return ivStr(s)
}

func TestImportValueDecisions_ReImportReappliesDEM(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ref := ivReference(t, ivStart)
	id, _ := e.importNew(e.hikeData(ivStart, ref, ref.GPS, "ird-a-"+uuid.NewString()), "")
	const demElev = 830.0

	removeFull := e.irdTile(demElev, 60)
	if _, _, err := e.db.ApplyDEMElevation(e.ctx, id, nil); err != nil {
		t.Fatalf("ApplyDEMElevation: %v", err)
	}

	// replace re-imports a different file whose recorded altitude is
	// shifted by shift metres.
	replace := func(shift float64) []float64 {
		t.Helper()
		data := e.hikeData(ivStart, ref, ref.GPS, "ird-"+uuid.NewString())
		var parsed []float64
		for i := range data.Streams {
			data.Streams[i].AltitudeM = new(*data.Streams[i].AltitudeM + shift)
			parsed = append(parsed, *data.Streams[i].AltitudeM)
		}
		if err := ReplaceActivity(e.ctx, e.db, id, data); err != nil {
			t.Fatalf("ReplaceActivity: %v", err)
		}
		if err := e.svc.PostProcess(e.ctx, e.user, id, data, "", "fit", "replacement.fit"); err != nil {
			t.Fatalf("PostProcess: %v", err)
		}
		return parsed
	}

	t.Run("full coverage applies the model to the new file", func(t *testing.T) {
		replace(3)
		alts := e.irdAltitudes(id)
		if len(alts) != ivDurationS+1 || alts[0] != demElev {
			t.Fatalf("%d rows, first altitude %.2f, want %d rows with DEM %.2f", len(alts), alts[0], ivDurationS+1, demElev)
		}
		el, _ := e.row(id, valuecheck.MetricElevation)
		if ivStr(el.Source) != "dem" || ivStr(el.Origin) != "user" || e.irdReason(id) == "dem_unavailable" {
			t.Fatalf("decision %s/%s reason %s, want user dem", ivStr(el.Source), ivStr(el.Origin), e.irdReason(id))
		}
		if m := e.irdMirror(id); m != "dem" {
			t.Fatalf("mirror %q, want dem (the totals saw the applied model)", m)
		}
		if c := e.cols(id); el.Applied == nil || !ivNear(c.GainM, *el.Applied, 1e-6) {
			t.Fatalf("gain %v, want the dem candidate %v", c.GainM, el.Applied)
		}
	})

	t.Run("partial coverage stores the new file's recorded altitude", func(t *testing.T) {
		removeFull()
		const halfElev = 833.3
		e.irdTile(halfElev, 30)
		parsed := replace(5)
		alts := e.irdAltitudes(id)
		if len(alts) != len(parsed) {
			t.Fatalf("%d rows, want %d", len(alts), len(parsed))
		}
		for i := range alts {
			if alts[i] != parsed[i] {
				t.Fatalf("row %d: altitude %.3f, want the recorded %.3f", i, alts[i], parsed[i])
			}
		}
		el, _ := e.row(id, valuecheck.MetricElevation)
		if ivStr(el.Source) != "dem" || ivStr(el.Origin) != "user" || e.irdReason(id) != "dem_unavailable" || ivStr(el.Review) != "open" {
			t.Fatalf("decision %s/%s reason %s review %s, want user dem dem_unavailable open",
				ivStr(el.Source), ivStr(el.Origin), e.irdReason(id), ivStr(el.Review))
		}
		if m := e.irdMirror(id); m != "device" {
			t.Fatalf("mirror %q, want device (file value)", m)
		}
		if c := e.cols(id); !ivNear(c.GainM, ref.Gain, 1e-6) {
			t.Fatalf("gain %v, want the file value %.3f", c.GainM, ref.Gain)
		}
	})
}
