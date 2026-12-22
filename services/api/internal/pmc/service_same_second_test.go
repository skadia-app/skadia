package pmc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Rows that share a second carry different power; the load takes the row
// with the highest power, whatever the storage order.
func TestRecomputeAllTSS_SameSecondRowsDeterministic(t *testing.T) {
	const secs = 1800
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	svc := &Service{DB: db}

	name := "pmc-same-second-" + uuid.NewString()
	var user string
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id`,
		name, name+"@example.test").Scan(&user); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })

	start := time.Date(2032, 7, 1, 7, 0, 0, 0, time.UTC)
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, fit_sport_id, started_at, ended_at, elapsed_time_s,
		                        moving_time_s, original_file_format)
		VALUES ($1, 'cycling', 2, $2, $3, $4, $4, 'fit') RETURNING id`,
		user, start, start.Add(secs*time.Second), secs).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	// Two rows per second, the high-distance row stored first; every row
	// has its own power so the merge outcome depends on the row order.
	pts := make([]model.StreamPoint, 0, 2*secs)
	for s := range secs {
		ts := start.Add(time.Duration(s) * time.Second)
		pts = append(pts,
			model.StreamPoint{Time: ts, DistanceM: new(float64(s)*5 + 0.5), PowerW: new(int16(250))},
			model.StreamPoint{Time: ts, DistanceM: new(float64(s) * 5), PowerW: new(int16(150))},
		)
	}
	if err := db.InsertStreams(ctx, id, pts); err != nil {
		t.Fatalf("insert streams: %v", err)
	}

	read := func() (tss, np float64) {
		t.Helper()
		var a, b *float64
		if err := pool.QueryRow(ctx, `SELECT computed_tss, computed_np_w FROM activities WHERE id = $1`, id).Scan(&a, &b); err != nil {
			t.Fatal(err)
		}
		if a == nil || b == nil {
			t.Fatalf("computed_tss %v, computed_np_w %v: want both set", a, b)
		}
		return *a, *b
	}

	if err := svc.RecomputeAllTSS(ctx, user); err != nil {
		t.Fatalf("RecomputeAllTSS: %v", err)
	}
	tss1, np1 := read()
	if _, err := pool.Exec(ctx, `UPDATE activities SET computed_tss = NULL, computed_np_w = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeAllTSS(ctx, user); err != nil {
		t.Fatalf("RecomputeAllTSS: %v", err)
	}
	tss2, np2 := read()
	if tss1 != tss2 || np1 != np2 {
		t.Fatalf("runs differ: tss %v vs %v, np %v vs %v", tss1, tss2, np1, np2)
	}
	if math.Abs(np1-250) > 1 {
		t.Errorf("normalized power %.2f, want about 250 (highest row)", np1)
	}
}

// Power of a part of an activity gives way to heart rate, but without another
// measure it still sets the load.
func TestComputeActivityTSS_PartialPower(t *testing.T) {
	const secs = 3600
	e := newEffRunEnv(t)
	for name, c := range map[string]struct {
		heartRate *int16
		method    string
	}{
		"with heart rate":    {new(int16(150)), "hr_stream"},
		"without heart rate": {nil, "power_np"},
	} {
		id := uuid.NewString()
		start := e.end.Add(24 * time.Hour)
		if _, err := e.db.Pool.Exec(e.ctx, `
			INSERT INTO activities (id, user_id, sport_type, fit_sport_id, started_at, ended_at, elapsed_time_s, moving_time_s)
			VALUES ($1, $2, 'cycling', 2, $3, $4, $5, $5)`, id, e.user, start, start.Add(secs*time.Second), secs); err != nil {
			t.Fatal(err)
		}
		points := make([]model.StreamPoint, secs)
		for s := range points {
			points[s] = model.StreamPoint{Time: start.Add(time.Duration(s) * time.Second), HeartRate: c.heartRate}
			if s < secs/4 {
				// The recorded zeros mark the missing samples as dropouts.
				points[s].PowerW = new(int16(s % 2 * 300))
			}
		}
		if err := e.db.InsertStreams(e.ctx, id, points); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.ComputeActivityTSS(e.ctx, e.user, id, 2, 0, secs, nil, nil, nil, start); err != nil {
			t.Fatal(err)
		}
		var method string
		var load bool
		if err := e.db.Pool.QueryRow(e.ctx, `SELECT COALESCE(tss_method, ''), computed_tss > 0 FROM activities WHERE id = $1`, id).Scan(&method, &load); err != nil {
			t.Fatal(err)
		}
		if method != c.method || !load {
			t.Errorf("%s: method %q, load %v, want %q", name, method, load, c.method)
		}
	}
}
