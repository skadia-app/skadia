package pmc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

const (
	effRunSpeed  = 3.0  // true speed along the track, m/s
	effRunDevice = 1.5  // device speed field: half the true speed
	effRunGAP    = 1.0  // device grade-adjusted speed, far below the track speed
	effRunLen    = 1800 // seconds
)

// effRunStream is a straight run north at effRunSpeed whose stored speed and
// distance are those of a device that under-reports by half.
func effRunStream(start time.Time) []model.StreamPoint {
	const lat0, lng0, perDeg = -47.2, 12.5, 111_195.0
	out := make([]model.StreamPoint, 0, effRunLen+1)
	for s := 0; s <= effRunLen; s++ {
		north := effRunSpeed * float64(s)
		out = append(out, model.StreamPoint{
			Time:         start.Add(time.Duration(s) * time.Second),
			Lat:          new(lat0 + north/perDeg),
			Lng:          new(lng0 + 0.3*math.Sin(north/400)/perDeg),
			AltitudeM:    new(500.0 + 2*math.Sin(float64(s)/60)),
			SpeedMS:      new(effRunDevice),
			DistanceM:    new(north / 2),
			GapSpeedMS:   new(effRunGAP),
			GpsAccuracyM: new(int16(4)),
		})
	}
	return out
}

type effRunEnv struct {
	ctx  context.Context
	db   *database.DB
	svc  *Service
	user string
	id   string
	pts  []model.StreamPoint
	end  time.Time
}

func newEffRunEnv(t *testing.T) *effRunEnv {
	t.Helper()
	pool := testdb.Open(t)
	e := &effRunEnv{ctx: context.Background(), db: strictDB(t)}
	e.svc = &Service{DB: e.db}
	name := "pmc-effective-" + uuid.NewString()
	if err := pool.QueryRow(e.ctx, `
		INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id`,
		name, name+"@example.test").Scan(&e.user); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, e.user) })
	if _, err := pool.Exec(e.ctx, `
		INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, threshold_speed_mps)
		VALUES ($1, 1, 0, 'speed', 3.5)`, e.user); err != nil {
		t.Fatalf("insert threshold: %v", err)
	}
	start := time.Date(2032, 6, 1, 7, 0, 0, 0, time.UTC)
	e.pts = effRunStream(start)
	e.end = start.Add(effRunLen * time.Second)
	if err := pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, fit_sport_id, started_at, ended_at, elapsed_time_s,
		                        moving_time_s, original_file_format)
		VALUES ($1, 'running', 1, $2, $3, $4, $4, 'fit') RETURNING id`,
		e.user, start, e.end, effRunLen).Scan(&e.id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	e.ctx = dbaccount.As(e.ctx, e.user)
	if err := e.db.InsertStreams(e.ctx, e.id, e.pts); err != nil {
		t.Fatalf("insert streams: %v", err)
	}
	return e
}

func (e *effRunEnv) ngp(t *testing.T) float64 {
	t.Helper()
	var v *float64
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT computed_ngp_mps FROM activities WHERE id = $1`, e.id).Scan(&v); err != nil {
		t.Fatalf("read ngp: %v", err)
	}
	if v == nil {
		t.Fatal("computed_ngp_mps is NULL")
	}
	return *v
}

func (e *effRunEnv) compute(t *testing.T) {
	t.Helper()
	if err := e.svc.ComputeStoredTSS(e.ctx, e.user, e.id); err != nil {
		t.Fatalf("ComputeStoredTSS: %v", err)
	}
}

// A run with a stored distance and speed that a decision replaced by the
// track distance is loaded with the effective speed and without the
// device GAP; a run with stored values is not changed.
func TestComputeStoredTSS_EffectiveSpeed(t *testing.T) {
	e := newEffRunEnv(t)

	// Stored values: the device speed and GAP drive the load.
	e.compute(t)
	stored := e.ngp(t)
	if stored > 1.2 {
		t.Fatalf("stored-values NGP %.3f, want about the device GAP %.1f", stored, effRunGAP)
	}

	// Auto decision for the track distance (the file distance is half of it).
	in := valuecheck.Input{Points: e.pts, Start: e.pts[0].Time, End: e.end}
	el := float64(effRunLen)
	r := valuecheck.Check(valuecheck.CheckInput{Input: in, ElapsedS: &el})
	gps := r.Distance.Candidates[0].Value
	moving := r.MovingTime.Candidates[0].Value
	_, err := e.db.ApplyActivityTotals(e.ctx, e.id, database.TotalsOptions{File: &database.FileTotals{
		DistanceM: new(gps * 0.5), ElevationGainM: new(r.Elevation.Candidates[0].Value),
		ElevationLossM: new(*r.Elevation.Candidates[0].LossValue), MovingTimeS: new(moving),
		AvgSpeedMS: new(effRunDevice), MaxSpeedMS: new(effRunDevice),
		Origins: model.TotalsOrigins{Distance: model.OriginDeviceSession, Elevation: model.OriginDeviceSession, MovingTime: model.OriginDeviceSession},
	}})
	if err != nil {
		t.Fatalf("ApplyActivityTotals: %v", err)
	}
	var src string
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT distance_source FROM activities WHERE id = $1`, e.id).Scan(&src); err != nil || src != "computed" {
		t.Fatalf("distance_source %q, %v: want a computed distance", src, err)
	}

	e.compute(t)
	effective := e.ngp(t)
	if math.Abs(effective-effRunSpeed) > 0.15 {
		t.Errorf("effective NGP %.3f, want about the track speed %.1f", effective, effRunSpeed)
	}
	if effective <= stored {
		t.Errorf("effective NGP %.3f not above stored-values NGP %.3f", effective, stored)
	}

	// The bulk recompute goes through the same loader.
	if _, err := e.db.Pool.Exec(e.ctx, `UPDATE activities SET computed_ngp_mps = NULL WHERE id = $1`, e.id); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecomputeAllTSS(e.ctx, e.user); err != nil {
		t.Fatalf("RecomputeAllTSS: %v", err)
	}
	if got := e.ngp(t); math.Abs(got-effective) > 1e-9 {
		t.Errorf("RecomputeAllTSS NGP %.6f, want %.6f", got, effective)
	}
}

func TestRecomputeAllTSSSkipsPendingInputs(t *testing.T) {
	e := newEffRunEnv(t)
	if _, err := e.db.Pool.Exec(e.ctx, "UPDATE activities SET computed_tss=123, import_pending_hash='pending' WHERE id=$1", e.id); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecomputeAllTSS(e.ctx, e.user); err == nil {
		t.Fatal("pending activity counted as a successful refresh")
	}
	var blocked bool
	if err := e.db.Pool.QueryRow(e.ctx, "SELECT computed_tss=123 AND 'load'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1", e.id).Scan(&blocked); err != nil || !blocked {
		t.Fatalf("old load overwritten or published: blocked=%v err=%v", blocked, err)
	}
	if _, err := e.db.Pool.Exec(e.ctx, "UPDATE activities SET import_pending_hash=NULL WHERE id=$1", e.id); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecomputeAllTSS(e.ctx, e.user); err != nil {
		t.Fatal(err)
	}
	if err := e.db.Pool.QueryRow(e.ctx, "SELECT 'load'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1", e.id).Scan(&blocked); err != nil || blocked {
		t.Fatalf("load still blocked after retry: blocked=%v err=%v", blocked, err)
	}
}

func TestRecomputeAllTSSPublishesReadyDaysOnPartialFailure(t *testing.T) {
	e := newEffRunEnv(t)
	// Keep the dates within the PMC calculation window, independent of the
	// synthetic recording year.
	if _, err := e.db.Pool.Exec(e.ctx, `UPDATE activities SET started_at=now()-interval '2 days', ended_at=now()-interval '2 days'+interval '30 minutes' WHERE id=$1`, e.id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Pool.Exec(e.ctx, `INSERT INTO activities(user_id,sport_type,started_at,computed_tss,rule_unavailable_sources)
	VALUES($1,'cycling',now(),123,ARRAY['totals'])`, e.user); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecomputeAllTSS(e.ctx, e.user); err == nil {
		t.Fatal("incomplete inputs were not reported")
	}
	var ready, published float64
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT a.computed_tss, (SELECT sum(tss) FROM pmc_daily WHERE user_id=a.user_id AND sport_group='__combined__')
	FROM activities a WHERE a.id=$1`, e.id).Scan(&ready, &published); err != nil || ready <= 0 || math.Abs(published-ready) > .01 {
		t.Fatalf("ready load %v, published %v, error %v", ready, published, err)
	}
}
