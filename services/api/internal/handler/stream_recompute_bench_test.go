package handler

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Benchmarks of the derived recompute on synthetic hikes at an arbitrary
// synthetic origin.

var srbStart = time.Date(2036, 3, 4, 7, 0, 0, 0, time.UTC)

type srbEnv struct {
	b    *testing.B
	ctx  context.Context
	pool *pgxpool.Pool
	h    *Handler
	user string
}

func newSRBEnv(b *testing.B) *srbEnv {
	b.Helper()
	pool := testdb.Open(b)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	e := &srbEnv{b: b, ctx: ctx, pool: pool,
		h: &Handler{DB: db, PMC: &pmc.Service{DB: db}, BestEfforts: &bestefforts.Service{Store: db}}}
	name := "recompute-bench-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&e.user); err != nil {
		b.Fatalf("insert user: %v", err)
	}
	b.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM background_jobs WHERE user_id = $1`, e.user)
		_, _ = pool.Exec(bg, `DELETE FROM activities WHERE user_id = $1`, e.user)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, e.user)
	})
	e.exec(`
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, true)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = true`, e.user)
	return e
}

func (e *srbEnv) exec(sql string, args ...any) {
	e.b.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.b.Fatalf("exec %q: %v", sql, err)
	}
}

// srbPoints is an n-second 1 Hz hike with one stop and one climb;
// underCount stores half the walked distance and a constant 3 m/s device
// speed.
func srbPoints(start time.Time, n int, underCount bool) ([]model.StreamPoint, float64) {
	const lat0, lng0, speed = -41.7, -127.3, 1.3
	stopFrom, stopS := n/2, min(600, n/10)
	north, total := 0.0, 0.0
	var prevE, prevN float64
	pts := make([]model.StreamPoint, 0, n+1)
	for s := 0; s <= n; s++ {
		moving := s < stopFrom || s >= stopFrom+stopS
		if s > 0 && moving {
			north += speed
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		lat := lat0 + (north+0.3*math.Cos(float64(s)*1.3))/geo.MetersPerDegreeLat
		lng := lng0 + (east+0.3*math.Sin(float64(s)*1.7))/(geo.MetersPerDegreeLat*math.Cos(lat0*math.Pi/180))
		alt := 800 + float64(n)/100*(1-math.Cos(2*math.Pi*float64(s)/float64(n)))
		v, d := 0.0, total
		if moving {
			v = speed
		}
		if underCount {
			v, d = 3.0, total*0.5
		}
		pts = append(pts, model.StreamPoint{
			Time: start.Add(time.Duration(s) * time.Second), Lat: new(lat), Lng: new(lng), AltitudeM: new(alt),
			SpeedMS: new(v), DistanceM: new(d), GpsAccuracyM: new(int16(4)), HeartRate: new(int16(125)),
		})
	}
	return pts, total
}

// activity stores an n-second hike with its track and applies file totals;
// underCount yields an auto gps distance decision (derived), otherwise the
// file distance applies.
func (e *srbEnv) activity(start time.Time, n int, underCount bool) string {
	e.b.Helper()
	pts, walked := srbPoints(start, n, underCount)
	fileDistM := walked
	if underCount {
		fileDistM = walked * 0.5
	}
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format, has_gps)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit', true) RETURNING id`,
		e.user, start, start.Add(time.Duration(n)*time.Second), n).Scan(&id); err != nil {
		e.b.Fatalf("insert activity: %v", err)
	}
	if err := e.h.DB.InsertStreams(e.ctx, id, pts); err != nil {
		e.b.Fatalf("insert streams: %v", err)
	}
	if _, err := e.h.DB.RebuildActivityTrackAndPublic(e.ctx, id, e.user); err != nil {
		e.b.Fatalf("rebuild track: %v", err)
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
		e.b.Fatal("no recording moving time")
	}
	origin := model.OriginDeviceSession
	if _, err := e.h.DB.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{File: &database.FileTotals{
		DistanceM: new(fileDistM), ElevationGainM: new(gain), ElevationLossM: loss,
		MovingTimeS: new(mt), AvgSpeedMS: new(fileDistM / mt), MaxSpeedMS: new(3.0),
		Origins: model.TotalsOrigins{Distance: origin, Elevation: origin, MovingTime: origin},
	}}); err != nil {
		e.b.Fatalf("apply totals: %v", err)
	}
	srcs, err := database.LoadEffectiveStreamSources(e.ctx, e.pool, []string{id})
	if err != nil || srcs[id].DerivesDistance() != underCount {
		e.b.Fatalf("sources %+v (%v), derived distance want %v", srcs[id], err, underCount)
	}
	return id
}

// BenchmarkRecomputeStreamDerived50k measures the recompute of one
// synthetic 50 000-point hike (about 14 h at 1 Hz) with a file distance and
// with a derived gps distance.
//
//	scripts/test_db.sh run -- go test ./internal/handler/ -run '^$' -bench RecomputeStreamDerived50k -benchtime 5x
func BenchmarkRecomputeStreamDerived50k(b *testing.B) {
	e := newSRBEnv(b)
	for _, c := range []struct {
		name  string
		under bool
	}{{"file", false}, {"gps", true}} {
		id := e.activity(srbStart, 50_000, c.under)
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				if _, err := e.h.recomputeStreamDerived(e.ctx, id, e.user); err != nil {
					b.Fatalf("recomputeStreamDerived: %v", err)
				}
			}
		})
	}
}

// BenchmarkStreamRecomputeJob200 measures one stream recompute job over 200
// queued synthetic one-hour hikes, 10 of them (5 %) with a derived gps
// distance; activities/s is the throughput.
//
//	scripts/test_db.sh run -- go test ./internal/handler/ -run '^$' -bench StreamRecomputeJob200 -benchtime 3x -timeout 30m
func BenchmarkStreamRecomputeJob200(b *testing.B) {
	e := newSRBEnv(b)
	const total, derivedEvery = 200, 20
	ids := make([]string, total)
	for i := range ids {
		ids[i] = e.activity(srbStart.Add(time.Duration(i)*2*time.Hour), 3600, i%derivedEvery == 0)
	}
	for b.Loop() {
		b.StopTimer()
		for _, id := range ids {
			e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk) VALUES ($1, $2, false)
				ON CONFLICT DO NOTHING`, id, e.user)
		}
		if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.user); err != nil {
			b.Fatalf("InsertStreamRecomputeJob: %v", err)
		}
		worker := "bench-worker/" + uuid.NewString()
		job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.user, []string{database.JobTypeStreamRecompute}, time.Minute)
		if err != nil || job == nil {
			b.Fatalf("claim: %v %v", job, err)
		}
		b.StartTimer()
		if err := e.h.runStreamRecomputeJob(e.ctx, job, worker, time.Minute); err != nil {
			b.Fatalf("runStreamRecomputeJob: %v", err)
		}
		b.StopTimer()
		var queued int
		if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id = $1`, e.user).Scan(&queued); err != nil || queued != 0 {
			b.Fatalf("%d queue rows left (%v)", queued, err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(total)*float64(b.N)/b.Elapsed().Seconds(), "activities/s")
}
