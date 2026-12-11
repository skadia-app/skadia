package importer

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// On import the parsed totals are applied before the stream enrichment:
// with the device under-counting the distance, the decision rows exist
// (with the parser's origins) when the climbs are detected, so the climbs
// lie on the effective (gps) cumulative distance, also when lift detection
// re-evaluates the totals in between.
func TestImportValueDecisions_StreamEnrichmentReadsEffectiveValues(t *testing.T) {
	for _, lifts := range []bool{false, true} {
		name := "lifts disabled"
		if lifts {
			name = "lifts enabled"
		}
		t.Run(name, func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(true)
			e.exec(`
				UPDATE user_enrichment_settings
				SET enable_lift_detection = $2, enable_ascent_detection = true, enable_stop_detection = true
				WHERE user_id = $1`, e.user, lifts)
			start := ivStart.Add(72 * time.Hour)
			ref := ivReference(t, start)
			fileDist := ref.GPS * 0.5
			data := e.hikeData(start, ref, fileDist, "iv-"+uuid.NewString())
			// The device stream under-counts like the session total.
			for i := range data.Streams {
				data.Streams[i].DistanceM = new(*data.Streams[i].DistanceM * 0.5)
			}
			data.TotalsOrigins = model.TotalsOrigins{
				Distance: model.OriginParserDerived, Elevation: model.OriginDeviceSession, MovingTime: model.OriginStreamMin,
			}
			id, status := e.importNew(data, "")
			if status != "created" {
				t.Fatalf("status = %s, want created", status)
			}

			r, ok := e.row(id, valuecheck.MetricDistance)
			if !ok || ivStr(r.Source) != "gps" || ivStr(r.Origin) != "auto" {
				t.Fatalf("distance row = %+v (exists %v), want auto gps", r, ok)
			}
			if !ivNear(r.FileValue, fileDist, 1e-6) || ivStr(r.FileOrigin) != "parser_derived" {
				t.Fatalf("distance file value %v origin %s, want %.3f parser_derived", r.FileValue, ivStr(r.FileOrigin), fileDist)
			}
			if mt, ok := e.row(id, valuecheck.MetricMovingTime); !ok || ivStr(mt.FileOrigin) != "stream_min" {
				t.Fatalf("moving time file origin %s, want stream_min (the parser's)", ivStr(mt.FileOrigin))
			}

			// The climb to the half-way summit ends near half the walked
			// distance on the effective cumulative; on the stored device
			// distance it would end near a quarter.
			var n int
			var firstEnd *float64
			if err := e.db.Pool.QueryRow(e.ctx, `
				SELECT count(*), min(end_distance_m) FILTER (WHERE climb_number = 1)
				FROM activity_climbs WHERE activity_id = $1`, id).Scan(&n, &firstEnd); err != nil {
				t.Fatal(err)
			}
			if n == 0 || firstEnd == nil || *firstEnd < 0.4*ref.GPS {
				t.Fatalf("%d climbs, first ends at %v, want near %.0f m (effective)", n, firstEnd, 0.5*ref.GPS)
			}
		})
	}
}
