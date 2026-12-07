package enrichment

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// sbPoints is the hike of sePoints stretched to n seconds (stop in the
// middle, one climb and descent); underCount stores half the walked
// distance and a constant 3 m/s device speed.
func sbPoints(n int, underCount bool) (pts []model.StreamPoint, walked float64) {
	stopFrom, stopS := n/2, 600
	north, total := 0.0, 0.0
	var prevE, prevN float64
	pts = make([]model.StreamPoint, 0, n+1)
	for s := 0; s <= n; s++ {
		moving := s < stopFrom || s >= stopFrom+stopS
		if s > 0 && moving {
			north += seSpeed
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		je := 0.3 * math.Sin(float64(s)*1.7)
		jn := 0.3 * math.Cos(float64(s)*1.3)
		lat := seLat0 + (north+jn)/geo.MetersPerDegreeLat
		lng := seLng0 + (east+je)/(geo.MetersPerDegreeLat*math.Cos(seLat0*math.Pi/180))
		alt := 800 + 450*(1-math.Cos(2*math.Pi*float64(s)/float64(n)))
		speed, dist := 0.0, total
		if moving {
			speed = seSpeed
		}
		if underCount {
			speed, dist = 3.0, total*0.5
		}
		pts = append(pts, model.StreamPoint{
			Time: seStart.Add(time.Duration(s) * time.Second), Lat: new(lat), Lng: new(lng), AltitudeM: new(alt),
			SpeedMS: new(speed), DistanceM: new(dist), GpsAccuracyM: new(int16(4)),
			HeartRate: new(int16(120)), PowerW: new(int16(150)), Cadence: new(int16(55)),
		})
	}
	return pts, total
}

// BenchmarkRunStreamEnrichment50k measures the stream enrichment (stops,
// ascents, intervals; lift detection off, as in the derived recompute) of
// a synthetic 50 000-point hike with a file distance and with a gps
// distance, and for the gps one the two stream loads on their own: the
// stored stream (getEnrichmentStream) and the effective one
// (effectiveEnrichmentStream). With lift detection off the stored stream
// only feeds the effective load's decision for a file distance; for a
// derived activity it is the load a single-load path would save.
//
//	scripts/test_db.sh run -- go test ./internal/enrichment/ -run '^$' -bench RunStreamEnrichment50k -benchtime 10x
func BenchmarkRunStreamEnrichment50k(b *testing.B) {
	pool := testdb.Open(b)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	var user string
	name := "stream-bench-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&user); err != nil {
		b.Fatalf("insert user: %v", err)
	}
	b.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, true)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = true`, user); err != nil {
		b.Fatalf("settings: %v", err)
	}

	const n = 50_000
	insert := func(underCount bool) string {
		b.Helper()
		pts, walked := sbPoints(n, underCount)
		fileDistM := walked
		if underCount {
			fileDistM = walked * 0.5
		}
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format, has_gps)
			VALUES ($1, 'hiking', $2, $3, $4, 'fit', true) RETURNING id`,
			user, seStart, seStart.Add(n*time.Second), n).Scan(&id); err != nil {
			b.Fatalf("insert activity: %v", err)
		}
		if err := db.InsertStreams(ctx, id, pts); err != nil {
			b.Fatalf("insert streams: %v", err)
		}
		el := float64(n)
		r := valuecheck.Check(valuecheck.CheckInput{
			Input:    valuecheck.Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time},
			ElapsedS: &el,
		})
		var gain, mt float64
		var loss *float64
		for _, c := range r.Elevation.Candidates {
			if c.Source == valuecheck.SourceRecording {
				gain, loss = c.Value, c.LossValue
			}
		}
		for _, c := range r.MovingTime.Candidates {
			if c.Source == valuecheck.SourceRecording {
				mt = c.Value
			}
		}
		if mt <= 0 {
			b.Fatal("no recording moving time")
		}
		origin := model.OriginDeviceSession
		if _, err := db.ApplyActivityTotals(ctx, id, database.TotalsOptions{File: &database.FileTotals{
			DistanceM: new(fileDistM), ElevationGainM: new(gain), ElevationLossM: loss,
			MovingTimeS: new(mt), AvgSpeedMS: new(fileDistM / mt), MaxSpeedMS: new(3.0),
			Origins: model.TotalsOrigins{Distance: origin, Elevation: origin, MovingTime: origin},
		}}); err != nil {
			b.Fatalf("apply totals: %v", err)
		}
		srcs, err := database.LoadEffectiveStreamSources(ctx, pool, []string{id})
		if err != nil || srcs[id].Derives() != underCount {
			b.Fatalf("sources %+v (%v), derives want %v", srcs[id], err, underCount)
		}
		return id
	}
	settings := StreamEnrichmentSettings{EnableStopDetection: true, EnableAscentDetection: true, EnableIntervalDetection: true}

	for _, c := range []struct {
		name  string
		under bool
	}{{"file", false}, {"gps", true}} {
		id := insert(c.under)
		b.Run(c.name+"/enrichment", func(b *testing.B) {
			for b.Loop() {
				if err := RunStreamEnrichment(ctx, db, user, id, settings); err != nil {
					b.Fatalf("RunStreamEnrichment: %v", err)
				}
			}
		})
		b.Run(c.name+"/raw_load", func(b *testing.B) {
			for b.Loop() {
				if s, err := getEnrichmentStream(ctx, db, id); err != nil || len(s) != n+1 {
					b.Fatalf("getEnrichmentStream: %v %d", err, len(s))
				}
			}
		})
		raw, err := getEnrichmentStream(ctx, db, id)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(c.name+"/effective_load", func(b *testing.B) {
			for b.Loop() {
				if s, err := effectiveEnrichmentStream(ctx, db, id, raw); err != nil || len(s) != n+1 {
					b.Fatalf("effectiveEnrichmentStream: %v %d", err, len(s))
				}
			}
		})
	}
}
