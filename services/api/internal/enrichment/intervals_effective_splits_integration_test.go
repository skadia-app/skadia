package enrichment

// Workout intervals built from device splits take their speeds from the
// effective (value-checked) splits. Requires the test database.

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
)

var ivStart = time.Date(2032, 6, 1, 7, 0, 0, 0, time.UTC)

type ivEnv struct {
	t      *testing.T
	ctx    context.Context
	db     *database.DB
	userID string
}

func newIVEnv(t *testing.T) *ivEnv {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	userID := uuid.NewString()
	name := "iv_test_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`, userID, name, name+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM tags WHERE user_id = $1", userID) //nolint:errcheck
		pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", userID)     //nolint:errcheck
	})
	return &ivEnv{t: t, ctx: ctx, db: &database.DB{Pool: pool}, userID: userID}
}

const ivDurationS = 2400

// activity inserts a synthetic 1 Hz walk north at 3 m/s and four workout
// splits whose device distances are the true ones.
func (e *ivEnv) activity() string {
	e.t.Helper()
	var id string
	if err := e.db.Pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
		VALUES ($1, 'running', $2, $3, $4, 'fit') RETURNING id`,
		e.userID, ivStart, ivStart.Add(ivDurationS*time.Second), ivDurationS).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	pts := make([]model.StreamPoint, 0, ivDurationS+1)
	for s := 0; s <= ivDurationS; s++ {
		north := 3.0 * float64(s)
		pts = append(pts, model.StreamPoint{
			Time:         ivStart.Add(time.Duration(s) * time.Second),
			Lat:          new(-47.2 + north/geo.MetersPerDegreeLat),
			Lng:          new(-128.4),
			AltitudeM:    new(500.0),
			SpeedMS:      new(3.0),
			DistanceM:    new(north),
			GpsAccuracyM: new(int16(4)),
		})
	}
	if err := e.db.InsertStreams(e.ctx, id, pts); err != nil {
		e.t.Fatalf("insert streams: %v", err)
	}
	split := func(i int, typ string, from, to int) model.SplitRecord {
		dur := float64(to - from)
		return model.SplitRecord{
			MessageIndex: i, SplitType: typ,
			StartTime: ivStart.Add(time.Duration(from) * time.Second), EndTime: ivStart.Add(time.Duration(to) * time.Second),
			TotalElapsedTimeS: dur, TotalTimerTimeS: dur, TotalMovingTimeS: dur,
			TotalDistanceM: 3 * dur, AvgSpeedMS: 3, MaxSpeedMS: 3.5,
		}
	}
	if _, err := e.db.ReplaceRecordingRows(e.ctx, e.userID, id, &model.ActivityData{Splits: []model.SplitRecord{
		split(0, "interval_warmup", 0, 600),
		split(1, "interval_active", 600, 1200),
		split(2, "interval_rest", 1200, 1800),
		split(3, "interval_active", 1800, 2400),
	}}, &model.ActivityData{}, database.RecordingRows{Details: true}); err != nil {
		e.t.Fatalf("insert splits: %v", err)
	}
	return id
}

func (e *ivEnv) intervalSpeeds(id string) []float64 {
	e.t.Helper()
	rows, err := e.db.Pool.Query(e.ctx,
		"SELECT avg_speed_ms FROM activity_intervals WHERE activity_id = $1 ORDER BY segment_num", id)
	if err != nil {
		e.t.Fatalf("query intervals: %v", err)
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var v *float64
		if err := rows.Scan(&v); err != nil {
			e.t.Fatalf("scan: %v", err)
		}
		if v == nil {
			e.t.Fatal("interval without avg_speed_ms")
		}
		out = append(out, *v)
	}
	return out
}

func TestExtractIntervalsFromSplits_FileValuesUnchanged(t *testing.T) {
	e := newIVEnv(t)
	id := e.activity()
	n, err := extractIntervalsFromSplits(e.ctx, e.db, id, e.userID)
	if err != nil || n != 4 {
		t.Fatalf("extract: n=%d err=%v", n, err)
	}
	for i, v := range e.intervalSpeeds(id) {
		if v != 3 {
			t.Fatalf("interval %d speed %v, want device value 3", i, v)
		}
	}
}

func TestExtractIntervalsFromSplits_AdjustedSpeeds(t *testing.T) {
	e := newIVEnv(t)
	if _, err := e.db.Pool.Exec(e.ctx, `
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, true)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = true`, e.userID); err != nil {
		t.Fatalf("enable auto correction: %v", err)
	}
	id := e.activity()
	total := 3.0 * ivDurationS
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{
		File: &database.FileTotals{DistanceM: new(total * 0.5)},
	}); err != nil {
		t.Fatalf("apply totals: %v", err)
	}

	splits, _, fields, err := e.db.GetEffectiveSplits(e.ctx, id)
	if err != nil {
		t.Fatalf("effective splits: %v", err)
	}
	if len(fields) == 0 {
		t.Fatal("precondition: splits were not adjusted")
	}
	n, err := extractIntervalsFromSplits(e.ctx, e.db, id, e.userID)
	if err != nil || n != len(splits) {
		t.Fatalf("extract: n=%d err=%v", n, err)
	}
	got := e.intervalSpeeds(id)
	if len(got) != len(splits) {
		t.Fatalf("%d intervals, want %d", len(got), len(splits))
	}
	changed := false
	for i, s := range splits {
		if s.AvgSpeedMS == nil || math.Abs(got[i]-*s.AvgSpeedMS) > 1e-12 {
			t.Fatalf("interval %d speed %v, want effective %v", i, got[i], s.AvgSpeedMS)
		}
		if got[i] != 3 {
			changed = true
		}
	}
	if !changed {
		t.Fatal("precondition: no interval speed differs from the device value")
	}
}
